# Security model

The tarpit is itself an attack target: it sits in front of an API, it is
the first thing a hostile client talks to, and its control plane can turn
protection off. This page lists what it defends against, how, and what it
leaves to the operator.

## What it is protecting against

Scrapers that copy data in bulk, from honest libraries to stealth crawlers
that copy a browser's headers and spread their traffic over thousands of
residential addresses. Abusive automation that hammers expensive
endpoints. And, for the control plane, anyone who would like to change
policies, read traffic data, or learn which client took a canary.

It is not a web application firewall. It does not inspect payloads for
injection attacks, and it does not stop volumetric floods that fill the
network before reaching it; put it behind a provider that does.

## The proxy as an exposed service

The proxy treats every request as hostile. Header size, header read time
and idle connections are all bounded, and so is the time a client may
take to send its whole request, a minute by default (TARPIT_READ_TIMEOUT,
proxy.readTimeout in the chart). A client that trickles its body a byte
at a time is cut off there and told 408, and it is not counted as an
upstream error. Answers have no such limit, because the tarpit sends
them slowly on purpose. The gateway decision port uses the same read
limit, and every service's admin port bounds reads at thirty seconds. Client addresses come from
X-Forwarded-For only when the previous hop is in TARPIT_TRUSTED_PROXIES,
walking the chain from the right, so a client cannot pick its own address
by sending the header. On AWS the chart's load balancer keeps the real
client address, so no header needs to be trusted at all.

Holding connections is what a tarpit does, so it is the obvious way to
exhaust one. Every held response takes a slot from a fixed pool and has a
hard time limit; when the pool is full, new tarpit decisions are answered
at once with 429 instead. Deceived responses are built in memory up to a
size cap, and a response that cannot be faked safely is withheld rather
than passed through real.

The proxy tells the upstream what it decided in a few X-Tarpit headers.
It removes any such headers a client sent before adding its own, so the
upstream can trust them. They are added after the reverse proxy drops the
headers a client names in Connection, so a client cannot use that to
strip them either.

The admin port, which serves metrics and the canary lookup, is meant for
the cluster network only. The chart puts it on a separate Service that
network policy restricts to the monitoring namespace, and the canary
lookup also requires its own token.

## Deception and canaries

Fake data has to be believable and consistent, and it must never leak
real data by accident. Fake numbers are derived from a keyed hash of the
deception secret and the client's identity, so the same client always
sees the same values, and nobody without the secret can tell which values
are real. Identifiers, paging fields, text and flags are left alone so
that following links keeps working and nothing reveals the rewrite.

A deceived client must never see a real body. Its requests lose any
Range or conditional headers, so the upstream always sends a whole answer
that can be rewritten, and any success other than 200 or 204, such as 206
Partial Content, is withheld, as is a switch to another protocol such as
a WebSocket, whose stream could not be rewritten. A fake answer carries no ETag,
Last-Modified or content digest, which describe the real body and would
give the rewrite away. A HEAD request gets the real status and
type, but not the real body's length, ETag or Last-Modified, which would
not match the fake a GET returns.

Each list gains one planted record whose id is a canary tied to that
client. The registry of canaries lives in Redis. Looking one up through
the control plane needs the analyst role in that tenant, another tenant's
canary answers 404, and every lookup is written to the audit log.

Changing the deception secret makes earlier canaries untraceable. Treat it
as a long lived key.

Session cookies, for policies that turn them on, are HttpOnly,
SameSite=Lax, Secure whenever the client came over HTTPS, and carry only
a random id and an HMAC over the tenant and that id. A cookie from one
tenant is not valid on another, a forged or altered cookie is treated as
no cookie at all, and the proxy strips its own cookie before forwarding,
so the upstream never sees it.

## Accounts and access

Passwords are hashed with argon2id at the parameters OWASP recommends,
and must be 12 to 256 characters. A sign in for an unknown email still
runs a full hash, so response time does not reveal which emails exist.
Failures are limited to ten in fifteen minutes per address and per
account. Each attempt is counted before its password is checked, so a
burst of requests sent at once cannot get more tries than that. The
count is kept in Postgres and shared by every control plane replica, so
adding replicas gives an attacker no more guesses, and only SHA-256
hashes of the address and email are stored. Only a few password hashes
run at a time, since each takes 19 MiB of memory and signing in needs no
account.

Session ids, API keys and tokens are random 256 bit values. Only their
SHA-256 hashes are stored, so a copy of the database does not let anyone
sign in. Sessions are HttpOnly, SameSite=Lax and Secure cookies, and any
change made with a session needs the X-CSRF-Token header as well, which a
cross site request cannot send. Disabling a user or changing a password
ends every one of their sessions.

Single sign-on uses OpenID Connect with state, nonce and PKCE, all kept in
a short lived cookie scoped to the callback path. A person is matched by
the issuer and subject the provider gives, and the first sign in links
only to an account that was already invited with that verified email.

Roles are checked on every request, per tenant. A tenant the caller has no
role in answers 404, not 403, so tenant names do not leak. An API key can
never be stronger than the person who made it, and can never be an
owner. The last owner of a tenant cannot be removed or demoted.

Some changes are kept for superadmins even inside a tenant. Hosts and
upstream decide where proxies send traffic; a tenant admin who could set
them could point the proxy at an internal address, such as a cloud
metadata service, and read the answers, or claim hosts meant for others.
Setting a first password for a new member is the other: whoever sets it
knows it, and would keep a way into the account after the person is
added to other tenants. For the same reason an account that signs in
with single sign-on cannot give itself a password: someone holding a
stolen session could otherwise plant one that keeps working after the
identity provider disables the person.

The machine admin token acts as a superadmin and the read token can only
read the bundle. Both must be at least 32 characters, and must differ.

Every change to a tenant, policy, member, key or user is written to the
audit log in the same transaction as the change itself, so there is no
change without a record. The app never edits an entry. It deletes old
ones only when TARPIT_AUDIT_RETENTION_DAYS asks it to.

## The dashboard

The dashboard is a static app served by the control plane, with a strict
Content-Security-Policy that allows scripts only from the same origin,
X-Frame-Options DENY, nosniff, and no-store on every API answer.

## Data and transport

Proxies send each event with the client's address, path, user agent and
decision. That is personal data in many places. It stays in ClickHouse
for the configured number of days, 30 by default, and then expires.

The Terraform setup encrypts every store at rest. Redis and Kafka are
reached over TLS, Postgres requires TLS, and each data service accepts
connections only from the cluster's nodes. Inside the cluster, traffic
between the services is plain HTTP; use a service mesh if your policy
requires encryption there too.

## Containers

Images are distroless, with no shell or package manager. Every container
runs as a non-root user on a read-only file system, drops every Linux
capability, and uses the runtime's default seccomp profile, which the
namespace enforces with the restricted Pod Security Standard. Pods do not
mount a Kubernetes service account token, since none of them talk to the
Kubernetes API.

## Changing fingerprints

Rates and scores are kept per client fingerprint, which includes the user
agent and the set of headers sent. A client that changes either on every
request looks new each time, so a per client limit alone never fires.
Addresses are much harder to change, so a policy can also count requests
per address, across every client behind it: ip_rate_limit_per_minute on a
throttle rule, default_ip_rate_limit_per_minute for requests no rule
matched, and min_ip_requests_per_minute to match busy addresses in any
rule. Many people can share one address behind a company or carrier NAT,
so address limits should sit well above the per client ones. Addresses
are only counted when a rule uses them, so policies without these fields
cost nothing extra.

## Session cookies have one spelling

A session cookie is a random id and a signature, both in unpadded
base64. Unpadded base64 leaves a few spare bits in the last character,
and a loose decoder ignores them, which once gave every cookie 16 valid
spellings. Each spelling read as a separate session, and so as a separate
client with its own rate budget; with proof of work on, one solved puzzle
became 16 identities. Cookies and challenges are now decoded strictly, a
test tries every last character, and a fuzz test checks that any cookie
the proxy accepts is the one spelling it would have written.

## Fuzzing

The parsers that read untrusted input are fuzzed: policies sent to the
API, session cookies, webhook signatures, request paths and queries
scanned for canary ids, the path cleaning rules match on, and the
browser and HTTP/2 headers. make fuzz runs each for 30 seconds, and CI
runs each for 20 seconds on every push, keeping any input that fails so
it can be added as a regression case.

## Dependencies

Every push runs govulncheck, which reports known vulnerabilities only
in the Go code the services actually call, with the Go release the
images are built with, and npm audit on what the dashboard ships.
Dependabot proposes updates to Go modules, npm packages, workflow
actions and base images every week, and to Terraform providers every
month.

## Reporting a problem

Please report security issues privately to the repository owner rather
than in a public issue.
