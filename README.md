# Adaptive API Tarpit

This project sits in front of an API and decides, one request at a time, how each client should be treated. Normal users go straight through. Scrapers and abusive bots get slowed to a crawl, refused, or quietly fed believable fake data, so that scraping the API becomes slow, expensive and unreliable.

I built it because plain rate limiting is easy to get around. A scraper can rotate IP addresses, copy a browser's user agent, and spread its traffic thin. So instead of looking at one signal, this engine looks at several together, shares what it learns across every proxy in the cluster, and keeps learning from the traffic it sees.

## How it is put together

There are three services, plus the usual infrastructure around them.

The proxy is the data plane. It is a reverse proxy written in Go that every request passes through. For each request it works out who the client really is, looks up how fast that client has been sending requests and how risky it currently looks, runs the policy, and then acts. Proxies keep no state of their own, so you can run one or a hundred of them behind a load balancer.

The control plane owns configuration and access. One proxy fleet can protect many APIs at once, and each one is a tenant with its own host names, its own upstream, its own policy, and its own rates and scores, kept apart from every other tenant. Operators manage tenants through the control plane's API. Every policy version is saved in Postgres so changes can be audited and rolled back, and every change reaches all proxies within moments as one versioned bundle, so a proxy never runs half of an update. Proxies hold a long poll open to the control plane, and control plane replicas use Postgres LISTEN and NOTIFY to tell each other when something changed. If the control plane goes away, proxies keep running on the last bundle they had.

People sign in with a password or through single sign-on with any OpenID Connect provider. Each person has a role in each tenant: owners manage members, admins change settings, policies and keys, analysts can also look up who received a canary, and viewers can read. Scripts use API keys that belong to one tenant and can never be stronger than the person who made them. Only hashes of passwords, keys and session ids are stored, sign in attempts are rate limited, dashboard sessions need a CSRF token for any change, and every change lands in an audit log.

The scorer is the part that learns. Every request produces an event that the proxy sends to Kafka (Redpanda locally) without ever waiting on it. ClickHouse reads that topic directly. Every few seconds the scorer asks ClickHouse what each active client has been doing, turns that into a risk score from 0 to 100, and writes the scores to Redis. The proxy reads a client's score in the same Redis round trip it already makes for the request rate, so scoring adds no extra latency to a request.

## How a client is identified

The client IP is taken from X-Forwarded-For only when the hop that added it is a proxy we trust, so it cannot be faked from outside. When the proxy terminates TLS itself, it takes the standard JA4 fingerprint of the handshake. When TLS ends at a CDN or load balancer that can pass JA4 on, such as CloudFront, set TARPIT_JA4_HEADER to the header it uses and the proxy reads it from there, but only from trusted hops. This catches a lot of scrapers, because a script that copies a browser's user agent almost never copies its handshake. Finally, it notes which headers were sent, since real browsers send a fairly fixed set and quick scripts usually do not. These signals together make up the client id.

The proxy also checks every request against the browser its user agent claims to be. Chrome always sends client hints that agree with its user agent, Firefox and Safari never send them, every modern browser sends fetch metadata and a real Accept-Language, and every one of them offers TLS 1.3 and HTTP/2. Headless Chrome still names itself in its client hints even when its user agent is patched. A request that breaks one of these is marked, and policies can act on the marks from the very first request, before the client has any history.

## How the score works

For each client the scorer looks at ten things: how fast it sends requests, how widely it spreads over different pages, how often it hits errors, how rarely it sends a Referer, how machine-like the timing between requests is, whether it walks through ids in order, how rare its header set is, whether its TLS handshake matches the browser it claims to be, how often its requests contradict the browser it claims to be, and whether it picks up a crawl exactly where another address left off. That last one is how a botnet gives itself away: each of its addresses looks quiet on its own, but joined end to end they form one long crawl.

Two opinions are combined. The first asks how unusual the client looks next to everyone else right now. It measures each feature against the median and the typical spread of the current population, so a few loud bots cannot drag the idea of normal towards themselves, and only clients seen often enough help decide what normal is, so a botnet spread thinly over thousands of addresses cannot become the norm either. The second is a small logistic model that trains itself every round. Clients that the plain rules caught are its examples of bots, and long, quiet sessions with nothing but normal answers are its examples of people. Clients caught only because of their score are never used for training, so the model cannot feed on its own decisions. The model is saved in Redis, so a restart does not lose what it has learned, and a Redis lock makes sure only one scorer replica works at a time.

Every score is stored in ClickHouse with plain reasons, such as "walks through ids in order" or "sends requests at machine-like regular intervals", so it is always possible to see why a client was treated the way it was.

## What the proxy can do to a client

Allow forwards the request untouched. Throttle answers 429 once a client goes over its rate. Block refuses with 403.

Tarpit forwards the request, but holds it first and then sends the real response back a few bytes at a time. To the scraper it looks like a slow server, not a ban, so it keeps waiting instead of switching IP. Every tarpitted response takes a slot from a fixed pool and has a hard time limit, so a flood of bots cannot exhaust the proxy.

Deceive rewrites the response. It keeps the exact shape of the real JSON, so the scraper's parser keeps working, but quietly nudges prices, counts and other numbers. The changes come from a seed made from the client id, so the same client always sees the same fake numbers and a consistency check finds nothing wrong. Ids, paging fields, text and flags are left alone so that following links still works. One extra record is slipped into each list with a canary id tied to that client. If that id ever turns up somewhere else, the control plane can say exactly which client took it, from which IP, and when, and it records who asked. If a response cannot be faked safely, it is withheld rather than passed through.

## What a policy looks like

A policy is a list of rules checked from top to bottom, and the first match wins. A rule can match on path, method, user agent pattern, IP range, missing headers, ways the request contradicts the browser it claims to be, the client's request rate, or its risk score. A sample policy lives in deploy/policies/default.json. Policies are checked strictly before they are accepted, so a typo is rejected with a clear message instead of being ignored.

## Running it locally

You need Docker. This starts two proxies, the control plane, the scorer, Redis, Postgres, Redpanda, ClickHouse and a small demo API to protect:

```
make up
make seed
```

The seed step creates a demo tenant that answers on every host and gives it the sample policy. The proxies listen on ports 8080 and 8082, and their metrics are on 9090 and 9092. The control plane API is on 8081; sign in as admin@example.com with the password change-me-local-password. Try a request as a browser would send it, then the same request with a python-requests user agent, and compare the prices you get back.

The dashboard is at http://localhost:8081 once the stack is up. make observe starts the same stack with Prometheus, Grafana and Jaeger beside it.

## How it is tested

```
make test
make lint
make e2e
make simulate
make chaos
make loadtest
```

The unit tests cover every package, and the Postgres and ClickHouse tests run when TARPIT_TEST_POSTGRES_DSN and TARPIT_TEST_CLICKHOUSE_DSN point to databases they may wipe. The end to end test starts the whole stack in Docker and checks people, a declared scraper and a stealth bot that no rule can catch, along with sign in, the dashboard and the canary trail.

The simulator plays twenty people on real browser profiles, three declared scrapers, three stealth crawlers, a botnet rotating over two hundred addresses, two headless browsers, an impersonator that copies Chrome's handshake and headers exactly, and two AI agents, all at once. It reports what each could observe: refusals, slow answers, and how much of the data it got back was fake. Afterwards it asks the control plane which addresses the scorer rated as bots. CI fails the run if any person is refused, slowed or deceived, if a declared scraper, stealth crawler, headless browser or AI agent gets real data, or if fewer than four in five botnet addresses are spotted. The latest numbers, and the gaps that remain, are in docs/detection.md. It already earned its place: it caught a large botnet making ordinary people look like bots, which changed how the scorer decides what normal is.

The chaos test freezes Redis, Redpanda and Postgres, stops ClickHouse and the control plane, and restarts a proxy, each while traffic flows, and requires every request to get a fast, correct answer and every dependency to be picked up again afterwards. The load test measures what the proxy adds to each kind of decision; the numbers and the method are in docs/performance.md. CI runs all of this on every push.

## Configuration

Everything is set through environment variables, and each service lists its own at the top of its main.go.

For the proxy, the important ones are TARPIT_CONTROL_URL and TARPIT_CONTROL_TOKEN for the control plane, TARPIT_REDIS_ADDRS for shared state, TARPIT_KAFKA_BROKERS for events, TARPIT_TRUSTED_PROXIES for the networks your load balancers live in, TARPIT_JA4_HEADER when one of them passes on the JA4 fingerprint, and TARPIT_DECEPTION_SECRET, at least 32 characters, to turn on deception. TARPIT_FAIL_OPEN decides what happens if Redis is down: by default the proxy keeps serving and skips rate checks, because most APIs would rather stay up. A proxy can also run on its own without a control plane, using TARPIT_UPSTREAM_URL and an optional TARPIT_POLICY_FILE. Every service takes TARPIT_REDIS_TLS and TARPIT_KAFKA_TLS for managed services that require encryption in transit.

For the control plane, set TARPIT_DATABASE_URL, TARPIT_ADMIN_TOKEN and TARPIT_READ_TOKEN, each token at least 32 characters. TARPIT_BOOTSTRAP_ADMIN_EMAIL and TARPIT_BOOTSTRAP_ADMIN_PASSWORD create the first superadmin. TARPIT_REDIS_ADDRS enables canary lookups and TARPIT_CLICKHOUSE_DSN enables traffic analytics. Single sign-on is turned on with TARPIT_OIDC_ISSUER, TARPIT_OIDC_CLIENT_ID, TARPIT_OIDC_CLIENT_SECRET and TARPIT_OIDC_REDIRECT_URL. For the scorer, set TARPIT_CLICKHOUSE_DSN, TARPIT_REDIS_ADDRS, and TARPIT_CLICKHOUSE_KAFKA_BROKERS if ClickHouse should read events from Kafka itself.

## Using an existing gateway

Teams that already run Envoy, nginx or Traefik do not have to add a hop. The proxy can also answer those gateways' external authorization calls: the gateway asks before forwarding each request, and the tarpit counts it, scores it, runs the policy and says allow, slow down or refuse. Fake data and slow trickling need the full proxy, since a gateway never shows the tarpit the response. docs/gateways.md has working configuration for each, and the end to end test runs Envoy this way.

## Running it in production

deploy/helm/tarpit is a Helm chart for the three services, with autoscaling proxies, disruption budgets, zone spreading, network policies, hardened containers and optional Prometheus Operator resources. deploy/terraform/aws builds a full AWS setup around it: a three zone VPC, EKS in Auto Mode, Valkey on ElastiCache, MSK, Postgres on RDS and ClickHouse, then installs the chart. Pushing a version tag publishes signed multi-arch images and the chart to GHCR, so `helm install tarpit oci://ghcr.io/karthikbalaji1111-wq/charts/tarpit` works without cloning anything.

## Further reading

docs/architecture.md explains how the pieces fit together and how each one fails. docs/operations.md is the runbook, with what every alert means and what to do about it. docs/api.md is the control plane API reference, docs/security.md is the security model, docs/performance.md has the load test results, and docs/detection.md has the simulator's results and what they taught.
