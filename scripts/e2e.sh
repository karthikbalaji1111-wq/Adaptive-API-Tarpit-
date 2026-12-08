#!/usr/bin/env bash
# End to end test of the whole stack in Docker.
#
# It starts everything, sends three kinds of traffic through the proxies,
# and checks that each one is handled the way it should be:
#
#   people        browse normally and must never be slowed or fooled
#   a scraper     announces itself and must get fake data with a canary
#   a stealth bot looks like a browser to every rule, so only the scorer
#                 can catch it, and it must end up with a high risk score
#
# Run it with: make e2e
set -euo pipefail

cd "$(dirname "$0")/.."
COMPOSE="docker compose -f deploy/docker-compose.yml"
ADMIN_TOKEN=local-admin-token-change-me-0123456789
CONTROL=http://localhost:8081
CH="http://localhost:8123/?user=tarpit&password=tarpit&database=tarpit"

fail() {
	echo "FAIL: $*" >&2
	echo "-- diagnostics" >&2
	curl -s localhost:9090/metrics | grep -E '^tarpit_events' >&2 || true
	ch "SELECT database, table, assignments.topic, exceptions.text FROM system.kafka_consumers FORMAT Vertical" >&2 || true
	$COMPOSE exec -T clickhouse tail -n 30 /var/log/clickhouse-server/clickhouse-server.err.log >&2 || true
	$COMPOSE logs --tail=40 scorer proxy-a control >&2 || true
	exit 1
}
step() { echo; echo "== $*"; }
ch() { curl -sS --fail "$CH" --data-binary "$1"; }

cleanup() { [ "${KEEP:-}" = "1" ] || $COMPOSE --profile gateway down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT

step "Starting the stack"
$COMPOSE up -d --build --wait --wait-timeout 300

api() { curl -sS --fail -H "Authorization: Bearer $ADMIN_TOKEN" "$@"; }

step "Creating the demo tenant and publishing the default policy"
./scripts/seed.sh
want=$(api "$CONTROL/v1/bundle" | grep -o '"version":[0-9]*' | head -1 | cut -d: -f2)
for port in 9090 9092; do
	for _ in $(seq 1 30); do
		v=$(curl -s "localhost:$port/metrics" | awk '/^tarpit_config_version /{print $2}')
		[ "${v:-0}" = "$want" ] && break
		sleep 1
	done
	[ "${v:-0}" = "$want" ] || fail "proxy on admin port $port is on config ${v:-none}, expected $want"
done
echo "both proxies are on configuration version $want"

step "Signing in to the dashboard API as the bootstrap admin"
jar=$(mktemp)
me=$(curl -sS --fail -c "$jar" "$CONTROL/v1/auth/login" -H 'Content-Type: application/json' \
	-d '{"email":"admin@example.com","password":"change-me-local-password"}')
echo "$me" | grep -q '"superadmin":true' || fail "login did not return a superadmin: $me"
curl -sS --fail -b "$jar" "$CONTROL/v1/tenants" | grep -q '"id":"demo"' || fail "signed in admin cannot see the demo tenant"
curl -sS --fail "$CONTROL/t/demo" | grep -q 'id="root"' || fail "dashboard is not served"
echo "login, session and dashboard work"

# A person: a few pages with think time in between, full browser headers.
person() {
	local id=$1
	for i in $(seq 1 12); do
		local port=$(( (i % 2) ? 8080 : 8082 ))
		curl -s -o /dev/null -w "%{http_code}\n" "localhost:$port/api/products/$(( (id * 7 + i * 13) % 200 + 1 ))" \
			-H "User-Agent: Mozilla/5.0 (Person $id) Chrome/120.0" \
			-H "Accept: application/json" -H "Accept-Language: en-US" \
			-H "Referer: https://shop.example/page/$i"
		sleep "0.$(( RANDOM % 9 + 1 ))"
	done
}

# The stealth bot: browser user agent and the headers a browser sends over
# plain HTTP, so no rule catches it, but it walks every id in order at a
# steady pace. Only the scorer can catch it.
stealth() {
	for i in $(seq 1 150); do
		curl -s -o /dev/null "localhost:8080/api/products/$i" \
			-H "User-Agent: Mozilla/5.0 (Stealth) Chrome/120.0" -H "Accept: application/json" -H "Accept-Language: en-US"
		sleep 0.1
	done
}

step "Sending traffic from 20 people and a stealth bot"
mkdir -p /tmp/tarpit-e2e
for id in $(seq 1 20); do person "$id" >"/tmp/tarpit-e2e/person-$id.txt" & done
stealth &
wait

step "Checking that people were never refused"
if grep -hv '^200$' /tmp/tarpit-e2e/person-*.txt | grep -q .; then
	fail "a person got a non-200 answer: $(grep -hv '^200$' /tmp/tarpit-e2e/person-*.txt | sort | uniq -c)"
fi
echo "all $(cat /tmp/tarpit-e2e/person-*.txt | wc -l) requests from people returned 200"

step "Checking that a declared scraper gets fake data with a canary"
fake=$(curl -s localhost:8080/api/products -H "User-Agent: python-requests/2.32" -H "Accept: application/json")
echo "$fake" | grep -q '"items"' || fail "scraper did not get a catalog-shaped answer: $fake"
canary=$(echo "$fake" | grep -o '"id":[0-9]\{9\}' | head -1 | cut -d: -f2)
[ -n "$canary" ] || fail "no canary id found in the fake answer"
who=$(api "$CONTROL/v1/tenants/demo/canaries/$canary")
echo "$who" | grep -q '"route":"/api/products"' || fail "canary $canary is not traceable: $who"
api "$CONTROL/v1/tenants/demo/audit" | grep -q '"action":"canary.lookup"' || fail "canary lookup was not audited"
echo "canary $canary traces back to: $who"

step "Waiting for events to reach ClickHouse"
for _ in $(seq 1 60); do
	n=$(ch "SELECT count() FROM requests" || echo 0)
	[ "${n:-0}" -ge 300 ] && break
	sleep 2
done
[ "${n:-0}" -ge 300 ] || fail "only ${n:-0} events reached ClickHouse"
echo "$n events stored"

step "Waiting for the scorer to rate the stealth bot"
for _ in $(seq 1 30); do
	row=$(ch "SELECT round(max(score), 1), any(arrayStringConcat(reasons, '; ')) FROM client_scores
		WHERE client_id IN (SELECT DISTINCT client_id FROM requests WHERE user_agent LIKE '%Stealth%')
		FORMAT TSV" || true)
	score=${row%%$'\t'*}
	[ -n "$score" ] && awk "BEGIN{exit !($score >= 70)}" && break
	sleep 3
done
awk "BEGIN{exit !(${score:-0} >= 70)}" || fail "stealth bot score is ${score:-none}, expected 70 or more"
echo "stealth bot score: $row"

people=$(ch "SELECT round(max(score), 1) FROM client_scores
	WHERE client_id IN (SELECT DISTINCT client_id FROM requests WHERE user_agent LIKE '%Person%')")
awk "BEGIN{exit !($people < 50)}" || fail "a person scored $people, expected under 50"
echo "highest score among people: $people"

step "Checking the analytics API"
clients=$(api "$CONTROL/v1/tenants/demo/analytics/clients?window=1h&limit=5")
echo "$clients" | grep -q 'Stealth' || fail "stealth bot is not among the riskiest clients: $clients"
overview=$(api "$CONTROL/v1/tenants/demo/analytics/overview?window=1h")
echo "$overview" | grep -q '"deceive"' || fail "overview has no deceive count: $overview"
chains=$(api "$CONTROL/v1/tenants/demo/analytics/chains?window=1h")
[ "${chains:0:1}" = "[" ] || fail "chains is not a list: $chains"
echo "analytics list the stealth bot among the riskiest clients"

step "Checking that the stealth bot is now handled by the risk rules"
marker=$(date +%s%N)
curl -s -o /dev/null "localhost:8080/api/products/1?probe=$marker" -H "User-Agent: Mozilla/5.0 (Stealth) Chrome/120.0" -H "Accept: application/json" -H "Accept-Language: en-US"
# Events reach ClickHouse in small batches, so give it a moment.
for _ in $(seq 1 20); do
	action=$(ch "SELECT action FROM requests WHERE user_agent LIKE '%Stealth%' ORDER BY ts DESC LIMIT 1")
	n=$(ch "SELECT count() FROM requests WHERE user_agent LIKE '%Stealth%'")
	[ "${n:-0}" -ge 151 ] && break
	sleep 2
done
case "$action" in
	tarpit|deceive) echo "latest stealth request was handled with: $action" ;;
	*) fail "latest stealth request was handled with '$action', expected tarpit or deceive" ;;
esac

step "Checking decisions for a gateway, through Envoy"
$COMPOSE --profile gateway up -d envoy >/dev/null
for _ in $(seq 1 30); do
	curl -s -o /dev/null localhost:10000/healthz && break
	sleep 1
done
browser=(-H "User-Agent: Mozilla/5.0 (Gateway) Chrome/120.0" -H "Accept: application/json" -H "Accept-Language: en-US")
code=$(curl -s -o /dev/null -w '%{http_code}' "${browser[@]}" localhost:10000/api/products/3)
[ "$code" = 200 ] || fail "a person through Envoy got $code"
code=$(curl -s -o /dev/null -w '%{http_code}' -H "User-Agent: Mozilla/5.0" -H "Accept:" localhost:10000/api/products/3)
[ "$code" = 403 ] || fail "a client without Accept through Envoy got $code, expected 403"
code=$(curl -s -o /dev/null -w '%{http_code}' -H "User-Agent: python-requests/2.32" -H "Accept: */*" localhost:10000/api/products/3)
[ "$code" = 403 ] || fail "a scraper through Envoy got $code, expected 403"
echo "Envoy lets people through and refuses what the policy refuses"

echo
echo "End to end test passed."
