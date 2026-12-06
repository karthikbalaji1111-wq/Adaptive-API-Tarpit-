# Adaptive API Tarpit

This project sits in front of an API and decides, one request at a time, how each client should be treated. Normal users go straight through. Scrapers and abusive bots get slowed down, refused, and in later stages fed believable fake data, so that scraping the API becomes slow, expensive and unreliable.

I built it because plain rate limiting is easy to get around. A scraper can rotate IP addresses, copy a browser's user agent, and spread its traffic thin. So instead of looking at one signal, this engine looks at several together and shares what it learns across every proxy in the cluster.

## How it is put together

There are two services.

The proxy is the data plane. It is a reverse proxy written in Go that every request passes through. For each request it works out who the client really is, checks how fast that client has been sending requests, runs the current policy, and then either forwards the request or answers it directly. Proxies keep no state of their own, so you can run one or a hundred of them behind a load balancer.

The control plane owns the policy. Operators change the policy through its API, every version is saved in Postgres so changes can be audited and rolled back, and new versions are pushed to every proxy within moments. Proxies hold a long poll open to the control plane, and the control plane replicas use Postgres LISTEN and NOTIFY to tell each other when something was published. If the control plane goes away, proxies keep running on the last policy they had.

Request rates are shared through Redis, so a client that spreads its traffic over many proxies is still counted as one client. The counting uses a sliding window built from two fixed buckets, which costs one round trip per request and works with a single Redis or a Redis Cluster.

## How a client is identified

The client IP is taken from X-Forwarded-For only when the hop that added it is a proxy we trust, so it cannot be faked from outside. When the proxy terminates TLS itself, it also fingerprints the TLS handshake, in a way close to JA4. This catches a lot of scrapers, because a script that copies a browser's user agent almost never copies its handshake. Finally, it notes which headers were sent, since real browsers send a fairly fixed set and quick scripts usually do not. These signals together make up the client id.

## What a policy looks like

A policy is a list of rules checked from top to bottom, and the first match wins. A rule can match on path, method, user agent pattern, IP range, missing headers, or the client's current request rate. The action can be allow, throttle or block. A sample policy lives in deploy/policies/default.json, and policies are checked strictly before they are accepted, so a typo is rejected with a clear message instead of being ignored.

## Running it locally

You need Docker. This starts two proxies, the control plane, Redis, Postgres and a small demo API to protect:

```
make up
make push-policy
```

The proxies listen on ports 8080 and 8082. Try a request as a browser would send it, then the same request from curl's default user agent, and you will see the second one refused. Send around seventy search requests split across both ports and you will see the shared limit kick in. Metrics are on ports 9090 and 9092 under /metrics.

To run the tests:

```
make test
make lint
```

The Postgres tests run when TARPIT_TEST_POSTGRES_DSN points to a database they are allowed to wipe. CI runs all of them.

## Configuration

Everything is set through environment variables. For the proxy, the important ones are TARPIT_UPSTREAM_URL for the API being protected, TARPIT_REDIS_ADDRS for shared state, TARPIT_CONTROL_URL and TARPIT_CONTROL_TOKEN for the control plane, and TARPIT_TRUSTED_PROXIES for the networks your load balancers live in. TARPIT_FAIL_OPEN decides what happens if Redis is down: by default the proxy keeps serving and skips rate checks, because most APIs would rather stay up. For the control plane, set TARPIT_DATABASE_URL, TARPIT_ADMIN_TOKEN and TARPIT_READ_TOKEN. The full list is at the top of each service's main.go.

## Where it is going

This is the first stage. Next comes a streaming pipeline into ClickHouse with a scoring service that learns what normal traffic looks like, the tarpit and deception responses, a multi tenant dashboard with proper access control, and finally load tests, chaos tests, Kubernetes and Terraform for deploying it for real.
