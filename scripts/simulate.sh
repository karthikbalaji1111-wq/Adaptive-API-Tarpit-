#!/usr/bin/env bash
# Plays a realistic mix of clients through the local stack and prints how
# each kind was treated. It starts the stack if needed and adds the demo
# tenant, then runs tarpit-sim against both proxies' front door.
#
# Settings, all optional:
#   DURATION   how long to play traffic (default 3m; the scorer needs a
#              minute or two of history before risk rules start to bite)
#   OUT        directory for report.txt and report.json (default sim-report)
#   HUMANS, SCRAPERS, STEALTH, BOTNETS, BOTNET_SIZE,
#   HEADLESS, IMPERSONATORS, AGENTS                    the client mix
#   TARPIT_JA4_HEADER  header the simulated edge passes JA4 in (default X-JA4)
#   POLICY     the demo tenant's policy (default deploy/policies/web-app.json)
#   DEMO_PRODUCTS  how many products the demo shop sells (default 200);
#              a large catalog is what real shops have, and lets the
#              scorer see a crawl touching items people rarely open
#   ROTATORS_FED_FAKE  when 1, the botnet and the impersonator must be fed
#              fake data too, as they are under web-app-strict.json
#
# Run it with: make simulate
set -euo pipefail

cd "$(dirname "$0")/.."
COMPOSE="docker compose -f deploy/docker-compose.yml"
CONTROL=http://localhost:8081
TOKEN=${TARPIT_ADMIN_TOKEN:-local-admin-token-change-me-0123456789}
OUT=${OUT:-sim-report}

# The simulator gives every client its own address in X-Forwarded-For, so
# the proxies must trust the Docker network the traffic arrives from.
export TARPIT_TRUSTED_PROXIES=${TARPIT_TRUSTED_PROXIES:-172.16.0.0/12,192.168.0.0/16}
# The simulator plays a TLS-terminating edge too, passing each client's
# JA4 fingerprint in this header and saying the client used HTTPS.
export TARPIT_JA4_HEADER=${TARPIT_JA4_HEADER:-X-JA4}
$COMPOSE up -d --build --wait --wait-timeout 300
# The demo shop is a web app whose pages call its own API, so the session
# check fits it.
POLICY=${POLICY:-deploy/policies/web-app.json}
TARPIT_POLICY=$POLICY ./scripts/seed.sh

want=$(curl -sS --fail -H "Authorization: Bearer $TOKEN" "$CONTROL/v1/bundle" | grep -o '"version":[0-9]*' | head -1 | cut -d: -f2)
for port in 9090 9092; do
	for _ in $(seq 1 30); do
		v=$(curl -s "localhost:$port/metrics" | awk '/^tarpit_config_version /{print $2}')
		[ "${v:-0}" = "$want" ] && break
		sleep 1
	done
done

mkdir -p "$OUT"
go build -o "$OUT/tarpit-sim" ./cmd/tarpit-sim

# A webhook receiver on this machine, to check that alerts arrive signed.
# The control plane reaches it through the Docker host gateway.
HOOK_PORT=${HOOK_PORT:-18999}
rm -f "$OUT/webhooks.jsonl"
python3 scripts/webhook-receiver.py serve "$HOOK_PORT" "$OUT/webhooks.jsonl" &
receiver=$!
hook=$(curl -sS --fail -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
	-d "{\"url\":\"http://host.docker.internal:$HOOK_PORT/hook\",\"events\":[\"chain.detected\",\"canary.followed\"]}" \
	"$CONTROL/v1/tenants/demo/webhooks")
hook_id=$(jq -r .webhook.id <<<"$hook")
hook_secret=$(jq -r .secret <<<"$hook")
trap 'kill $receiver 2>/dev/null || true; curl -s -o /dev/null -X DELETE -H "Authorization: Bearer $TOKEN" "$CONTROL/v1/tenants/demo/webhooks/$hook_id"' EXIT
args=(
	-target http://localhost:8080 -truth http://localhost:8000
	-duration "${DURATION:-3m}"
	-humans "${HUMANS:-20}" -scrapers "${SCRAPERS:-3}" -stealth "${STEALTH:-3}"
	-botnets "${BOTNETS:-1}" -botnet-size "${BOTNET_SIZE:-200}"
	-headless "${HEADLESS:-2}" -impersonators "${IMPERSONATORS:-1}" -agents "${AGENTS:-2}"
	-ja4-header "$TARPIT_JA4_HEADER"
	-session-script
	-control "$CONTROL" -token "$TOKEN"
)
"$OUT/tarpit-sim" mix "${args[@]}" -json >"$OUT/report.json"
"$OUT/tarpit-sim" report "$OUT/report.json" | tee "$OUT/report.txt"

# People must come through untouched and almost never be flagged, and most
# botnet addresses must be spotted. Declared scrapers, and bots whose
# disguise contradicts the browser they claim (stealth crawlers, headless
# browsers, AI agents), must be fed fake data, since rules catch them on
# their first request. How much of a botnet's or impersonator's data is
# fake depends on how long the run is and on the policy, so it is only
# checked when ROTATORS_FED_FAKE asks for it.
jq -e --argjson rotators "${ROTATORS_FED_FAKE:-0}" '
	def fed_fake($k): ($k == null) or ($k.records == 0) or ($k.fake_records + $k.canaries) >= 0.9 * $k.records;
	.kinds.human as $h | .kinds.scraper as $s | .kinds.botnet as $b |
	($rotators == 0 or (fed_fake(.kinds.botnet) and fed_fake(.kinds.impersonator))) and
	($b.addresses == 0 or $b.flagged >= 0.8 * $b.addresses) and
	fed_fake(.kinds.stealth) and fed_fake(.kinds.headless) and fed_fake(.kinds.agent) and
	($h.requests > 0) and
	$h.flagged <= 0.05 * $h.addresses and
	(($h.status["403"] // 0) + ($h.status["429"] // 0)) <= 0.01 * $h.requests and
	($h.fake_records + $h.canaries) <= 0.01 * ([$h.records, 1] | max) and
	$h.slow <= 0.02 * $h.requests and
	($s.fake_records + $s.canaries) >= 0.9 * $s.records
' "$OUT/report.json" >/dev/null || { echo "FAIL: people were harmed, bots got real data, or the botnet went unseen" >&2; exit 1; }
echo "people came through untouched, scrapers and disguised bots were fed fake data, and the botnet was spotted"

# Headless crawlers click through the fake list pages they are served, so
# some of them ask for a canary record by id. The proxies must notice.
if [ "$(jq '.kinds.headless.requests // 0' "$OUT/report.json")" -gt 0 ]; then
	hits=0
	for port in 9090 9092; do
		n=$(curl -s "localhost:$port/metrics" | awk '/^tarpit_canary_hits_total/ {s += $2} END {print s + 0}')
		hits=$((hits + ${n%.*}))
	done
	[ "$hits" -ge 1 ] || { echo "FAIL: no request for a canary record was caught" >&2; exit 1; }
	echo "the proxies caught $hits requests for canary records"

	# And the webhook should have heard about it, signed.
	for _ in $(seq 1 20); do
		python3 scripts/webhook-receiver.py check "$OUT/webhooks.jsonl" "$hook_secret" canary.followed && break
		sleep 3
	done
	python3 scripts/webhook-receiver.py check "$OUT/webhooks.jsonl" "$hook_secret" canary.followed ||
		{ echo "FAIL: no signed canary.followed alert reached the webhook" >&2; exit 1; }
	echo "a signed alert for the canary hit reached the webhook"
fi

# The botnet's addresses should show up together as one linked crawl in
# the dashboard, not only one by one.
if [ "$(jq '.kinds.botnet.addresses' "$OUT/report.json")" -gt 0 ]; then
	largest=$(curl -sS --fail -H "Authorization: Bearer $TOKEN" "$CONTROL/v1/tenants/demo/analytics/chains?window=1h" | jq '[.[].clients] | max // 0')
	[ "$largest" -ge 5 ] || { echo "FAIL: the largest linked crawl has only $largest addresses" >&2; exit 1; }
	echo "the dashboard shows the botnet as one linked crawl of $largest addresses"

	# The same crawl should have reached the webhook, correctly signed.
	for _ in $(seq 1 30); do
		python3 scripts/webhook-receiver.py check "$OUT/webhooks.jsonl" "$hook_secret" chain.detected && break
		sleep 3
	done
	if ! python3 scripts/webhook-receiver.py check "$OUT/webhooks.jsonl" "$hook_secret" chain.detected; then
		curl -sS -H "Authorization: Bearer $TOKEN" "$CONTROL/v1/tenants/demo/webhooks/$hook_id/deliveries" >&2
		echo "FAIL: no signed chain.detected alert reached the webhook" >&2
		exit 1
	fi
	echo "a signed alert for the linked crawl reached the webhook"
fi

# Rotating the secret must not break the receiver: a delivery right after
# carries signatures from both the old and the new secret.
new_secret=$(curl -sS --fail -X POST -H "Authorization: Bearer $TOKEN" "$CONTROL/v1/tenants/demo/webhooks/$hook_id/rotate" | jq -r .secret)
: >"$OUT/webhooks.jsonl"
curl -sS --fail -o /dev/null -X POST -H "Authorization: Bearer $TOKEN" "$CONTROL/v1/tenants/demo/webhooks/$hook_id/test"
for secret in "$hook_secret" "$new_secret"; do
	python3 scripts/webhook-receiver.py check "$OUT/webhooks.jsonl" "$secret" ping ||
		{ echo "FAIL: a delivery after rotating the secret did not verify with both secrets" >&2; exit 1; }
done
echo "after a secret rotation, deliveries verify with the old and the new secret"
