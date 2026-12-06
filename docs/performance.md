# Performance

This page records what the proxy costs, how it was measured, and how to
measure it again. The numbers come from one small machine, so read them as
a floor and as a comparison between paths, not as a promise for your
hardware.

## How it was measured

The test runs with `make loadtest`, which calls `scripts/loadtest.sh`. It
starts the demo API, Redis and one proxy on the same machine and drives
load with `tarpit-sim load`. The proxy is pinned to two cores with
`taskset` and `GOMAXPROCS=2`. Redis, the demo API and the load generator
share the other two cores, so the proxy never competes with them for CPU.

The proxy runs the default policy from `deploy/policies/default.json` and
keeps its rate counters in Redis, exactly as it does in production. Kafka
is left out, because events are sent in the background and never on the
request path. Each request carries a different client address in
X-Forwarded-For, spread over 50,000 addresses, so that per-client rate
rules behave as they would with real traffic from many people rather
than tripping on one very busy client.

Every request fetches one product, about 300 bytes of JSON. Each path is
measured for 15 seconds after a 3 second warm-up, first with 64 workers
sending as fast as answers come back, then with a single worker to show
what one request costs when nothing is queued in front of it.

The machine was a cloud VM with a 4 core Intel Xeon at 2.3 GHz and 15 GiB
of memory, running Go 1.26.0 and Redis 7.0.15.

## Results

Throughput with 64 workers, proxy on two cores:

    direct to the API              40,799 req/s   p50 1.38 ms   p99 6.34 ms
    proxy, allowed                 17,885 req/s   p50 3.16 ms   p99 9.59 ms
    proxy, blocked (403)           33,279 req/s   p50 1.61 ms   p99 6.90 ms
    proxy, deceived (fake data)    17,523 req/s   p50 3.22 ms   p99 9.86 ms

Latency with one worker:

    direct to the API              p50 133 us   p99 322 us
    proxy, allowed                 p50 425 us   p99 861 us
    proxy, blocked (403)           p50 218 us   p99 468 us
    proxy, deceived (fake data)    p50 404 us   p99 779 us

No request failed in any run.

## What the numbers say

On its own, the proxy adds about 0.3 ms to a request at the median and
about 0.5 ms at the 99th percentile. Most of that is the round trip to
Redis to count the request, plus the second hop to the upstream. The
request is decided, logged and forwarded in that time, including the
fingerprint, the policy match and the risk score lookup.

Two cores sustain close to 18,000 allowed requests a second. Throughput
grows with cores until Redis becomes the limit, and the proxies share no
state except Redis, so more capacity comes from adding replicas. A Redis
cluster spreads the counters by client, so it scales out the same way.

Blocking is almost twice as cheap as forwarding, because a blocked request
never reaches the upstream. That matters during an attack, when most
traffic is the kind being refused.

Deception costs about the same as forwarding. The proxy still asks the
upstream for a real answer, so the fake one has the right shape, and then
rewrites the numbers in it on the way back. The rewrite itself is a small
part of the cost.

## Tarpit cost

Throughput means nothing for the tarpit, which holds connections open on
purpose. What matters is what each held connection costs. The test sends
2,000 requests at once from one client until the burst rule holds every
one of them, then reads the proxy's memory:

    2,000 connections held, memory grew by about 204 MiB,
    roughly 104 KiB per held connection

So the default cap of 10,000 held responses needs about 1 GiB of memory
on top of the proxy's normal use. Size the cap, `TARPIT_MAX_TARPITTED`, to
the memory you give each proxy. When the pool is full, new tarpit
decisions are answered at once with a 429 instead, so a flood cannot
push a proxy out of memory. The `tarpit_tarpit_active` and
`tarpit_tarpit_capacity` metrics show how close each proxy is.

## Running it yourself

You need Go, `redis-server` and `taskset` on the path. Then:

    make loadtest

`DURATION`, `CONCURRENCY`, `PROXY_CPUS` and `LOAD_CPUS` change the
defaults. On a machine with more cores, give the proxy more of them and
raise the concurrency until the direct row stops growing.
