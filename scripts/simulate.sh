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
)
"$OUT/tarpit-sim" mix "${args[@]}" -json >"$OUT/report.json"
"$OUT/tarpit-sim" report "$OUT/report.json" | tee "$OUT/report.txt"
