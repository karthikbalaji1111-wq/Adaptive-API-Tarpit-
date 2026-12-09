# Adaptive API Tarpit

This is a reverse proxy that sits in front of an API and decides, for every request, whether the client is a person or a scraper. People go straight through. Scrapers are slowed down, refused, or quietly handed believable fake data, which makes scraping slow, expensive and unreliable.

Plain rate limiting is easy to get around. A scraper can rotate IP addresses, copy a browser's user agent and spread its traffic thin. So this engine looks at many signals together, shares what it learns across every proxy in the cluster, and keeps learning from the traffic it sees.

## What it is made of

There are three services.

The proxy is written in Go and every request passes through it. It works out who the client is, checks how fast that client has been sending requests and how risky it looks, runs the policy and acts on the result. Proxies keep no state of their own. Rates and scores live in Redis, so you can run one proxy or a hundred behind a load balancer.

The control plane holds configuration and access. One proxy fleet can protect many APIs, and each API is a tenant with its own hosts, upstream, policy, rates and scores. Policies are versioned in Postgres, and every change reaches all proxies within moments as a single bundle, so a proxy never runs half an update. If the control plane goes down, proxies keep running on the last bundle they had. People sign in with a password or any OpenID Connect provider and get a role per tenant. Scripts use API keys scoped to one tenant. Every change lands in an audit log. The control plane also serves a React dashboard.

The scorer is the part that learns. Each request becomes an event that the proxy sends to Kafka in the background, never on the request path. ClickHouse reads those events, and every few seconds the scorer turns each active client's recent behaviour into a risk score from 0 to 100 and writes it to Redis. The proxy fetches that score in the same Redis round trip it already makes to count the request, so scoring adds no latency.

## How it tells people from bots

The proxy fingerprints each client. It reads the client address from X-Forwarded-For only when the hop that added it is trusted. It takes the JA4 fingerprint of the TLS handshake, or reads it from a trusted CDN header. It notes which headers were sent and in what shape. It also checks every request against the browser its user agent claims to be: real Chrome sends matching client hints, Firefox and Safari never do, and every modern browser sends fetch metadata, a real Accept-Language, TLS 1.3 and HTTP/2. A request that contradicts its own claim is marked, and policies can act on that from the very first request. The sample policies only fool a client when its story falls apart in a way a person's setup cannot explain. A company proxy that inspects HTTPS makes its own TLS handshake but leaves the browser's headers alone, so a wrong handshake on its own is left to the scorer instead.

The scorer looks at ten things per client: request rate, how widely it spreads over pages, error rate, how rarely it sends a Referer, how regular its timing is, whether it walks ids in order, how rare its header set is, whether its TLS handshake fits its claimed browser, how often it contradicts that browser, and whether it picks up a crawl where another address just left off. That last one is how a botnet gives itself away. Each of its addresses looks quiet, but joined end to end they form one long crawl.

Two opinions are combined into the score. One measures how unusual a client looks next to the current population, using the median and typical spread so a few loud bots cannot shift what normal looks like. The other is a small logistic model that retrains every round, using clients the plain rules caught as examples of bots and long quiet sessions as examples of people. It never trains on its own verdicts. Every score is stored with plain reasons, such as "walks through ids in order", so you can always see why a client was treated the way it was.

## What it can do to a client

Allow forwards the request untouched. Throttle answers 429 once a client goes over its limit. Block answers 403.

Tarpit forwards the request but sends the real answer back a few bytes at a time. To the scraper it looks like a slow server rather than a ban, so it keeps waiting instead of switching addresses. Held connections come from a fixed pool with a hard time limit, so a flood of bots cannot exhaust the proxy.

Deceive keeps the exact shape of the real JSON but nudges prices, counts and other numbers. The changes are seeded by the client's id, so the same client always sees the same fake values and nothing looks inconsistent. One extra record with a canary id is slipped into each list. If that id shows up anywhere else, the control plane can say which client took it, from which address, and when. A crawler that comes back to ask for that record by id gives itself away on the spot, from whatever address it has moved to.

A policy is a list of rules checked from top to bottom, where the first match wins. A rule can match on path, method, user agent, address range, missing headers, browser contradictions, request rate per client or per address, risk score, and whether a client dropped its session cookie. The default policy is in deploy/policies/default.json, and deploy/policies/web-app.json adds session cookies for APIs that browsers use.

## What has been measured

On a two core slice of a small cloud machine, the proxy adds about a quarter of a millisecond to a request at the median and handles about 22,000 allowed requests a second. Blocked requests are cheaper, at about 37,000 a second, because they never reach the upstream. With Redis frozen, the proxy keeps answering within a few milliseconds instead of hanging. Checking a request for a canary id rides in the same Redis round trip as the rate counters and costs a few microseconds at most. The method and full numbers are in docs/performance.md.

A simulator plays people, declared scrapers, stealth crawlers, a rotating botnet, headless browsers, a TLS impersonator and AI agents against the full stack at once. It checks every record each client got back against the real data. In the latest run no person was refused, slowed or fed fake data. Declared scrapers, stealth crawlers, headless browsers and AI agents got fake data on every record, and all 27 botnet addresses were spotted.

Rotating crawlers are the hard case, because each address is new and gone again quickly. For sites used from a browser, the proxy can hand every client a signed session cookie. A real browser carries it from one address to the next and stays one client, while a crawler that rotates throws it away, and after a three second grace period that alone gets it fed fake data. Turning this on raised the fake share for a rotating botnet from 15% to 66% of its records, and for a bot that copies a browser's TLS handshake perfectly from 3% to 24%, with people still untouched.

A careful crawler keeps a separate cookie jar for each address instead. Against that, measured in the same simulation, the impersonator's fake share fell back to 2.8%. So the cookie can also be made to cost something: the browser earns it by running a small script the proxy serves, which solves a hash puzzle in about 70 milliseconds. A bot that runs no script never gets a cookie, and that brought the impersonator back to 24%. A crawler that does solve the puzzle pays for it on every address. docs/sessions.md explains how to turn this on, and docs/detection.md says plainly what remains open.

CI runs unit tests, lint, the dashboard tests, a full Docker end to end test, the simulator, a chaos test that freezes or stops each dependency while traffic flows, and a Kubernetes test that installs the Helm chart on a kind cluster and sends traffic through it. Every release is also installed from the published images and chart into a fresh cluster and tested the same way.

## Running it locally

You need Docker and Go. Run make up to start two proxies, the control plane, the scorer, Redis, Postgres, Redpanda, ClickHouse and a small demo API, then make seed to create a demo tenant with the default policy. The proxies listen on ports 8080 and 8082. The control plane and dashboard are on port 8081, where you can sign in as admin@example.com with the password change-me-local-password. Send the same request once as a browser and once with a python-requests user agent, and compare the prices you get back.

make test, make lint, make fuzz, make e2e, make simulate, make chaos and make loadtest run the same checks CI runs. make observe starts the stack with Prometheus, Grafana and Jaeger beside it.

## Running it in production

The Helm chart in deploy/helm/tarpit runs the three services with autoscaling proxies, disruption budgets, zone spreading, network policies, restricted pod security, optional Prometheus Operator resources and a Grafana dashboard. The proxy can end TLS itself with a certificate from cert-manager, reloaded on renewal without a restart, and call upstreams that use a private CA or mutual TLS. Each release publishes the chart and signed images for Intel and ARM to GHCR, so the chart can be installed from oci://ghcr.io/karthikbalaji1111-wq/charts/tarpit without cloning anything. deploy/terraform/aws builds a full AWS setup around it with EKS, ElastiCache, MSK, RDS and ClickHouse.

Teams that already run Envoy, nginx or Traefik can skip the extra hop. The proxy can answer those gateways' external authorization calls and tell them to allow, slow down or refuse each request. Fake data and slow trickling still need the full proxy. docs/gateways.md has working configuration for each.

All settings are environment variables, listed at the top of each service's main.go.

## Further reading

docs/architecture.md explains how the pieces fit and how each one fails. docs/production.md is the order to go live in, starting with a policy that only watches. docs/operations.md is the runbook, including what every alert means. docs/policy.md is the reference for writing policies, including trying a rule out in monitor mode before it acts. docs/api.md covers the control plane API, which also serves its own OpenAPI description at /v1/openapi.yaml, docs/security.md the security model, docs/performance.md the load tests, docs/gateways.md running behind Envoy, nginx or Traefik, docs/sessions.md the session cookies and challenges, docs/alerts.md the webhooks that report new bots, and docs/detection.md the simulator's results and what they taught. CHANGELOG.md lists what changed in each release.

## License

Apache License 2.0. See the LICENSE file.
