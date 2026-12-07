#!/usr/bin/env bash
# Plays a realistic mix of clients through the local stack and prints how
# each kind was treated. It starts the stack if needed and adds the demo
# tenant, then runs tarpit-sim against both proxies' front door.
#
# Settings, all optional:
#   DURATION   how long to play traffic (default 3m; the scorer needs a
#              minute or two of history before risk rules start to bite)
#   OUT        directory for report.txt and report.json (default sim-report)
#   HUMANS, SCRAPERS, STEALTH, BOTNETS, BOTNET_SIZE   the client mix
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
$COMPOSE up -d --build --wait --wait-timeout 300
./scripts/seed.sh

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
args=(
	-target http://localhost:8080 -truth http://localhost:8000
	-duration "${DURATION:-3m}"
	-humans "${HUMANS:-20}" -scrapers "${SCRAPERS:-3}" -stealth "${STEALTH:-3}"
	-botnets "${BOTNETS:-1}" -botnet-size "${BOTNET_SIZE:-200}"
	-control "$CONTROL" -token "$TOKEN"
)
"$OUT/tarpit-sim" mix "${args[@]}" -json >"$OUT/report.json"
"$OUT/tarpit-sim" report "$OUT/report.json" | tee "$OUT/report.txt"

# People must come through untouched and almost never be flagged, the
# declared scrapers must be fed fake data, and most botnet addresses must be
# spotted. How much of a stealth crawler's or botnet's data is fake depends
# on how long the run is, so that is reported but not checked.
jq -e '
	.kinds.human as $h | .kinds.scraper as $s | .kinds.botnet as $b |
	($b.addresses == 0 or $b.flagged >= 0.8 * $b.addresses) and
	($h.requests > 0) and
	$h.flagged <= 0.05 * $h.addresses and
	(($h.status["403"] // 0) + ($h.status["429"] // 0)) <= 0.01 * $h.requests and
	($h.fake_records + $h.canaries) <= 0.01 * ([$h.records, 1] | max) and
	$h.slow <= 0.02 * $h.requests and
	($s.fake_records + $s.canaries) >= 0.9 * $s.records
' "$OUT/report.json" >/dev/null || { echo "FAIL: people were harmed, scrapers got real data, or the botnet went unseen" >&2; exit 1; }
echo "people came through untouched, scrapers were fed fake data and the botnet was spotted"
