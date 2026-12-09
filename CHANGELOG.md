# Changes

## Unreleased

Detection

- A rule's path_prefix is cleaned the same way as request paths, so a
  prefix written as /api//v1/ matches /api/v1/ requests. Since 0.4.0 it
  could match nothing.

Testing

- The demo shop also serves a record as /api/product?id=, and the
  simulated headless browser asks for half its records that way, so the
  CI simulation follows canaries through query strings too. A local run
  caught 21 canary requests, in line with runs before the change.

Operations

- Changing the traffic retention, TARPIT_RETENTION_DAYS or
  scorer.retentionDays, now changes how long ClickHouse keeps traffic.
  The limit was set only when the table was first made, so a later
  change was silently ignored.
- The scorer refuses to start when its scores would run out before the
  next round replaces them (TARPIT_SCORE_TTL not longer than
  TARPIT_SCORE_INTERVAL), which made risk rules switch off and on
  between rounds, or when its window is shorter than a round. A
  retention below one day is refused too, rather than replaced with 30.
- The proxy refuses a zero or negative TARPIT_UPSTREAM_TIMEOUT, which
  turned the limit off so a slow upstream could hold every request, and
  a zero or negative TARPIT_STATE_TIMEOUT, which was quietly replaced.
- The control plane refuses a TARPIT_SESSION_TTL under a minute, which
  signed people out as soon as they signed in, and negative alert
  intervals.

## 0.4.0

Upgrading

- Upgrade the proxies before publishing a policy that uses
  min_contradictions. An older proxy refuses a bundle with a field it
  does not know and keeps serving its last good one, so nothing breaks,
  but it stops taking policy changes until it is upgraded. Proxies
  before 0.4.0 only say so in their logs, as "received bundle is
  invalid".

Detection

- Canary ids are looked for in query values as well as path segments,
  including comma separated lists, so a crawler that asks for a record
  as /item?id= or for a batch as /items?ids= is caught like one that
  asks for /items/.
- drops_session and no_session no longer match CORS preflights, which
  browsers always send without cookies. Under the web-app policies a
  real browser's preflight was being deceived.
- A CORS preflight is checked only on its user agent and handshake.
  Chromium sends preflights without Accept-Language or client hints, so
  each one was flagged and slowed by 1.5 seconds under the sample
  policies.
- session.js solves its puzzle in slices of about 8 ms and pauses
  through a MessageChannel. It used to block the page for up to 48 ms
  at a time in Chromium, and to crawl in background tabs, where
  browsers slow setTimeout to once a second, which could leave a page
  without its session past the grace period.
- The sample policies no longer deceive a client whose TLS handshake or
  HTTP/2 order is wrong when nothing else is. People behind a company
  proxy or antivirus that inspects HTTPS have exactly that. A new match,
  min_contradictions, lets a rule ask for a wrong handshake plus at
  least one other contradiction, and catches every disguised bot in the
  simulator as before.
- TLS handshake rarity is measured in powers of ten, like header
  rarity. With most Chrome clients on one handshake, a person whose
  handshake a fifth of clients share scored 98.
- Header rarity is measured in powers of ten. People on a less common
  browser could score as high as scripts, and with simulated people who
  favour popular products two of twenty were flagged on that alone.
- Simulated people favour popular products, following a Zipf law, and
  the demo shop's catalog size can be set with DEMO_PRODUCTS.
- A rule can match no_session: no valid session cookie, from the first
  request, without the grace period drops_session gives. session.js
  sets window.tarpitSession, a promise pages can wait on before their
  first API call. deploy/policies/web-app-strict.json uses it on /api/,
  which took the rotating impersonator and botnet in the simulator to
  fake data on every record, and CI now simulates both web-app
  policies.
- A policy can observe instead of act. With observe set, every request
  is forwarded and the rule that would have changed it is recorded, so
  a new deployment can watch real traffic for a few days before it
  touches anyone. The policy page shows a banner while it does.

Security

- A deceived client can no longer open a WebSocket or switch to any
  other protocol. The upstream's stream went to it as is, real data
  included.
- Fake answers drop Content-Digest, Repr-Digest, Digest and Content-MD5,
  which describe the real body, so a client checking them could tell
  the body had been changed.
- A deceived client's HEAD request gets an answer that matches its GET.
  It used to get 502, a difference a crawler could use to tell it was
  being deceived.
- A rule's path_prefix is compared with the path's doubled slashes, dot
  segments and segment parameters removed. A client could walk around a
  rule on /api/ by asking for //api/, /x/../api/ or /api;a=b/, which
  many servers serve as /api/. Canary ids are found behind segment
  parameters too.
- A session cookie or proof of work challenge with a line break inside
  is refused. Go's base64 decoder skips line breaks, so one cookie could
  be spelled many ways and count as many sessions. The fuzzer found it.
- Failed sign ins are counted in Postgres and shared by every control
  plane replica, instead of in each replica's memory, so running more
  replicas no longer multiplies an attacker's guesses.
- The proxy bounds how long a client may take to send its whole
  request, a minute by default (TARPIT_READ_TIMEOUT). Before, a client
  could hold a connection open by sending its body a byte at a time.
  Such a client now gets 408; it used to get an empty 200.
- The control plane answers 413 for an oversized JSON body, which it
  used to call invalid JSON, and no longer calls a body that failed to
  arrive too large.
- The admin ports of every service bound how long a request may take to
  arrive and how large its headers may be, as the public ports do.
- The dashboard's content security policy also forbids base tags and
  form posts to other sites.
- An account that signs in with single sign-on can no longer set itself
  a password from its session. A stolen session could have planted one
  that outlived the person's removal from the identity provider.

Operations

- Each service has a healthcheck mode, "/app healthcheck" or "/app
  healthcheck ready", for Docker, ECS and other platforms that check
  health by running a command; the images have no shell or curl. The
  compose file uses it, so its proxies wait for a healthy control plane.
- A proxy accepts configuration bundles of up to 64 MiB. The cap was
  2 MiB, below what a few tenants with large policies reach, and a
  bigger bundle was refused as invalid JSON, leaving every proxy on its
  old configuration.
- After Postgres is restored from a backup, or when a proxy starts from
  a policy file with a higher version, the control plane raises its
  configuration version past the proxy's. Proxies only take newer
  versions, so they used to ignore every change until the count caught
  up with theirs.
- The control plane encodes each bundle once and sends it gzipped, where
  it used to encode it again for every waiting proxy. Five hundred
  tenants on the web-app sample policy make a 1.6 MB bundle that goes
  out as 33 KB.
- Proxies count the bundles they refuse in tarpit_config_rejected_total,
  and the TarpitConfigRejected alert fires on it, so a policy that every
  proxy refuses no longer goes unnoticed.
- An audit export that takes longer than the control plane's write
  timeout, as a large log on a slow link would, now arrives whole. It
  used to be cut off, sometimes between lines, so it looked complete.
- CI runs the state store tests against a real three node Redis
  Cluster, the shape ElastiCache runs in, so a key that leaves its
  client's hash slot fails the build.
- The control plane starts and stays ready while ClickHouse or Redis is
  down. Policies, accounts and the dashboard keep working, traffic
  views answer 503 until ClickHouse is back, and only a Postgres outage
  fails readiness. tarpit_dependency_up and the TarpitDependencyDown
  alert report each dependency.
- A proxy that gets its configuration from the control plane is not
  ready until the control plane has answered once, so a pod started
  during a control plane outage no longer joins the load balancer with
  no hosts to serve.
- ClickHouse can run as a replicated cluster. With
  TARPIT_CLICKHOUSE_CLUSTER (scorer.clickhouseCluster in the chart,
  clickhouse_cluster in Terraform) every table is created on each
  replica with ReplicatedMergeTree, and a DSN listing several replicas
  moves to the next one when a server stops answering. CI tests it on a
  two replica cluster.
- The Kubernetes test runs on four nodes with a proxy on each worker,
  checks that the proxies share one rate limit through Redis, and
  restarts every proxy under load without a failed request.
- The control plane's Postgres sessions use TCP keepalives, so when a
  control plane node dies without closing its connections, the alert
  watcher's lock is freed in about a minute rather than when the
  kernel gives up hours later.
- A scoring round that hangs on a slow ClickHouse query gives up after
  two intervals, before its lock runs out, so two scorers never write
  verdicts at once.
- docs/production.md gives the order to go live in, from observing to
  acting one rule at a time.

## 0.3.0

Detection

- Canary records now work as tripwires. When a client asks for a record
  by an id that exists only in fake data it was served, the request gets
  the follows_canary flag, which rules can match with follows_canary and
  the scorer counts. The check rides in the same Redis round trip as the
  rate counters. The sample policies keep feeding such clients fake data.
- A client that follows a canary stays marked for an hour, so
  follows_canary rules keep catching its later requests before the
  scorer has caught up. The mark is read in the same Redis script as the
  rate counters.
- The policy tester can mark a request as following a canary, so a rule
  on follows_canary can be tried before it goes live.

Alerts

- Tenants can add webhooks that hear about flagged clients and linked
  crawls within a minute of the scorer finding them. Deliveries are
  signed with HMAC-SHA256 and a timestamp, retried on failure, and
  recorded for a week. Admins manage them from a new alerts page or the
  API, and can send a test delivery or rotate a secret at any time.
- Webhooks can also hear about canary hits, with the client the canary
  was first served to, so a crawler's later visits from new addresses
  are tied back to the one that took the data. The clients page lists
  recent canary hits, each linked to a lookup of who it was served to.
- A webhook can ask for a one line Slack message instead of JSON, for
  posting straight into a chat channel.
- Alerts link to the dashboard page about each bot when
  TARPIT_DASHBOARD_URL is set, which the chart fills in from the ingress.
- One control plane replica sends at a time, chosen through a Postgres
  advisory lock. The same bot is reported at most once per quiet period.
- Webhook URLs cannot reach loopback, private or link-local addresses,
  checked on the address actually dialled. Test deliveries are limited
  to five a minute per webhook.
- Rotating a webhook secret no longer breaks the receiver. The old secret
  keeps signing beside the new one for a day, or as long as the caller
  asks up to seven days, and can be ended at once if it leaked.

Dashboard

- The policy page can show what a draft changes against the live policy
  before it is published, and what rolling back to an old version would
  change, as a line diff.
- Each webhook on the alerts page says when it last delivered, or why
  its latest delivery failed, without opening it.
- The overview counts canary hits in the chosen time range.
- Admins can download a tenant's whole audit log from the audit page, as
  JSON Lines streamed from a new export endpoint. Each export is itself
  recorded in the log.

Security

- Session cookies are decoded strictly. A loose decoder accepted 16
  spellings of each cookie, each read as a separate client, which let a
  crawler turn one solved proof of work puzzle into 16 sessions.
- Request events keep at most 2 KiB of path, 512 bytes of user agent and
  32 of method. A client could otherwise make every request store up to
  64 KiB of each in Kafka and ClickHouse.
- Slack alerts escape the paths and ids that bots choose. A crawler
  could otherwise ask for a path like /items/<!channel> and ping a whole
  channel, or slip a disguised link into an alert.

API

- The control plane serves an OpenAPI 3.1 description of itself at
  /v1/openapi.yaml. A test fails the build when a route is missing from
  it, and CI validates it.
- Analytics endpoints answer at most 240 calls a minute per caller, so a
  runaway script cannot load ClickHouse.
- A tenant can hold at most 50 live API keys.

Operations

- The chart can ship the Grafana dashboard as a ConfigMap for Grafana's
  sidecar, with monitoring.grafanaDashboard.enabled.
- Alert checks are counted by outcome, and a new alert,
  TarpitAlertsStalled, fires when none has succeeded for ten minutes.
- The control plane exports its API requests by route and status, and
  their answer times. A new alert, TarpitControlPlaneErrors, fires when
  more than 5% fail, and the Grafana dashboard charts both.
- The Terraform setup keeps a week of Valkey snapshots instead of one
  day, since the canary records that lookups depend on live there.
- make fuzz runs every fuzz test, and CI runs them on each push.
- A proxy that ends TLS itself loads a renewed certificate within a
  minute, without a restart, and keeps the old one if the new files do
  not load. It exports when its certificate expires, and a new alert,
  TarpitTLSCertExpiring, fires two weeks ahead. The chart can mount a
  certificate Secret, such as one from cert-manager, with
  proxy.tls.secretName.
- The proxy can call upstreams signed by a private CA, and present a
  client certificate to ones that require mutual TLS, with
  TARPIT_UPSTREAM_CA_FILE, TARPIT_UPSTREAM_CERT_FILE and
  TARPIT_UPSTREAM_KEY_FILE, or proxy.upstreamTLS in the chart.
- The Terraform setup can serve the public API over HTTPS, with TLS
  ended at the load balancer by an ACM certificate
  (proxy_certificate_arn) or at the proxy by a Kubernetes Secret
  (proxy_tls_secret), which keeps JA4 fingerprints.
- TARPIT_AUDIT_RETENTION_DAYS, or control.auditRetentionDays in the
  chart, keeps the audit log to a fixed number of days. Old entries are
  deleted hourly in small batches. The default still keeps everything.

## 0.2.0

Detection

- Fingerprints TLS with standard JA4, read from the handshake or from a
  trusted edge header named by TARPIT_JA4_HEADER, so values can be
  compared with what CDNs and threat feeds record.
- Checks every request against the browser its user agent claims to be:
  client hints, fetch metadata, Accept-Language, TLS version and ALPN.
  Policies can act on contradictions from the first request, and the
  scorer uses them as a tenth feature with a floor the model cannot lower.
- Checks the order of HTTP/2 pseudo-headers against the claimed browser,
  for edges that pass the client's HTTP/2 fingerprint in a header named
  by TARPIT_H2_HEADER. The sample policies treat a mismatch like a TLS
  mismatch.
- Links rotating botnet addresses into chains by runs of sequential ids,
  and shows each chain in the dashboard as one linked crawl.
- Groups clients by request fingerprint across addresses. The dashboard
  lists fingerprints shared by three or more addresses and what share of
  their requests the proxy acted on.
- Hands out signed per-tenant session cookies when a policy asks for
  them. A valid cookie keeps one client identity across addresses, and a
  drops_session rule catches clients that never send theirs back.
- Can require proof of work for that cookie. Browsers earn it by running
  a small script the proxy serves; clients that run no script never get
  one, and crawlers that keep a cookie jar per address pay for every
  address. Works behind gateways too.

Policies

- Rules can run in monitor mode: they record what they match, shown on
  the dashboard and in tarpit_monitored_matches_total, without acting.
- A policy can be tested on a described request, from the dashboard or
  at POST /v1/tenants/{t}/policy/test, before it is published.
- docs/policy.md documents every field.

Security

- Counts requests per address as well as per client, so rotating
  fingerprints cannot dodge rate limits.
- Clients can no longer hide decision headers or pull partial real data
  while deceived.
- Sign-in attempts are counted before they are checked, parallel password
  hashing is capped, slow request bodies are bounded, and only
  superadmins can redirect a tenant's traffic or set a member's first
  password.

Performance

- Events are encoded by hand instead of through reflection, and the data
  plane's cost per request and per held connection is lower. See
  docs/performance.md for the measurements.

Operations

- Fixed: on installs upgraded from 0.1.0, recreating the Kafka queue
  failed and events stopped reaching ClickHouse. The queue now lists its
  own columns and ignores fields it does not know.
- The Helm chart validates its values against a schema, so a typo or a
  short secret fails at install time.
- Each release is installed into a fresh kind cluster from GHCR and its
  image signatures are verified before it counts as published.
- New metric tarpit_session_challenges_total, with a Grafana panel.
- New optional secret TARPIT_SESSION_SECRET, session-secret in the Helm
  chart, and TARPIT_SESSION_SECRET_PREVIOUS to rotate it without
  dropping sessions.
- CI cancels a run when a newer push to the same branch supersedes it.

Simulator

- New kinds: headless browsers, TLS impersonators and AI agents.
- Reports which addresses the scorer flagged, and CI fails if people are
  harmed or bots get real data.
- The impersonator keeps one cookie jar per address, and simulated
  browsers run the session script.

## 0.1.0

First release: the proxy, control plane, scorer and dashboard, with Helm
and Terraform deployment, signed multi-architecture images and a bot
simulator.
