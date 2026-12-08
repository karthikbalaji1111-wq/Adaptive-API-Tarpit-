#!/usr/bin/env bash
# Breaks one dependency at a time while traffic flows, and checks that
# people keep getting fast, correct answers through the outage and that
# everything catches up once the dependency is back.
#
#   redis          frozen, so calls hang rather than fail fast
#   redpanda       frozen, so request events cannot be sent
#   clickhouse     stopped, so the scorer and analytics lose their data
#   postgres       frozen, so the control plane cannot read or write
#   control plane  stopped, so proxies cannot fetch configuration
#   one proxy      restarted, the other must not notice
#
# Run it with: make chaos
set -euo pipefail

cd "$(dirname "$0")/.."
COMPOSE="docker compose -f deploy/docker-compose.yml"
CONTROL=http://localhost:8081
TOKEN=${TARPIT_ADMIN_TOKEN:-local-admin-token-change-me-0123456789}
CH="http://localhost:8123/?user=tarpit&password=tarpit&database=tarpit"
PHASE=${PHASE:-20s}
BIN=$(mktemp -d)

step() { echo; echo "== $*"; }
fail() {
	echo "FAIL: $*" >&2
	$COMPOSE ps >&2 || true
	$COMPOSE logs --tail=30 proxy-a control scorer >&2 || true
	exit 1
}
cleanup() {
	rm -rf "$BIN"
	[ "${KEEP:-}" = "1" ] || $COMPOSE down -v >/dev/null 2>&1 || true
}
trap cleanup EXIT

metric() { curl -s "localhost:$1/metrics" | awk -v m="$2" '$1 == m {print $2}'; }
ch() { curl -sS --fail "$CH" --data-binary "$1"; }
bundle_version() {
	curl -sS --fail -H "Authorization: Bearer $TOKEN" "$CONTROL/v1/bundle" | grep -o '"version":[0-9]*' | head -1 | cut -d: -f2
}
wait_for() {
	local what=$1 tries=$2
	shift 2
	for _ in $(seq 1 "$tries"); do
		if "$@"; then return 0; fi
		sleep 1
	done
	fail "$what"
}
proxies_on() {
	[ "$(metric 9090 tarpit_config_version)" = "$1" ] && [ "$(metric 9092 tarpit_config_version)" = "$1" ]
}

# traffic sends a person's requests to one proxy for a phase, and fails
# unless every answer was a fast 200.
traffic() {
	local port=${1:-8080} out
	out=$("$BIN/tarpit-sim" load -json -c 8 -duration "$PHASE" -warmup 1s -clients 5000 \
		-url "http://localhost:$port/api/products/5" \
		-H "User-Agent: Mozilla/5.0 (X11; Linux x86_64) Chrome/131.0" -H "Accept: application/json" -H "Accept-Language: en-US")
	jq -r '"\(.requests) requests, \(.requests_per_second | floor) req/s, p99 \(.p99_ns / 1e6 * 100 | floor / 100) ms, errors \(.errors), status \(.status)"' <<<"$out"
	jq -e '.requests > 0 and .errors == 0 and (.status | keys == ["200"]) and .p99_ns < 250e6' <<<"$out" >/dev/null ||
		fail "people did not get fast 200s through this phase"
}

step "Starting the stack"
# Traffic is spread over many client addresses in X-Forwarded-For, so the
# proxies must trust the Docker network it arrives from.
export TARPIT_TRUSTED_PROXIES=${TARPIT_TRUSTED_PROXIES:-172.16.0.0/12,192.168.0.0/16}
go build -o "$BIN/" ./cmd/tarpit-sim
$COMPOSE up -d --build --wait --wait-timeout 300
./scripts/seed.sh
v=$(bundle_version)
wait_for "proxies never reached config $v" 30 proxies_on "$v"

step "Baseline"
traffic

step "Redis frozen"
$COMPOSE pause redis
traffic
[ "$(curl -s -o /dev/null -w '%{http_code}' localhost:9090/readyz)" = 200 ] || fail "proxy left the load balancer because Redis is down"
[ "$(metric 9090 tarpit_state_store_skipped)" = 1 ] || fail "proxy did not set the frozen store aside"
$COMPOSE unpause redis
# The proxy only tries the store again when a request needs it.
store_back() {
	curl -s -o /dev/null localhost:8080/api/products/5 -H "User-Agent: Mozilla/5.0 Chrome/131.0" -H "Accept: application/json" -H "Accept-Language: en-US"
	[ "$(metric 9090 tarpit_state_store_skipped)" = 0 ]
}
wait_for "proxy did not go back to Redis" 15 store_back
echo "proxies stayed ready, skipped the frozen store, and went back to it"

step "Redpanda frozen"
before=$(ch "SELECT count() FROM requests")
$COMPOSE pause redpanda
traffic
$COMPOSE unpause redpanda
# Events wait in each proxy's buffer and arrive once Kafka is back.
caught_up() { [ "$(ch "SELECT count() FROM requests")" -gt "$((before + 1000))" ]; }
wait_for "events sent during the outage never reached ClickHouse" 90 caught_up
echo "events from the outage reached ClickHouse after Redpanda came back"

step "ClickHouse stopped"
$COMPOSE stop clickhouse
traffic
[ "$(curl -s -o /dev/null -w '%{http_code}' "$CONTROL/v1/auth/config")" = 200 ] || fail "control plane went down with ClickHouse"
$COMPOSE start clickhouse
ok_before=$(curl -s localhost:9093/metrics | awk '$1 == "tarpit_scorer_rounds_total{outcome=\"ok\"}" {print $2}')
scoring_again() {
	local now
	now=$(curl -s localhost:9093/metrics | awk '$1 == "tarpit_scorer_rounds_total{outcome=\"ok\"}" {print $2}')
	[ "${now:-0}" != "${ok_before:-0}" ]
}
wait_for "scorer did not recover after ClickHouse came back" 120 scoring_again
echo "control plane stayed up, and the scorer recovered on its own"

step "Postgres frozen"
$COMPOSE pause postgres
traffic
$COMPOSE unpause postgres
echo "proxies kept serving while the control plane's database was frozen"

step "Control plane stopped"
v=$(bundle_version)
$COMPOSE stop control
traffic
[ "$(metric 9090 tarpit_config_version)" = "$v" ] || fail "proxy lost its configuration while the control plane was down"
$COMPOSE start control
./scripts/seed.sh >/dev/null
v2=$(bundle_version)
[ "$v2" -gt "$v" ] || fail "publishing after the restart did not raise the version ($v to $v2)"
wait_for "proxies never picked up config $v2 after the control plane came back" 60 proxies_on "$v2"
echo "proxies kept config $v through the outage and moved to $v2 after it"

step "One proxy restarted while the other serves"
$COMPOSE restart proxy-b >/dev/null &
traffic 8080
wait
wait_for "restarted proxy did not come back on config $v2" 60 proxies_on "$v2"
echo "the other proxy did not notice, and the restarted one came back on the current config"

echo
echo "Chaos test passed."
