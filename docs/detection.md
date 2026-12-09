# Detection results

This page records how well the engine tells people from bots, measured
from the clients' side, and the two scoring flaws the measurement found.

## How it is measured

tarpit-sim mix plays seven kinds of client through the full stack at once.
Twenty people browse with pauses to read, follow links and send a
Referer, and open products the way shoppers do: a few best sellers
often, most items rarely, following a Zipf law. Each is on a real
browser profile: Chrome on Windows or macOS,
Firefox or Safari, with the headers and TLS fingerprint that browser
sends. Three declared scrapers crawl the catalog and say what they are
in their user agent. Three stealth crawlers crawl the same way with a
browser's user agent and a few copied headers. One botnet crawls from
two hundred addresses, sending only a few requests from each, the way a
residential proxy network rotates exits.

Three newer kinds copy what scraping looks like today. Two headless
browsers click through list pages and the products on them, in a random
order, with the list page as Referer; their user agent is patched, as a
stealth plugin does, but their client hints still name HeadlessChrome.
One impersonator copies Chrome exactly, handshake, client hints and
fetch metadata included, the way TLS impersonation libraries such as
curl_cffi do, and crawls in a random order from its own pool of two
hundred rotating addresses. Two AI agents fetch list pages, searches and
products for a language model, faster than a person reads, using Node's
built-in fetch with a browser user agent.

The simulator talks plain HTTP to the proxy, so it plays the TLS edge as
well: it passes each client's JA4 fingerprint in the X-JA4 header and
says the client used HTTPS, the way CloudFront or another edge would.

The proxy never tells a client what it decided, so the simulator measures
what a client can see: how often it was refused, how often an answer took
more than two seconds, and how much of the data it got back was fake.
Real data is read straight from the upstream before the run, so every
record can be checked. After the run it waits for the scorer's last round
and asks the control plane which addresses were rated 50 or more, so it
can also report what was spotted, not only what was served.

CI runs it for three minutes against the Docker stack on every push. It
fails if any person is refused, slowed or fed fake data, if more than one
person in twenty is flagged, if fewer than four in five botnet addresses
are flagged, or if declared scrapers, stealth crawlers, headless browsers
or AI agents get real data. Run it locally with make simulate.

## Latest results

From the three minute run in CI for commit ee35f5a, on the web-app
policy with session cookies and proof of work turned on, including the
first minute or two when the scorer has little history to go on:

    kind          requests   refused   slowed   fake records   flagged
    people           1,212        0%       0%             0%    1 of 20
    scrapers        10,960        0%       0%           100%     3 of 3
    stealth          2,256        0%       0%           100%     3 of 3
    botnet             157        0%       0%            66%   27 of 27
    headless           470        0%       0%           100%     2 of 2
    impersonator       193        0%       0%            24%   36 of 44
    agents             710        0%       0%           100%     2 of 2

People came through untouched: none was refused, slowed or fed a single
fake record. The scorer did rate one of the twenty as a likely bot at
some point in the run, which the CI check allows up to one in twenty,
but the rating never reached a rule that acts on it. Declared scrapers
were caught by rules on their first request and fed fake data throughout.
So was every bot that claims a browser it cannot back up: stealth
crawlers, headless browsers and AI agents. Nobody was refused, because
the policy prefers to waste a bot's time and poison its data rather than
tell it to switch addresses.

The botnet's addresses leave out Chrome's client hints, so each of its
requests is held for a second and a half, which slows its crawl to about
a third of its speed. Every address was spotted, and the dashboard grouped
the botnet into one linked crawl of 29 addresses.

The session check is what moved the two rotating crawlers. On the default
policy, without it, the botnet got fake data on 15% of its records and
the impersonator on 3%, because an address was usually rated only after
it had moved on. With it, any address that has been around for more than
three seconds without a session cookie is fed fake data, so the botnet's
share rose to 66% and the impersonator's to 24%. What they still get for
real is mostly each address's first few seconds, which the grace period
leaves alone so that a browser always has time to get its cookie.

The impersonator in the simulator keeps one cookie jar per address,
which is what a careful crawler would do once it noticed the cookie. With
cookies handed out freely, every one of its addresses then had a session
and looked like a quiet visitor again: it got fake data on 2.8% of its
records, in the CI run for commit 5cf806b. Requiring proof of work for
the cookie brought that back to 24%, because the impersonator copies a
browser's handshake but runs no script, so it never earns a cookie at
all. Simulated people solve the challenge once when the page loads, as
the session script does, and were not harmed in either run.

## Disguised browsers

Most scrapers that pretend to be a browser change the user agent and
little else. Real browsers are very consistent, so a request can be
checked against the browser it claims to be:

- Chrome and other Chromium browsers send client hints (Sec-CH-UA and
  friends) on every HTTPS request, and the version, platform and mobile
  flag in them match the user agent. Firefox and Safari send none.
- Every modern browser sends Sec-Fetch-Mode on HTTPS requests, and a real
  Accept-Language list, never a bare star.
- Every modern browser offers TLS 1.3 and lists h2 first in ALPN, so a
  JA4 fingerprint that starts with anything other than t13 and ends its
  first part in h2 cannot be one. Python's requests offers only
  http/1.1, for example.
- Headless Chrome names itself, if not in the user agent then in the
  client hints.
- Each browser engine sends the HTTP/2 pseudo-headers in its own fixed
  order: Chrome :method, :authority, :scheme, :path; Firefox :method,
  :path, :authority, :scheme; Safari :method and :scheme first. A client
  that copies Chrome's TLS handshake but sends another order is not
  Chrome. Go's HTTP server does not expose this, so it needs an edge
  that passes the client's HTTP/2 fingerprint on in Akamai's format;
  TARPIT_H2_HEADER names the header, believed only from trusted proxies.

The proxy runs these checks on every request in under half a
microsecond, and old
browser versions and anything that does not claim to be a browser are
left alone. So are a CORS preflight's headers: the browser sends that
OPTIONS request itself, with no Accept-Language and no client hints, so
only its user agent and handshake are checked. The result travels with the request event as client_flags, a
policy can match on it with contradictions, and the scorer uses the share
of a client's requests that were marked as its tenth feature. That
feature is measured against zero rather than against the crowd, since a
real browser never contradicts itself and a crowd of disguised bots must
not be able to make contradictions look normal. It also sets a floor
under the score that the trained model cannot lower, because the model
learns from bots the rules caught, and those mostly do not pretend to be
browsers at all.

The sample policy deceives clients whose client hints belong to
something else, or that are headless, since a real browser cannot do
either. A TLS handshake or HTTP/2 order that is not the claimed
browser's is deceived only when something else is wrong as well. A
company proxy or antivirus that inspects HTTPS makes its own handshake,
so a real person behind one has a wrong handshake and nothing else,
while a script posing as a browser nearly always gets a header wrong
too. A wrong handshake on its own is left to the scorer. Clients that
only leave out headers are slowed down instead, and keep getting real
data, in case a person's corporate proxy stripped them.

The TLS fingerprint is now the standard JA4 rather than a home grown
hash, so the values in the dashboard can be compared with what CDNs,
threat feeds and other tools record. Behind an edge that ends TLS,
TARPIT_JA4_HEADER names the header the edge passes it in, and the value
is only believed from trusted proxies.

Before these changes, measured with the same simulator against the
previous release:

    kind          requests   refused   slowed   fake records   flagged
    people           1,606        0%       0%             0%    0 of 20
    scrapers        14,502        0%       0%           100%     3 of 3
    stealth            492        0%       3%            60%     3 of 3
    botnet             303        0%       0%             9%   52 of 52
    headless           464        0%     3.9%            28%     2 of 2
    impersonator       234        0%       0%             6%   40 of 52
    agents             774      8.3%     5.6%             0%     2 of 2

The scorer did notice the headless browsers and the agents, but only
after a minute or two of history, and their scores rarely reached the
level where the sample policy deceives. The agents were only ever slowed
or refused by the search limit, and never fed fake data.

Adding the new kinds also turned up a bug in the simulator itself. Each
client's random stream was keyed by the length of its kind's name, so
scrapers and stealth crawlers, both seven letters, were given the same
addresses, and a stealth crawler counted as flagged whenever the scraper
on its address was. Each kind now gets its own block of addresses.

With web-app-strict.json, where pages wait for their session before the
first API call and the API needs one from the first request, the CI run
for commit ea4b771 gave:

    kind          requests   refused   slowed   fake records   flagged
    people           1,212        0%       0%             0%    0 of 20
    scrapers        10,970        0%       0%           100%     3 of 3
    stealth          2,256        0%       0%           100%     3 of 3
    botnet             283        0%       0%           100%   49 of 49
    headless           466        0%       0%           100%     2 of 2
    impersonator       193        0%       0%           100%   36 of 44
    agents             710        0%       0%           100%     2 of 2

The botnet and the impersonator, at 66% and 25% on web-app.json in the
same run, got nothing real at all: each new address meets the rule on
its first request instead of after three seconds. The botnet sent more
requests than on web-app.json because it was no longer held for client
hints it lacked; deceive answers at once, which also hides that it has
been caught.

## Sessions across addresses

A rotating crawler looks like a new client on every address, but a real
browser carries its cookies from one address to the next. When a policy
has a session block, the proxy gives each new client a session cookie,
signed per tenant, and from then on a valid cookie decides who the
client is, whatever address or user agent it arrives with. A person
whose phone moves from wifi to mobile data stays one client with one
history, and the cookie never reaches the upstream.

Crawlers built on HTTP libraries usually drop cookies, and a crawler that
rotates addresses throws them away on purpose, since a cookie that
follows it from address to address would undo the rotation. So a rule
can match drops_session: a client that has been around longer than the
grace period, three seconds by default, and still has not sent back the
cookie it was given. The first request of every new client is never
matched, so a browser always has its chance to return the cookie.

A crawler can keep one cookie jar per address instead, so that every
address keeps its cookie and no cookie links two of them. For that the
session block can require proof of work: the cookie is no longer handed
out on ordinary answers, and a browser earns it by running a small
script the proxy serves, which solves a hash puzzle in a fraction of a
second. A client that runs no script never earns one, and a crawler
that does must solve it again for every jar. sessions.md covers how it
works and how to turn it on.

The web-app policy in deploy/policies is the default policy plus a
session block with proof of work at 16 bits, and one rule that deceives
clients claiming to be a browser without a session. It is opt-in because
an API used by programs, rather than by browsers, has no reason to
expect cookies back. The simulator plays it: people run the script and
keep their cookies as browsers do, the impersonator keeps a jar per
address but runs no script, and the other bots drop cookies.

## What the simulator found

The first runs showed people being slowed on 18% of requests and fed fake
data on 7%. The cause was the botnet. Its two hundred addresses
outnumbered the twenty people ten to one, so they set the median for
every feature. Each address sends very few requests, so next to that
median, ordinary browsing looked many spreads too fast.

Two changes fixed it. Request rate is now compared on a log scale, where
being twice as fast counts the same at every speed, so a crowd of very
slow clients cannot make normal browsing look extreme. And only clients
seen at least ten times in the window help decide what normal looks like.
Every client is still scored, but a client seen three times has noisy
timing and ordering features and should not define normal for everyone
else.

The second change also improved detection. With the botnet setting the
baseline, stealth crawlers that share its habits looked ordinary and were
caught on 3% of their requests, and the botnet itself on none. Measured
against real people instead, stealth crawlers were fed fake data on 46% of
requests and the botnet on 11%, in the same three minutes.

Both cases are kept as unit tests in internal/scoring, so they cannot come
back unnoticed.

Later, people were changed to favour popular products instead of opening
every product equally often, which is closer to a real shop. That alone
got two of twenty people flagged, one at a score of 95, and both had one
thing in common: a less common browser. Header rarity was measured as one
minus the share of clients sending the same header set, so a browser one
person in fifty uses scored 0.98 and a one-off script 0.9999, almost the
same. It is now measured in powers of ten, as rate is on a log scale. In
the same run the highest person then scored 16, and every bot result
stayed as it was.

The same work tried one more signal: the share of a client's item
requests for items no other client opened, since a crawl spread over
many addresses leaves each one on items nobody else wants. With a
catalog of 20,000 products it flagged 45 of the impersonator's 56
addresses against 44 without it. The existing features already spot
those addresses; the gap is timing, covered below, so the signal was
left out.

## Catching the botnet itself

Each botnet address sends only a few requests, so on its own it looks
like a quiet visitor. What gives it away is how the addresses fit
together: one asks for a few ids in order and stops, and another carries
on from the very next id a moment later. Addresses come back for more
turns, so the scorer works with runs rather than whole sessions. A run is
three or more ids asked for one after another. Two clients of the same
tenant are linked when a run of one starts on the id right after a run of
the other ended, within thirty seconds, and each client is scored by the
length of the chain it belongs to.

People browsing at random almost never open three neighbouring ids in a
row, so a person cannot be pulled into a botnet's chain just by landing
on the next id at the wrong moment. A chance pair of crawlers counts for
very little, while a chain of ten addresses or more is as strong a signal
as any feature can give.

The simulator shaped this. The first version linked whole sessions, the
first id an address asked for to the last id of another. Measured end to
end it flagged 4 of 37 botnet addresses, because addresses come back for
several turns and their first and last ids rarely line up with anyone. It
also once joined a person to the chain who happened to open the next id
at the wrong moment, and that person was fed fake data. Linking runs of
three or more ids fixed both: 37 of 37 addresses flagged, and no person.

Each score is saved with the chain it belongs to, and the dashboard's
client page lists these linked crawls with their addresses, so an
operator sees one botnet rather than dozens of unrelated quiet visitors.

## Canaries as tripwires

Every fake list carries one extra record whose id exists nowhere in the
real data. A person never sees it, because people are never fed fake
data. A crawler that reads a list and then asks for each record on it, as
most do, sooner or later asks for that id. When it does, the proxy knows
for certain that this client is working through data it was deceived
with, whatever address or disguise it has moved on to.

The proxy picks the path segments and query values shaped like the ids
the deception engine makes, at most three a request, so /items/{id},
/item?id={id} and batches such as /items?ids={id},{id} are all caught,
and asks the state store whether any of them was handed out as a
canary. The question rides in the same Redis round trip as the rate
counters, so it adds no extra trip. A hit
sets the follows_canary flag on the request, which a rule can match, the
event records, and the scorer counts like any other giveaway. The client then
stays marked for an hour, so the same rules keep matching its ordinary
requests too, rather than waiting up to a minute for the scorer. The
mark sits next to the client's rate counters in Redis and is read by the
same script, so it costs nothing on requests that never trip it. Only
the request that asked for the canary carries the flag in its event, so
canary hits on the dashboard and in alerts stay exact; the proxies count
those later requests separately in tarpit_canary_marked_requests_total.
The sample policies deceive such clients, so they stay on fake data for
the whole hour. They first held them in a tarpit instead, and the
simulator showed why that was wrong: a tarpit only slows a real answer
down, so once every later request was held, headless crawlers went from
all fake data to two thirds real data. In the simulator, the
headless crawlers now click through the links on the pages they are
served, and CI checks that the proxies catch them asking for a canary.

## Known limits

A scraper that changes its user agent on every request is a new client to
the scorer each time. The proxy's per address limits, described in
security.md, are the answer to that, not the scorer.

A bot that copies a browser perfectly, as TLS impersonation libraries
now do, passes every consistency check. If it also crawls in a random
order from a large pool of addresses, with only a few requests from
each, it leaves too little behind on any one address while it is
there. The scorer does rate most of those addresses as bots, but usually
after they have moved on, so on the default policy the impersonator
still gets real data almost all of the time. The session check with
proof of work catches it a few seconds into each address, and on a site
whose pages wait for their session before calling the API, the
no_session rule in web-app-strict.json catches it from its first
request on each address. CI runs the simulation on both policies. A crawler
that runs a JavaScript engine, or solves the puzzle in its own code,
and keeps a jar per address, still passes, paying a few milliseconds of
work per address. Catching that one needs looking across addresses at
once: many addresses with one exact fingerprint that together cover far
more of the catalog than people do. The HTTP/2 order check helps against
libraries that copy the handshake but not the HTTP/2 layer, but only
behind an edge that passes the fingerprint on, and the better
impersonation libraries copy that layer too.

A botnet that sends a single request from each address leaves too little
per address for any per-client feature, including chains, since clients
with fewer than three requests are not scored. Crawling ids in a shuffled
order would also hide the chain. Both cost the attacker a great deal more
addresses or bookkeeping, which is the point, but they are gaps.

A botnet that sends ten or more requests from each of many addresses, and
outnumbers real users, would set the baseline again. Its chains would
still stand out, since people do not form them, and the learned model and
plain rules still apply.

The simulator's people are simple. Real users vary far more, which makes
the baseline wider and bots relatively easier to spot, but also means
false positive rates should be watched in production with the dashboard's
client view, which shows every score with its reasons.
