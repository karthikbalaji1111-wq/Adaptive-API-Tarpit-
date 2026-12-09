# Control plane API

The control plane serves a JSON API under /v1 and the dashboard everywhere
else. The dashboard uses the same API as everyone else, so anything it can
do, a script can do too.

GET /v1/openapi.yaml returns an OpenAPI 3.1 description of every route,
open to anyone, for generating clients or loading into an API explorer. A
test fails the build if a route is added without it.

## Signing in

There are four ways to call the API.

A dashboard session comes from POST /v1/auth/login or from single sign-on.
It is an HttpOnly cookie. Any request that changes something must also
send the X-CSRF-Token header with the token returned at sign in.

An API key belongs to one tenant and carries a role in it. Send it as
Authorization: Bearer tp_... . Keys never need a CSRF token.

The admin token, set with TARPIT_ADMIN_TOKEN, acts as a superadmin. Keep it
for automation that manages tenants.

The read token, set with TARPIT_READ_TOKEN, can only read the bundle. It is
what the proxies use.

## Roles

Each person has one role in each tenant. From weakest to strongest:
viewer can read the tenant, its policy and its traffic. Analyst can also
read the audit log and look up canaries. Admin can also change the tenant,
publish policies and manage API keys. Owner can also manage members.
Superadmins can do everything in every tenant and are the only ones who
can create tenants or manage users.

A tenant the caller has no role in answers 404, so its existence is not
revealed.

## Errors

Every error is JSON with one field, error, holding a plain message. The
status codes mean:

    400  the request is malformed
    401  not signed in, or the token is wrong
    403  signed in, but the role is too weak, or the CSRF token is missing
    404  no such thing, or no access to it
    409  it already exists, the host is taken by another tenant, or the
         change would remove the tenant's last owner
    412  the policy changed since the version given in If-Match
    413  the request body is over one megabyte
    422  the request is well formed but the values are not valid
    429  too many failed sign ins or analytics calls; wait and try again
    503  analytics are unavailable because ClickHouse cannot be reached

## Endpoints

Authentication:

    GET    /v1/auth/config                 which sign in methods are on
    POST   /v1/auth/login                  {"email", "password"}
    POST   /v1/auth/logout
    GET    /v1/auth/me                     the caller, their tenants and roles
    POST   /v1/auth/password               {"current_password", "new_password"}
    GET    /v1/auth/oidc/login?next=/path  starts single sign-on
    GET    /v1/auth/oidc/callback          where the identity provider returns

Sign ins are limited to ten failures in fifteen minutes, per address and
per account. Passwords must be 12 to 256 characters. Changing a password
needs the current one and signs out every session. An account that has
no password signs in with single sign-on and cannot give itself one;
only a superadmin can.

Users, superadmin only:

    GET    /v1/users
    PATCH  /v1/users/{id}                  {"name", "disabled", "superadmin", "password"}

Every field is optional. Disabling a user or changing their password ends
all of their sessions. Nobody can disable or demote themselves.

Tenants:

    GET    /v1/tenants                     the tenants the caller can see
    POST   /v1/tenants                     superadmin only
    GET    /v1/tenants/{tenant}            viewer
    PATCH  /v1/tenants/{tenant}            admin

Creating a tenant takes {"id", "name", "hosts", "upstream",
"owner_email"}. The id is a short slug. Hosts are the Host header values
the tenant answers on, with an optional port; "*" matches every host no
other tenant claims. A host can belong to one tenant only. The owner is invited by email and gets the owner role. PATCH takes
any of name, hosts, upstream and disabled. Only a superadmin may change
hosts or upstream, since they decide where traffic goes.

Policies:

    GET    /v1/tenants/{t}/policy                       viewer, returns an ETag
    PUT    /v1/tenants/{t}/policy                       admin, send If-Match
    POST   /v1/tenants/{t}/policy/validate              viewer, checks without saving
    POST   /v1/tenants/{t}/policy/test                  viewer, what a policy does with one request
    GET    /v1/tenants/{t}/policy/history?limit=50      viewer
    GET    /v1/tenants/{t}/policy/versions/{version}    viewer
    POST   /v1/tenants/{t}/policy/rollback              admin, {"version"}

PUT publishes a new version. Send If-Match with the ETag from the last GET
so that a change made by someone else in between is refused with 412
instead of being overwritten. Rolling back publishes the old version
again as a new one.

Members and keys:

    GET    /v1/tenants/{t}/members                      admin
    PUT    /v1/tenants/{t}/members                      owner, {"email", "name", "role", "password"}
    DELETE /v1/tenants/{t}/members/{user}               owner
    GET    /v1/tenants/{t}/keys                         admin
    POST   /v1/tenants/{t}/keys                         admin, {"name", "role", "expires_in"}
    DELETE /v1/tenants/{t}/keys/{key}                   admin

PUT on members adds a person or changes their role. Only a superadmin may
send a password, and it is only used when the email belongs to nobody yet;
otherwise the person keeps their own. A key can have any role up to admin, never stronger than the
person who makes it, and expires_in is a duration such as 720h. The key
itself is shown once, in the answer to POST, and only its hash is kept.
A tenant can hold at most 50 keys that are neither revoked nor expired.

Audit and canaries:

    GET    /v1/tenants/{t}/audit?limit=100&before=ID    analyst
    GET    /v1/tenants/{t}/audit/export?since=TIME      admin
    GET    /v1/tenants/{t}/canaries/{token}             analyst

The audit log lists every change with who made it and when, newest first;
page backwards with before. A canary lookup says which client received a
planted record, from which address and when. Each lookup is itself
written to the audit log. The export streams the whole log as JSON
Lines, oldest first, for archiving before entries age out under
TARPIT_AUDIT_RETENTION_DAYS. since takes an RFC 3339 time, and each
export is recorded in the log before it starts.

Traffic, when ClickHouse is configured:

    GET    /v1/tenants/{t}/analytics/overview?window=1h          viewer
    GET    /v1/tenants/{t}/analytics/clients?window=1h&limit=50  viewer
    GET    /v1/tenants/{t}/analytics/clients/{client}?limit=100  viewer
    GET    /v1/tenants/{t}/analytics/chains?window=1h            viewer
    GET    /v1/tenants/{t}/analytics/cohorts?window=1h           viewer
    GET    /v1/tenants/{t}/analytics/canaries?window=1h          viewer

The window is a duration up to 168h. The overview has request counts by
action over time, the busiest rules, the added latency, and how many
requests asked for a canary record. Clients are listed riskiest first
with their latest score and reasons. One client's view adds its recent
requests and how its score moved over the last day. Chains are groups of clients the scorer
linked because each picked up a crawl where another stopped, largest
first, each with its riskiest members and the address each was last seen
on. Cohorts are request fingerprints shared by at least three addresses,
busiest first, with how many requests each sent and what share the proxy
acted on. A wide cohort the proxy mostly let through is worth a look: it
is often one crawler spread over many addresses. Canaries lists the
latest requests for canary records, newest first, with the client,
address and path; the canary lookup says who each one was served to.

Alert webhooks, for admins:

    GET    /v1/tenants/{t}/webhooks
    POST   /v1/tenants/{t}/webhooks                        {url, events, min_score, format}
    PATCH  /v1/tenants/{t}/webhooks/{id}                   any of url, events, min_score, format, disabled
    DELETE /v1/tenants/{t}/webhooks/{id}
    POST   /v1/tenants/{t}/webhooks/{id}/rotate             optional keep_old_secret_seconds
    POST   /v1/tenants/{t}/webhooks/{id}/test
    GET    /v1/tenants/{t}/webhooks/{id}/deliveries?limit=50

Creating a webhook and rotating its secret are the only times the secret
is returned. After a rotation the old secret keeps signing beside the new
one for a day, or for keep_old_secret_seconds (zero to seven days), and
the webhook's old_secret_until says until when. events defaults to client.flagged, chain.detected and
canary.followed,
min_score to 80, and format to json; slack sends one line of text for
chat tools instead. test sends a ping event at once and answers with how
the receiver replied, which is also recorded as a delivery. Each webhook
takes at most five test deliveries a minute per replica; more get 429
with Retry-After, so the button cannot be used to flood a URL. Every change
is written to the audit log. docs/alerts.md describes the payloads and
how to check signatures.

Bundle, for proxies and superadmins:

    GET    /v1/bundle
    GET    /v1/bundle/watch?after=VERSION&timeout=30s

watch answers as soon as a bundle newer than after exists, or with 204
when the timeout passes first. The timeout can be up to 60s. Proxies get
the copy each replica keeps in memory, encoded once and gzipped when they
send Accept-Encoding: gzip, as Go's HTTP client does by default.
Superadmins get it read fresh from Postgres, so a change shows up at
once whichever replica took it. An after higher than the control plane's
own version, as a proxy has after Postgres is restored from a backup,
raises the version past it, so every proxy takes the current bundle.

## Testing a policy

POST /v1/tenants/{t}/policy/test runs a policy on one request described
in the body, without sending any traffic. It uses the live policy, or a
draft given as policy:

    {
      "policy": { "rules": [ ... ] },
      "request": {
        "method": "GET",
        "path": "/api/products/1",
        "headers": { "User-Agent": "Mozilla/5.0 ..." },
        "ip": "203.0.113.7",
        "https": true,
        "ja4": "t13d1516h2_8daaf6152771_02713d6af862",
        "h2": "1:65536;2:0;4:6291456;6:262144|15663105|0|m,a,s,p",
        "requests_per_minute": 40,
        "ip_requests_per_minute": 40,
        "risk_score": 72,
        "has_session": false,
        "client_age_seconds": 60,
        "follows_canary": false
      }
    }

Every field of request is optional. Rates, score, session, age and
follows_canary stand in for what the proxy would know about the client
from live traffic; follows_canary says the client asked for a canary
record, and shows up among the contradictions.
The answer gives the action, the rule that decided (empty for the
default), a monitored rule that matched, whether a throttle would answer
429, and the browser contradictions the proxy would see. A draft that
does not validate gets 422 with the list of problems.

## Limits

Analytics endpoints answer at most 240 calls a minute per caller on each
replica, and 429 with Retry-After beyond that, because each one is a
ClickHouse query. The busiest dashboard page makes about 12 a minute.
List endpoints take limit from 1 to 500. Request bodies are capped at one
megabyte, and unknown JSON fields are refused so that a typo is reported
rather than ignored.
