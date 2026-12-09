# Architecture

This page explains how the pieces fit together, what each one owns, and
why it was built that way. The README gives the short version.

## The three services

The proxy is the data plane. Every request to a protected API passes
through it. It is stateless: everything it needs to remember about a
client lives in Redis, and everything it needs to know about tenants and
policies arrives from the control plane as one versioned bundle. That is
what lets it scale out by adding replicas and lets any replica answer any
request.

The control plane owns configuration and people. It stores tenants,
policies, accounts, API keys and the audit log in Postgres, serves the
dashboard, and answers questions about traffic by querying ClickHouse.
It never sits on the request path. If it goes down, proxies keep running
on the last bundle they received.

The scorer is the part that learns. It reads recent traffic from
ClickHouse every few seconds, scores each active client, and writes the
scores to Redis. Several replicas can run; a lock in Redis lets one of
them work while the others stand by.

The control plane also tells people about bots. Every thirty seconds one
replica reads newly flagged clients, linked crawls and canary hits from
ClickHouse and posts signed alerts to each tenant's webhooks. A Postgres
advisory lock, held on its own connection, picks that replica, so adding
replicas never sends an alert twice. A claim row per webhook and bot,
written before sending, keeps the same bot from being reported again
within the quiet period even if the replica changes.

## What happens to one request

1. The proxy finds the tenant by the request's Host header. A host no
   tenant claims gets a 421.
2. It works out who the client is. The address comes from the connection,
   or from X-Forwarded-For when the previous hop is a trusted proxy. When
   the proxy terminates TLS it takes the JA4 fingerprint of the handshake;
   behind an edge that passes JA4 on, it reads it from TARPIT_JA4_HEADER
   instead. The header names the client sent are added to the mix, and
   the request is checked against the browser its user agent claims.
3. If the tenant's policy uses request rates or risk scores, one Redis
   round trip counts the request and reads back the client's current rate
   and risk score together, in a small Lua script. The keys carry a hash
   tag, so in Redis Cluster all of one client's keys live on the same
   shard. The same script reads whether the client followed a canary in
   the last hour. Path segments and query values shaped like canary ids
   are checked against the canary registry in the same pipeline. A policy
   that uses none of this never touches Redis.
4. The policy is run with the rate and score in hand. The first matching
   rule wins.
5. The proxy acts: forward, throttle with 429, block with 403, hold and
   trickle the response for a tarpit, or rewrite the response with fake
   numbers and a planted canary record.
6. An event describing the request and the decision goes into an
   in-memory buffer and is sent to Kafka in the background. The request
   never waits on Kafka.

A request is decided and forwarded in about 0.3 ms of added time; see
performance.md for how that was measured.

## How configuration moves

Every change to a tenant or policy runs in one Postgres transaction that
also bumps a single global version number and calls pg_notify. Each
control plane replica listens for that notification and rebuilds its copy
of the bundle, read in one consistent snapshot so it never mixes two
versions.

Proxies hold a long poll open against the control plane, asking for any
bundle newer than the one they have. The answer comes back the moment a
newer one exists, or after thirty seconds with nothing. Long polling was
chosen over streaming because it works through every load balancer and
proxy without special settings, and a proxy that misses one answer simply
asks again. Each proxy swaps the whole bundle in one step, so a request
is always decided by one consistent version.

Policies are versioned. Publishing takes an optional base version, and a
publish based on an old version is refused with 412, so two people editing
at once cannot overwrite each other without noticing. Rolling back
publishes an old version again as a new one, so history only grows.

## How events become scores

Proxies write events to a Kafka topic. ClickHouse reads that topic itself
through its Kafka engine and a materialized view, so there is no ingest
service to run. The events table is ordered by tenant, client and time,
partitioned by day, and expires after a set number of days.

Each round, the scorer runs one query that works out the features for each
client over the last ten minutes: request rate, how widely it spreads
over pages, error ratio, how rarely it sends a Referer, how regular its
timing is, whether it walks ids in order, how rare its header set is,
whether its TLS handshake fits the browser it claims to be, and how often
its requests contradict that browser. The query also
returns each client's runs: stretches of three or more ids asked for one
after another, with when each started and ended. From those the scorer
links any client whose run carries on exactly where another client's run
stopped, a moment later, and scores each client by the length of the
chain it is part of. That is how a botnet rotating through many
addresses shows up even though each address is quiet on its own.

Two opinions are combined into the score. The first is how unusual a
client is next to the current population, measured against the median
and median absolute deviation of each feature, so a few very loud bots
cannot shift the idea of normal. Rate is compared on a log scale, because
rates span many orders of magnitude. Each tenant gets its own idea of
normal once it has enough clients. Only clients seen at least ten times
help decide what normal is, which stops a botnet that sends a few
requests from each of thousands of addresses from becoming the norm. The
second opinion is a small logistic model that trains every round, using
clients caught by plain rules as examples of bots and long quiet sessions
as examples of people. Clients caught only because of their score are
never used as examples, so the model cannot learn from its own decisions.

The scores go to Redis with a time to live, so a client that goes quiet
drifts back to zero. They also go to ClickHouse with plain reasons, which
is what the dashboard shows when someone asks why a client was treated
the way it was.

## Failure behaviour

The design rule is that no dependency other than the protected API itself
may take the API down.

If Redis is slow or down, each proxy waits at most 50 ms per call. After
five failures in a row it sets Redis aside and lets one probe through each
second until Redis answers again, so an outage costs a handful of slow
requests instead of slowing every request. By default the proxy fails
open: requests are still decided by every rule that does not need Redis,
and rate and score rules are skipped. Readiness does not depend on Redis in
that mode, since a Redis outage would otherwise pull every proxy out of
the load balancer at once. Setting TARPIT_FAIL_OPEN=false refuses requests
instead, for APIs that would rather be unavailable than unprotected.

If Kafka is down, events wait in each proxy's buffer of 100,000 and are
dropped when it fills, which the events dropped metric reports. Requests
are never slowed.

If ClickHouse is down, the scorer skips rounds and the existing scores
keep working until they expire. The control plane starts and stays
ready without it: policies, accounts and the dashboard keep working,
and the traffic views answer 503 until ClickHouse is back, then recover
on their own. Redis is optional for the control plane in the same way,
since it only serves canary lookups there. Readiness only fails when
Postgres is down, and tarpit_dependency_up shows the state of each
dependency, optional or not.

If Postgres or the control plane is down, proxies keep the last bundle
and keep serving. Nobody can change configuration until it returns. A
proxy that starts during the outage has no bundle yet, so it reports
not ready until the control plane answers, and the load balancer keeps
sending traffic to the proxies that do have one. Giving proxies a policy
file with TARPIT_POLICY_FILE lets them start and serve from it instead.

If a webhook receiver is down, its alert is released and tried again
next round, and the rest of that round's alerts to it wait too, so it is
not flooded when it returns. If the replica sending alerts dies, its
Postgres session ends, the lock is freed, and another replica takes over
within a round.

scripts/chaos.sh tests each of these while traffic flows, and CI runs it
on every push. In the latest run, every phase served every request with a
200, and the 99th percentile stayed between 3.7 and 7.1 ms through each
outage, against 4.8 ms with everything healthy. Afterwards, events sent
while Redpanda was frozen reached ClickHouse, the scorer resumed on its
own, and proxies moved to a configuration published after the control
plane came back.

## Why these pieces

Go for the proxy and services, because it gives predictable latency, a
small memory footprint per connection, and a single static binary.

Redis for per-client state, because it is the one thing every proxy
touches on every request, and one round trip with a small Lua script is
as cheap as shared state gets. Redis Cluster spreads clients across
shards.

Kafka between the proxies and the warehouse, because it absorbs bursts
and lets ClickHouse fall behind and catch up without the proxies noticing.

ClickHouse for traffic, because the scorer's feature query aggregates
millions of rows every few seconds, which is what a column store is for.

Postgres for configuration, because tenants, policies and accounts are
small, relational and need transactions, and LISTEN and NOTIFY give change
propagation for free.
