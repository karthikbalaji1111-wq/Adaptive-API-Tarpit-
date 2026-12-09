# Writing policies

A policy is a JSON document that decides what happens to every request
for one tenant. The control plane stores it, keeps every version, and
ships it to every proxy within a second or two of a change. It can be
edited in the dashboard or through the API (see api.md), and checked
without saving at POST /v1/tenants/{t}/policy/validate. The proxy refuses
a policy with unknown fields, so a typo fails loudly instead of being
ignored.

deploy/policies/default.json is a good starting point for an API, and
deploy/policies/web-app.json for an API that a site's own pages call.

## The shape of a policy

    {
      "default_rate_limit_per_minute": 600,
      "default_ip_rate_limit_per_minute": 0,
      "session": { ... },
      "rules": [ ... ]
    }

default_rate_limit_per_minute is how many requests a minute a client may
send when no rule matched, and default_ip_rate_limit_per_minute the same
for every client behind one address together. Zero turns either off.
session turns on session cookies; it is described in sessions.md.

## Rules

Rules are checked from top to bottom and the first one that matches
decides. Put narrow allow rules, such as an office address range, first,
and broad catch-alls last.

    {
      "id": "scraping-tools",
      "description": "Declared scraping libraries.",
      "match": { "user_agent_regex": "(?i)python-requests|scrapy|curl" },
      "action": "deceive"
    }

id is required, unique within the policy, and made of lowercase letters,
digits, dashes and underscores. It shows up in metrics, events and the
dashboard, so keep it short and stable. description is free text for
the people who read the policy later.

## Matching

Every condition given must hold for a rule to match. A rule with an
empty match matches everything.

- path_prefix: the request path starts with this, such as /api/search.
  The path is compared with doubled slashes, dot segments and segment
  parameters removed, so //api/search, /x/../api/search and
  /api;a=b/search match too, as many servers would serve them all as
  /api/search. Matching is case sensitive.
- methods: one of these methods, in uppercase.
- user_agent_regex: the User-Agent matches this Go regular expression,
  at most 512 bytes.
- cidrs: the client address is in one of these ranges. IPv4 addresses
  written as IPv6 match their IPv4 ranges.
- missing_headers: the request lacks at least one of these headers.
- contradictions: the request contradicts the browser its user agent
  claims in one of these ways: headless, no_client_hints,
  client_hints_mismatch, no_fetch_metadata, no_accept_language,
  tls_mismatch, h2_mismatch, or any for all of them. These are known on the very
  first request. detection.md explains each one.
- min_contradictions: the request contradicts its claimed browser in at
  least this many ways, from 1 to 7. With contradictions, one of those
  must be among them. The sample policies use it to deceive a wrong TLS
  handshake or HTTP/2 order only when something else is wrong as well,
  because a company proxy or antivirus that redoes TLS gives real people
  a wrong handshake and nothing else. If none of your users sit behind
  one, you can deceive on the handshake alone.
- min_requests_per_minute: the client already sends at least this many
  requests a minute.
- min_ip_requests_per_minute: the client's address does, counting every
  client behind it.
- min_risk_score: the scoring service rates the client at least this
  high, from 0 to 100.
- drops_session: the client has been around longer than the session
  grace period and has no session cookie. Needs the session block.
- no_session: the request has no valid session cookie, from the first
  request on, with no grace period. Only for paths a page calls after
  waiting for window.tarpitSession; sessions.md explains. Needs the
  session block.
- follows_canary: the request path or query holds the id of a canary
  record, which exists only in fake data the proxy served, or the client
  asked for one in the last hour. Only a client working through deceived data
  asks for one. detection.md explains how it works.

Conditions on rates, scores, sessions and canaries need the shared state store.
The proxy only asks it when some rule uses them.

## Actions

- allow forwards the request.
- throttle forwards it while the client stays under the rule's
  rate_limit_per_minute, or the address under ip_rate_limit_per_minute,
  and answers 429 with Retry-After above that. At least one of the two
  is required.
- block answers 403.
- tarpit forwards the request but holds the answer for delay_ms and then
  sends it at bytes_per_second, at least 16, for at most max_seconds, up
  to 300. A client in a tarpit gets real data, very slowly.
- deceive answers with data that keeps the real shape but changes the
  numbers, and plants a canary record. The same client always sees the
  same fake values. A tarpit block is optional and slows the fake answer
  down too.

    {
      "id": "slow-crawl",
      "match": { "min_requests_per_minute": 120 },
      "action": "tarpit",
      "tarpit": { "delay_ms": 2000, "bytes_per_second": 512, "max_seconds": 30 }
    }

Refusing a bot tells it to switch addresses. Wasting its time or
poisoning its data does not, which is why the sample policies prefer
tarpit and deceive for anything that is clearly a bot. Keep in mind that
a tarpit still hands over real data in the end. For a client you know is
scraping, such as one that followed a canary, deceive is the stronger
choice, with a tarpit block if it should also be slowed.

## Trying a rule out first

Set monitor to true on a rule to run it on live traffic without acting
on it. A monitored rule that matches is recorded with the request, and
the rules after it decide as if it were not there.

    {
      "id": "drops-session",
      "monitor": true,
      "match": { "drops_session": true, "user_agent_regex": "Mozilla/" },
      "action": "deceive"
    }

The dashboard's overview lists each monitored rule with how many
requests and clients it matched, the client page shows which of a
client's requests it matched, and tarpit_monitored_matches_total counts
the matches per tenant and rule. Once the clients it would have caught
look like bots, remove monitor and publish. Only the first monitored
rule that matches a request is recorded.

## Watching before acting

A policy with observe set to true runs every rule on live traffic and
acts on none of them. Each request is forwarded as it is, and the rule
that would have changed it is recorded with the request, the same way a
monitored rule is. A throttle rule is only recorded once the client is
over its limit, and the default limit is recorded as default-limit. The
proxy also never refuses a request for a down state store in this mode.

    {
      "observe": true,
      "rules": [ ... ]
    }

This is the way to put the tarpit in front of a real API for the first
time. Leave it observing for a few days, check on the overview that the
clients each rule would have caught are bots, adjust what is not, then
publish the policy without observe. docs/production.md walks through it.

## Testing a rule

The policy page in the dashboard has a card that runs the draft in the
editor on a request described by hand, and says what would happen and
which rule decided. The same check is available to scripts and CI at
POST /v1/tenants/{t}/policy/test, described in api.md.

## Changing a live policy

Every save creates a new version, and the API refuses a save based on
an old version, so two people cannot overwrite each other. Any earlier
version can be restored with POST /v1/tenants/{t}/policy/rollback. Each
change is written to the audit log with who made it.

On the policy page, Review changes shows the draft against the live
policy as a line diff before it is published, and viewing an old version
shows what rolling back to it would change.
