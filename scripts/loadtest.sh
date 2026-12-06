#!/usr/bin/env bash
# Measures what the proxy costs on each decision path. It runs the demo
# API, Redis and one proxy on this machine, then drives load straight at
# the API and through the proxy, and prints throughput and latency.
#
# The proxy is pinned to its own CPU cores so the load generator and the
# demo API do not steal from it. Results depend on the machine; compare
# the rows with each other, not with numbers from somewhere else.
#
# Settings, all optional:
#   DURATION      how long to measure each path (default 20s)
#   CONCURRENCY   concurrent workers (default 64)
#   PROXY_CPUS    cores for the proxy, as taskset takes them (default 0,1)
#   LOAD_CPUS     cores for everything else (default 2,3)
#
# Needs redis-server and taskset. Run it with: make loadtest
set -euo pipefail

cd "$(dirname "$0")/.."
DURATION=${DURATION:-20s}
CONCURRENCY=${CONCURRENCY:-64}
PROXY_CPUS=${PROXY_CPUS:-0,1}
LOAD_CPUS=${LOAD_CPUS:-2,3}
BIN=$(mktemp -d)
pids=()
cleanup() {
	for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
	wait 2>/dev/null || true
	rm -rf "$BIN"
}
trap cleanup EXIT

go build -trimpath -o "$BIN/" ./cmd/demo-api ./cmd/tarpit-proxy ./cmd/tarpit-sim

taskset -c "$LOAD_CPUS" redis-server --port 6391 --save '' --appendonly no >/dev/null &
pids+=($!)
DEMO_LISTEN_ADDR=127.0.0.1:8011 taskset -c "$LOAD_CPUS" "$BIN/demo-api" >/dev/null 2>&1 &
pids+=($!)
cpus=$(( $(tr ',' '\n' <<<"$PROXY_CPUS" | wc -l) ))
GOMAXPROCS=$cpus \
	TARPIT_LISTEN_ADDR=127.0.0.1:8091 \
	TARPIT_ADMIN_ADDR=127.0.0.1:9191 \
	TARPIT_UPSTREAM_URL=http://127.0.0.1:8011 \
	TARPIT_POLICY_FILE=deploy/policies/default.json \
	TARPIT_REDIS_ADDRS=127.0.0.1:6391 \
	TARPIT_TRUSTED_PROXIES=127.0.0.1/32 \
	TARPIT_DECEPTION_SECRET=loadtest-deception-secret-0123456789abcdef \
	TARPIT_LOG_LEVEL=error \
	taskset -c "$PROXY_CPUS" "$BIN/tarpit-proxy" >/dev/null 2>&1 &
pids+=($!)
proxy_pid=$!

for _ in $(seq 1 50); do
	curl -sf -o /dev/null 127.0.0.1:9191/readyz && curl -sf -o /dev/null 127.0.0.1:8011/healthz && break
	sleep 0.2
done

browser=(-H "User-Agent: Mozilla/5.0 (X11; Linux x86_64) Chrome/131.0" -H "Accept: application/json" -H "Accept-Language: en-US")
# Requests are spread over many client addresses so that per-client rate
# rules stay out of the way, the way real traffic from many people does.
load() {
	local name=$1
	shift
	printf '%-28s ' "$name"
	taskset -c "$LOAD_CPUS" "$BIN/tarpit-sim" load -c "$CONCURRENCY" -duration "$DURATION" -warmup 3s -clients 50000 "$@"
}

paths() {
	load "direct to the API" -url http://127.0.0.1:8011/api/products/7 "${browser[@]}"
	load "proxy, allowed" -url http://127.0.0.1:8091/api/products/7 "${browser[@]}"
	load "proxy, blocked (403)" -url http://127.0.0.1:8091/api/products/7 -H "User-Agent: Mozilla/5.0"
	load "proxy, deceived (fake data)" -url http://127.0.0.1:8091/api/products/7 -H "User-Agent: python-requests/2.32" -H "Accept: */*"
}

echo "proxy on cores $PROXY_CPUS, load and upstream on cores $LOAD_CPUS, $DURATION per path"
echo
echo "Throughput, $CONCURRENCY concurrent workers:"
paths
# One worker at a time shows what the proxy adds to a single request,
# without any queueing behind other requests.
echo
echo "Latency, one worker:"
CONCURRENCY=1 paths

# The tarpit holds connections open on purpose, so throughput means
# nothing there. What matters is what each held connection costs. One
# client floods until the burst rule holds every request it sends.
echo
rss() { awk '/^VmRSS/{print $2}' "/proc/$proxy_pid/status"; }
before=$(rss)
taskset -c "$LOAD_CPUS" "$BIN/tarpit-sim" load -c 2000 -duration 15s -warmup 0s \
	-url http://127.0.0.1:8091/api/products/7 "${browser[@]}" >/dev/null &
flood=$!
sleep 12
held=$(curl -s 127.0.0.1:9191/metrics | awk '/^tarpit_tarpit_active /{print $2}')
after=$(rss)
wait "$flood" || true
echo "tarpit: ${held:-0} connections held, proxy memory grew by $(( (after - before) / 1024 )) MiB"
if [ "${held:-0}" -gt 0 ]; then
	echo "about $(( (after - before) / ${held%.*} )) KiB per held connection"
fi
