# Session cookies and challenges

Rotating crawlers are hard to catch one address at a time, because each
address is new and gone again before there is much to judge. A real
browser behaves differently in one useful way: it carries its cookies
from one address to the next. The proxy can use that, in two steps that
build on each other.

## Plain session cookies

Add a session block to a tenant's policy and the proxy gives every new
client a cookie, signed for that tenant. From then on a valid cookie
decides who the client is, whatever address or user agent it arrives
with, so a person whose phone moves from wifi to mobile data keeps one
history. The proxy removes its own cookie before forwarding, so the
upstream never sees it.

A rule can then match drops_session. It holds for a client that has been
around longer than the grace period, three seconds by default, and has
still not sent back the cookie it was given. A client's first requests
are never matched, because a page often fires several requests before
the first answer arrives.

The block takes cookie, the cookie's name; max_age_hours, how long a
browser keeps it, 24 by default; and grace_seconds. deploy/policies has a
web-app policy that turns all of this on.

Earning a session with proof of work takes three round trips, for the
script, the challenge and the answer, plus the solving itself. On a slow
mobile network, with half a second per round trip, that comes to about
two seconds, close to the default grace of three. A site with many
visitors on slow networks should raise grace_seconds to five or ten, or
better, have its pages wait for window.tarpitSession before calling the
API, which takes the race away altogether.

CORS preflights, the OPTIONS requests a browser sends before calling an
API on another origin, never carry cookies, so the session rules leave
them alone.

Leave it off for APIs that are called by programs rather than browsers,
or from a different site without credentials. Those clients have no
reason to send cookies back, and drops_session would match all of them.

## Proof of work

Plain cookies catch crawlers that throw cookies away, which rotating
crawlers usually do. A crawler can keep one cookie jar per exit address
instead, and then every address keeps its cookie and looks like a quiet
visitor again.

Setting proof_of_work_bits in the session block closes that. The proxy
stops handing the cookie out on ordinary answers, and a client has to
earn it: fetch a challenge, find a number whose SHA-256 together with
the challenge starts with that many zero bits, and trade the answer for
the cookie. The site's pages load a small script from the proxy that
does this in the background:

    <script src="/.well-known/tarpit/session.js" async></script>

The script has no dependencies, needs no build step, and fires a
tarpit:session event on the document when the cookie is set. At 16 bits
it takes about 70 milliseconds in Node on one core, and a similar time in
a browser. Each extra bit doubles that. The script works in slices of
about 8 milliseconds, so the page never stalls, and keeps going at full
speed in a background tab, where browsers slow ordinary timers down.

This does two things. A client that runs no script, which includes every
HTTP library that copies a browser's TLS handshake, never earns a cookie
and is caught by drops_session after the grace period. And a crawler that
does solve the puzzle must solve it again for every cookie jar, so a
crawler with a jar per address pays for every address it uses, while a
person pays once per day.

It is not a wall. A crawler written for this site can solve the puzzle
in native code in a few milliseconds. What it buys is that the crawler
must be written for this site, must run the puzzle for every identity it
wants, and can no longer hide its addresses from each other for free.

## No grace for the API

drops_session leaves every client its first few seconds, because a page
may call the API before the session script has finished. A crawler that
rotates addresses lives in those seconds: it uses each address briefly
and moves on, so with the grace period it still gets real data from
every new address.

A page can wait for its session instead. The script sets
window.tarpitSession to a promise that settles once the cookie is set,
the client already has one, or the attempt failed, so the first API call
can be made after it:

    await window.tarpitSession;

Once every page does that, the grace period is no longer needed on the
API, and a rule can match no_session: any request without a valid
session cookie, the first one included. deploy/policies/web-app-strict.json
is the web-app policy plus one rule that feeds fake data to API calls
without a session. In the simulator it took the rotating impersonator
from a quarter of its records being fake to all of them, and the botnet
from two thirds to all, while people, who wait for their session, were
untouched. CI runs the simulation on both policies.

Turn it on only after every page that calls the API waits for the
promise, and check it first with observe or monitor. A page that does
not wait would have its first calls answered with fake data.

### How the challenge works

The proxy answers three paths itself, under /.well-known/tarpit/, and
only for tenants whose policy turns proof of work on. For everyone else
those paths go to the upstream as usual.

- session.js is the script.
- challenge returns a challenge and its difficulty, or says the client
  already has a valid session.
- session takes the challenge and the answer as JSON, and sets the
  cookie when the answer holds.

A challenge is signed for one tenant and runs out after two minutes. The
proxy keeps no state for it until it is redeemed, and then records it in
Redis so that it can be used once, on any proxy. If Redis is down the
answer is accepted anyway, since locking people out is worse than a
challenge used twice.

### Choosing the difficulty

16 bits is a sensible start: unnoticeable for a person and cheap for
everyone, so the main effect is the first one, catching clients that run
no script. Raise it if the dashboard shows a crawl that solves
challenges, and watch the tarpit_session_challenges_total metric, which
counts challenges issued, solved, answered wrongly and replayed per
tenant. Many issued and few solved means clients that run no script.
The allowed range is 8 to 24 bits.

## Secrets

Cookies and challenges are signed with TARPIT_SESSION_SECRET, or with
the deception secret when it is not set. Giving sessions their own
secret means it can be rotated at any time. Set the old value as
TARPIT_SESSION_SECRET_PREVIOUS while rotating and existing cookies keep
working; operations.md has the steps.
