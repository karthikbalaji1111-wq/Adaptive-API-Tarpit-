# Adaptive API Tarpit

This project sits in front of an API and decides, one request at a time, how each client should be treated. Normal users go straight through. Scrapers and abusive bots get slowed to a crawl, refused, or quietly fed believable fake data, so that scraping the API becomes slow, expensive and unreliable.

I built it because plain rate limiting is easy to get around. A scraper can rotate IP addresses, copy a browser's user agent, and spread its traffic thin. So instead of looking at one signal, this engine looks at several together, shares what it learns across every proxy in the cluster, and keeps learning from the traffic it sees.

## How it is put together

There are three services, plus the usual infrastructure around them.

The proxy is the data plane. It is a reverse proxy written in Go that every request passes through. For each request it works out who the client really is, looks up how fast that client has been sending requests and how risky it currently looks, runs the policy, and then acts. Proxies keep no state of their own, so you can run one or a hundred of them behind a load balancer.

The control plane owns the policy. Operators change the policy through its API, every version is saved in Postgres so changes can be audited and rolled back, and new versions reach every proxy within moments. Proxies hold a long poll open to the control plane, and control plane replicas use Postgres LISTEN and NOTIFY to tell each other when something was published. If the control plane goes away, proxies keep running on the last policy they had.

The scorer is the part that learns. Every request produces an event that the proxy sends to Kafka (Redpanda locally) without ever waiting on it. ClickHouse reads that topic directly. Every few seconds the scorer asks ClickHouse what each active client has been doing, turns that into a risk score from 0 to 100, and writes the scores to Redis. The proxy reads a client's score in the same Redis round trip it already makes for the request rate, so scoring adds no extra latency to a request.

## How a client is identified

The client IP is taken from X-Forwarded-For only when the hop that added it is a proxy we trust, so it cannot be faked from outside. When the proxy terminates TLS itself, it also fingerprints the TLS handshake, in a way close to JA4. This catches a lot of scrapers, because a script that copies a browser's user agent almost never copies its handshake. Finally, it notes which headers were sent, since real browsers send a fairly fixed set and quick scripts usually do not. These signals together make up the client id.

## How the score works

For each client the scorer looks at eight things: how fast it sends requests, how widely it spreads over different pages, how often it hits errors, how rarely it sends a Referer, how machine-like the timing between requests is, whether it walks through ids in order, how rare its header set is, and whether its TLS handshake matches the browser it claims to be.

Two opinions are combined. The first asks how unusual the client looks next to everyone else right now. It measures each feature against the median and the typical spread of the current population, so a few loud bots cannot drag the idea of normal towards themselves. The second is a small logistic model that trains itself every round. Clients that the plain rules caught are its examples of bots, and long, quiet sessions with nothing but normal answers are its examples of people. Clients caught only because of their score are never used for training, so the model cannot feed on its own decisions. The model is saved in Redis, so a restart does not lose what it has learned, and a Redis lock makes sure only one scorer replica works at a time.

Every score is stored in ClickHouse with plain reasons, such as "walks through ids in order" or "sends requests at machine-like regular intervals", so it is always possible to see why a client was treated the way it was.

## What the proxy can do to a client

Allow forwards the request untouched. Throttle answers 429 once a client goes over its rate. Block refuses with 403.

Tarpit forwards the request, but holds it first and then sends the real response back a few bytes at a time. To the scraper it looks like a slow server, not a ban, so it keeps waiting instead of switching IP. Every tarpitted response takes a slot from a fixed pool and has a hard time limit, so a flood of bots cannot exhaust the proxy.

Deceive rewrites the response. It keeps the exact shape of the real JSON, so the scraper's parser keeps working, but quietly nudges prices, counts and other numbers. The changes come from a seed made from the client id, so the same client always sees the same fake numbers and a consistency check finds nothing wrong. Ids, paging fields, text and flags are left alone so that following links still works. One extra record is slipped into each list with a canary id tied to that client. If that id ever turns up somewhere else, the proxy's admin API can say exactly which client took it, from which IP, and when. If a response cannot be faked safely, it is withheld rather than passed through.

## What a policy looks like

A policy is a list of rules checked from top to bottom, and the first match wins. A rule can match on path, method, user agent pattern, IP range, missing headers, the client's request rate, or its risk score. A sample policy lives in deploy/policies/default.json. Policies are checked strictly before they are accepted, so a typo is rejected with a clear message instead of being ignored.

## Running it locally

You need Docker. This starts two proxies, the control plane, the scorer, Redis, Postgres, Redpanda, ClickHouse and a small demo API to protect:

```
make up
make push-policy
```

The proxies listen on ports 8080 and 8082, and their metrics are on 9090 and 9092. Try a request as a browser would send it, then the same request with a python-requests user agent, and compare the prices you get back.

To run the tests:

```
make test
make lint
make e2e
```

The Postgres and ClickHouse tests run when TARPIT_TEST_POSTGRES_DSN and TARPIT_TEST_CLICKHOUSE_DSN point to databases they may wipe. The end to end test starts the whole stack, sends traffic from twenty people, a declared scraper and a stealth bot that no rule can catch, and checks that people are never slowed, the scraper gets traceable fake data, and the scorer finds the stealth bot on its own. CI runs all of it on every push.

## Configuration

Everything is set through environment variables, and each service lists its own at the top of its main.go.

For the proxy, the important ones are TARPIT_UPSTREAM_URL for the API being protected, TARPIT_REDIS_ADDRS for shared state, TARPIT_KAFKA_BROKERS for events, TARPIT_CONTROL_URL and TARPIT_CONTROL_TOKEN for the control plane, TARPIT_TRUSTED_PROXIES for the networks your load balancers live in, and TARPIT_DECEPTION_SECRET, at least 32 characters, to turn on deception. TARPIT_FAIL_OPEN decides what happens if Redis is down: by default the proxy keeps serving and skips rate checks, because most APIs would rather stay up.

For the control plane, set TARPIT_DATABASE_URL, TARPIT_ADMIN_TOKEN and TARPIT_READ_TOKEN. For the scorer, set TARPIT_CLICKHOUSE_DSN, TARPIT_REDIS_ADDRS, and TARPIT_CLICKHOUSE_KAFKA_BROKERS if ClickHouse should read events from Kafka itself.

## Where it is going

Next comes a multi tenant dashboard with proper access control and live views of what the engine is doing, and after that load tests, chaos tests, Kubernetes and Terraform for deploying it for real.
