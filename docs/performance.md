# Performance

This page records what the proxy costs, how it was measured, and how to
measure it again. The numbers come from one small, shared cloud machine,
so read them as a floor and as a comparison between paths, not as a
promise for your hardware. Runs on that machine vary by about ten percent
from one to the next, so every comparison below was run back to back and
repeated.

## How it was measured

The test runs with `make loadtest`, which calls `scripts/loadtest.sh`. It
starts the demo API, Redis and one proxy on the same machine and drives
load with `tarpit-sim load`. The proxy is pinned to two cores with
`taskset` and `GOMAXPROCS=2`. Redis, the demo API and the load generator
share the other two cores, so the proxy never competes with them for CPU.

The proxy runs the default policy from `deploy/policies/default.json` and
keeps its rate counters in Redis, exactly as it does in production. Kafka
is left out, because events are sent in the background and never on the
request path; their cost is measured separately below. Tracing is off, as
it is whenever no OTLP endpoint is set. Each request carries a different
client address in X-Forwarded-For, spread over 50,000 addresses, so that
per-client rate rules behave as they would with real traffic from many
people rather than tripping on one very busy client.

Every request fetches one product, about 300 bytes of JSON. Each path is
measured for 15 seconds after a 3 second warm-up, first with 64 workers
sending as fast as answers come back, then with a single worker to show
what one request costs when nothing is queued in front of it.

The machine was a cloud VM with a 4 core Intel Xeon at 2.3 GHz and 15 GiB
of memory, running Go 1.26.0 and Redis 7.0.15.

## Results

Throughput with 64 workers, proxy on two cores:

    direct to the API              50,149 req/s   p50 1.08 ms   p99 5.72 ms
    proxy, allowed                 21,923 req/s   p50 2.50 ms   p99 8.56 ms
    proxy, blocked (403)           37,528 req/s   p50 1.39 ms   p99 6.55 ms
    proxy, deceived (fake data)    18,854 req/s   p50 2.93 ms   p99 9.40 ms
    proxy, allowed, Redis frozen   28,736 req/s   p50 1.84 ms   p99 7.36 ms

Latency with one worker:

    direct to the API              p50 100 us   p99 245 us
    proxy, allowed                 p50 360 us   p99 671 us
    proxy, blocked (403)           p50 170 us   p99 325 us
    proxy, deceived (fake data)    p50 350 us   p99 679 us

No request failed in any run.

## What the numbers say

On its own, the proxy adds about 0.25 ms to a request at the median and
about 0.4 ms at the 99th percentile. Most of that is the round trip to
Redis to count the request, plus the second hop to the upstream. The
request is decided, logged and forwarded in that time, including the
fingerprint, the policy match and the risk score lookup.

Two cores sustain about 22,000 allowed requests a second, so one core
handles about 11,000. Throughput grows with cores until Redis becomes the
limit, and the proxies share no state except Redis, so more capacity
comes from adding replicas. A Redis cluster spreads the counters by
client, so it scales out the same way.

Blocking costs about 40% less than forwarding, because a blocked request
never reaches the upstream. That matters during an attack, when most
traffic is the kind being refused.

Deception costs a little more than forwarding. The proxy still asks the
upstream for a real answer, so the fake one has the right shape, and then
rewrites the numbers in it on the way back.

## When Redis stops answering

The Redis frozen row is measured with Redis stopped by SIGSTOP, so calls
hang instead of failing fast, which is the worst kind of outage for a
client. The proxy fails open: the first few requests wait out the 50 ms
store timeout, then a circuit breaker stops calling Redis and probes it
once a second. Requests are judged without rate data in the meantime.
Throughput goes up rather than down, since the Redis round trip is
skipped, and the 99th percentile stays under 8 ms. Rate rules cannot fire
while Redis is away, so the tarpit is weaker during the outage, but the
site stays fast.

## Event cost

Every request hands an event to the Kafka producer. Emit never waits: the
event goes into a bounded buffer and is sent in batches. When the brokers
are down and the buffer is full, events are dropped and counted. The Go
benchmarks in `internal/events` measure what a request pays for this:

    BenchmarkKafkaEmit              about 1.1 us, 4 allocations
    BenchmarkKafkaEmitBrokersDown   about 1.0 us, 5 allocations

So a request pays the same small price whether Kafka is healthy or down,
and an outage cannot slow requests or grow memory past the buffer.

## Tarpit cost

Throughput means nothing for the tarpit, which holds connections open on
purpose. What matters is what each held connection costs. One client
floods until the burst rule holds every request it sends. Memory is read
with 1,000 and then 3,000 connections held, after a garbage collection,
and the difference is divided by the extra 2,000. That leaves out one time
costs such as warming the Redis and upstream connection pools.

    1,000 held   Go heap and stacks 58 MiB, process memory 88 MiB
    3,000 held   Go heap and stacks 134 MiB, process memory 182 MiB
    each extra held connection: about 39 KiB of Go heap and stacks,
    about 47 KiB of process memory

What is left is mostly what Go's HTTP server needs for any open request:
two goroutines, a 4 KiB read buffer and a 4 KiB write buffer. So the
default cap of 10,000 held responses needs about 500 MiB of memory on top
of the proxy's normal use. Size the cap, `TARPIT_MAX_TARPITTED`, to the
memory you give each proxy. When the pool is full, new tarpit decisions
are answered at once with a 429 instead, so a flood cannot push a proxy
out of memory. The `tarpit_tarpit_active` and `tarpit_tarpit_capacity`
metrics show how close each proxy is.

A slowed down answer that fits in 64 KiB is fetched from the upstream at
full speed and kept in memory, then dripped to the client from there. The
upstream connection goes back to the pool at once, and only the bytes the
client could receive before the tarpit's time limit are read. Answers
that could grow past 64 KiB in that time, and WebSocket upgrades, are
streamed from the upstream instead.

## What changed in December 2026

A profiling pass found these costs, and the numbers above are after the
fixes. Run back to back twice on the same machine, before and after:

    allowed          about 17,400 to 21,950 req/s, up about 26%
    deceived         about 17,000 to 18,500 req/s, up about 9%
    blocked          about 35,600 to 37,200 req/s, within noise
    Redis frozen     about 20,900 to 27,400 req/s, up about 31%
    held connection  about 60 KiB to 37 KiB of Go memory, 90 KiB to 48 KiB
                     of process memory

Single worker latency did not change beyond noise, because it is set by
the network round trips, not by the proxy's own work.

The fixes, biggest first:

The reverse proxy flushed after every write. For an ordinary answer that
meant two extra writes to the socket, one for the headers and one for the
body, and about a fifth of the proxy's CPU. It now leaves flushing to Go's
reverse proxy, which still flushes at once for event streams and bodies
of unknown length.

The tracing wrappers were added to every request even with no OTLP
endpoint set, where they cost several percent of CPU and recorded
nothing. They are now added only when tracing is configured. A caller's
trace headers still reach the upstream untouched either way.

Each held tarpit connection kept a 32 KiB copy buffer for the whole
drip, and for answers over 32 KiB it also kept an upstream connection
busy. Small answers are now buffered first, as described above.

The Redis client used its default 32 KiB read and write buffers on every
pooled connection, up to 256 of them, although each call is a few hundred
bytes. It now uses 4 KiB.

Request events were encoded with reflection, which was about 85% of the
cost of sending one. They are now written field by field, about three
times faster, and a test checks the output against encoding/json.

Log fields for each request were built even when nothing was logged, and
error bodies were encoded from a map on every refusal. Both are now built
only when needed.

## More than one proxy

Proxies keep no state of their own: every counter lives in Redis, keyed
by the client, so adding proxies adds capacity without changing what
any client is allowed. The Kubernetes test in CI checks this on a kind
cluster with three worker nodes and one proxy on each. A client inside
the cluster sends 90 searches through the proxy Service, which spreads
them over the proxies, against a limit of 30 a minute. If each proxy
counted alone, up to 90 would get through; the test requires that
about 30 do. It then restarts every proxy, one at a time, while a
client sends about twenty requests a second, and requires that none of
them fail. New proxies only take traffic once they are ready, and old
ones keep serving for proxy.drainSeconds after they are told to stop,
while the Service stops sending them traffic. In the run for commit
2942fbd, exactly 30 of the 90 searches got through, and all 1,768
requests sent during the rollout were answered with 200.

These runs share one machine, so they prove behaviour, not capacity.
Throughput grows with each proxy until Redis is the limit; at one
round trip per request, a single Redis shard handles well over 100,000
requests a second, and Redis Cluster spreads clients over more shards.

## Profiling a running proxy

When `TARPIT_ADMIN_API_TOKEN` is set, the proxy's admin port serves Go's
profiler under `/debug/pprof/`, behind that token. Without a token the
routes do not exist. For example, a 30 second CPU profile:

    curl -H "Authorization: Bearer $TOKEN" \
        "http://proxy:9090/debug/pprof/profile?seconds=30" > cpu.pb.gz
    go tool pprof -top cpu.pb.gz

## Running it yourself

You need Go, `redis-server` and `taskset` on the path. Then:

    make loadtest

`DURATION`, `CONCURRENCY`, `PROXY_CPUS` and `LOAD_CPUS` change the
defaults. On a machine with more cores, give the proxy more of them and
raise the concurrency until the direct row stops growing.

The Go benchmarks run without any services:

    make bench

`BenchmarkServeHTTP` in `internal/proxy` puts one request through the
proxy on each decision path with an in memory upstream and rate store, so
it shows the proxy's own work without the network.

## Session cookies and challenges

BenchmarkSessions in internal/proxy measures what sessions cost, with an
in memory store, on 4 cores, three runs each:

    request with sessions off           9.4 to 9.7 us
    request carrying a valid cookie    10.8 to 12.0 us
    handing out a challenge             5.5 to 5.9 us
    redeeming a solved challenge        7.3 to 8.0 us

So a request with a session costs about 1.5 microseconds more. That
covers checking the cookie's signature, removing it before the request
goes upstream, and the state store lookup that tells how long the client
has been around, which the drops_session rule needs. Behind Redis that
lookup is the one round trip the proxy already makes for rate limits.
Challenges stay off the request path: a browser asks for one and redeems
it once a day, and both are cheaper than a proxied request.

## Canary lookups

A request whose path or query holds something shaped like a canary id
(nine digits, a version 4 UUID or a long hex string) also asks the state
store whether that id was ever handed out. At most three ids are
checked. BenchmarkRedisHit in internal/state times one state lookup
against a real Redis on the same machine, on 4 cores, three runs each:

    client counters only                 45 to 48 us
    plus the per address counter         53 to 63 us
    plus one canary lookup               56 to 60 us

The canary lookup rides in the same pipeline as the address counter, so
it adds no round trip, and its cost sits inside the run to run noise of
a few microseconds. Requests with no id shaped segment or value skip it
entirely. Run it with TARPIT_BENCH_REDIS set to a Redis address and go
test with the bench flag; it skips itself without one.

## Scoring query

Each round reads the last ten minutes of traffic from ClickHouse. The
requests table is sorted by tenant and client, not by time, so this was
checked at volume: 30 million events spread over 20 hours, loaded in
time order as Kafka delivers them, on one ClickHouse 25.8 server. The
ten minute filter read 300,000 rows in 5 ms. ClickHouse merges parts
that arrived next to each other, so each part covers a stretch of time,
and the parts that end before the window are skipped without being read.
