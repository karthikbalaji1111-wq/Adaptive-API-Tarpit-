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
ADMIN_TOKEN=loadtest-admin-token-0123456789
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
redis_pid=$!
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
	TARPIT_ADMIN_API_TOKEN=$ADMIN_TOKEN \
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
# Redis frozen mid flight: calls hang instead of failing fast. The proxy
# fails open, and its breaker stops waiting on Redis after a few calls.
kill -STOP "$redis_pid"
load "proxy, allowed, Redis frozen" -url http://127.0.0.1:8091/api/products/7 "${browser[@]}"
kill -CONT "$redis_pid"
# One worker at a time shows what the proxy adds to a single request,
# without any queueing behind other requests.
echo
echo "Latency, one worker:"
CONCURRENCY=1 paths

# The tarpit holds connections open on purpose, so throughput means
# nothing there. What matters is what each held connection costs. One
# client floods until the burst rule holds every request it sends. The
# cost is read twice, with 1,000 and then 3,000 held, and the difference
# is divided by the extra 2,000. That leaves out one time costs such as
# warming the Redis and upstream connection pools.
echo
echo "Tarpit, cost of each held connection:"
upstream_conns() {
	# Each open upstream connection has one write loop goroutine.
	curl -s -H "Authorization: Bearer $ADMIN_TOKEN" "127.0.0.1:9191/debug/pprof/goroutine?debug=1" |
		awk '/^[0-9]+ @/ {n = $1} /persistConn\).writeLoop/ {s += n} END {print s + 0}'
}
sample() {
	# Collect garbage first, so the numbers show memory in use.
	curl -sf -o /dev/null -H "Authorization: Bearer $ADMIN_TOKEN" "127.0.0.1:9191/debug/pprof/heap?gc=1"
	local m
	m=$(curl -s 127.0.0.1:9191/metrics)
	held=$(awk '/^tarpit_tarpit_active /{print int($2)}' <<<"$m")
	goheap=$(awk '/^go_memstats_(heap_inuse|stack_inuse)_bytes /{s += $2} END {print int(s / 1024)}' <<<"$m")
	rss=$(awk '/^VmRSS/{print $2}' "/proc/$proxy_pid/status")
	conns=$(upstream_conns)
}
floods=()
flood() {
	taskset -c "$LOAD_CPUS" "$BIN/tarpit-sim" load -c "$1" -duration "$2" -warmup 0s \
		-url http://127.0.0.1:8091/api/products/7 "${browser[@]}" >/dev/null &
	floods+=($!)
}
flood 1000 30s
sleep 12
sample
held1=$held goheap1=$goheap rss1=$rss
echo "  $held1 held: Go heap and stacks $((goheap1 / 1024)) MiB, RSS $((rss1 / 1024)) MiB, $conns upstream connections open"
flood 2000 18s
sleep 12
sample
echo "  $held held: Go heap and stacks $((goheap / 1024)) MiB, RSS $((rss / 1024)) MiB, $conns upstream connections open"
extra=$((held - held1))
if [ "$extra" -gt 0 ]; then
	echo "  each extra held connection: about $(((goheap - goheap1) / extra)) KiB of Go heap and stacks, $(((rss - rss1) / extra)) KiB of RSS"
fi
wait "${floods[@]}" || true
