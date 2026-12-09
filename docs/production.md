# Putting the tarpit in front of a real API

This is the order to go live in. operations.md says how to deploy and
run the services; this page says how to bring real traffic through them
without hurting anyone while you learn what that traffic looks like.

The short version: deploy, send traffic through with a policy that only
observes, watch it for a few days, fix what would have caught people,
then let it act one step at a time.

## Before any traffic

Check these first. Each one is cheap now and painful to change later.

The client address. If anything sits in front of the proxy, such as a
load balancer, CDN or ingress, list its addresses in
TARPIT_TRUSTED_PROXIES (proxy.trustedProxies in the chart). Without it
every request looks like it comes from the load balancer, and every
per-address limit and score is wrong. Send a request from a known
address and find it on the dashboard's clients page to confirm.

Where TLS ends. The proxy only sees a client's JA4 fingerprint if it
ends TLS itself or the edge passes it in a header. Decide this before
launch, because the fingerprint is one of the strongest signals and
switching later changes every client's identity. operations.md covers
both setups.

Caching in front. A CDN or cache in front of the proxy must not keep
answers for the paths your rules watch. A cached real answer is served
to every client without reaching the proxy, so a scraper gets real data
and is never seen. Fake answers are always sent as private and no-store,
so they never land in a shared cache, but real ones do whenever the
upstream allows it. Pass those paths through uncached, or have the
upstream mark them private.

Secrets. Create the Secret yourself and name it in
secrets.existingSecret. Set TARPIT_DECEPTION_SECRET and
TARPIT_SESSION_SECRET to long random values and keep them. Changing the
deception secret changes every fake answer, and changing the session
secret without TARPIT_SESSION_SECRET_PREVIOUS logs every session out.

Failure mode. TARPIT_FAIL_OPEN is true by default: if Redis is down,
requests go straight through. Keep it that way for an API whose
availability matters more than its scraping. Set it to false only if
letting unchecked traffic through is worse than refusing it.

Alerts. Load deploy/prometheus/alerts.yml, or turn on the chart's
Prometheus Operator rules, and route them somewhere a person reads.
Every alert has a section in operations.md that says what to do.

## Day one: observe

Create the tenant and give it a policy with observe set to true and the
rules you expect to want, for example a copy of deploy/policies/web-app.json
with observe added. In this mode every request is forwarded untouched,
the proxy never refuses one because a store is down, and each request
records the rule that would have changed it. The policy page in the
dashboard shows a banner while a policy is observing.

Then point a small share of traffic at the proxy, one host or a few
percent through weighted DNS or the load balancer, and check that
nothing changed for real users: upstream errors, latency and
tarpit_upstream_errors_total should look the same as before. The proxy
adds well under a millisecond (performance.md).

## The first days: check what it would have done

Leave it observing for at least a few days, so that a full weekly cycle
of real users, scheduled jobs and partner integrations has passed
through. Each day, look at the overview. It lists every rule with how
many requests and clients it would have caught, and
tarpit_monitored_matches_total counts the same per rule.

For each rule, open a sample of the clients it caught on the clients
page. They should look like bots: no session cookie, a tool's user
agent, odd header order, sequential ids, high and steady rates. When
real users show up, the usual causes are:

A shared address. Offices, mobile carriers and VPNs put many people
behind one address. Raise ip_rate_limit_per_minute, or rely on the per
client limits instead.

A partner or internal job. Give it an API key or an allow rule matched
on its path, address or header, above the rules that catch it.

A limit set from guesses. Raise it to sit above the busiest real user
you can find, with room to spare.

A company proxy or antivirus that inspects HTTPS. People behind one
send its TLS handshake instead of their browser's, so the client page
shows tls_mismatch or h2_mismatch and nothing else, often for many
people from one company's addresses. The sample policies leave a wrong
handshake on its own to the scorer. If a rule of yours deceives on it,
add min_contradictions set to 2, so it also needs something else to
be wrong.

Adjust the policy and publish it, still observing. The policy tester on
the same page, or POST policy/test, checks a change against a request
you describe before it goes live. Repeat until a few days pass with no
real user in any rule's list.

## Going live: act in steps

Do not switch every rule on at once. Publish the policy without observe,
but with monitor still set on every rule you are less sure of. Monitor
works like observe for one rule: it records and does nothing. Then
remove monitor from one rule at a time, starting with the safest:

First the rules that throttle, because a person who hits a limit only
waits. Then the rules that tarpit, which slow a client down but still
give it real answers. Deceive comes last, because it serves made up data
and is the one a person must never get.

Give each step a day or two. Watch for support tickets, a drop in
successful requests from real users, and the bots changing behaviour,
which shows up as new clients appearing on the overview. Any step can be
undone in seconds from the policy history, or with POST policy/rollback,
and every change is in the audit log.

Widen the share of traffic going through the proxy only when the steps
before have been quiet, until all of it does.

## After launch

Turn on alert webhooks (alerts.md) so new bots and canary hits reach a
channel. A canary hit means someone used data that only a deceived
client was ever given, which is the clearest proof the tarpit is
catching the right clients.

Before changing a live policy later, add new rules with monitor set and
take it off once they look right. Restore an earlier version rather
than editing by hand if something goes wrong.

Keep the dashboard's clients page in mind when someone reports being
blocked. Filter it by their address or user agent, and the client's
page shows each decision and which rule made it.
