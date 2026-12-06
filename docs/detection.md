# Detection results

This page records how well the engine tells people from bots, measured
from the clients' side, and the two scoring flaws the measurement found.

## How it is measured

tarpit-sim mix plays four kinds of client through the full stack at once.
Twenty people browse with pauses to read, follow links and send a
Referer. Three declared scrapers crawl the catalog and say what they are
in their user agent. Three stealth crawlers crawl the same way but send a
browser's headers, so no plain rule can catch them. One botnet crawls from
two hundred addresses, sending only a few requests from each, the way a
residential proxy network rotates exits.

The proxy never tells a client what it decided, so the simulator measures
what a client can see: how often it was refused, how often an answer took
more than two seconds, and how much of the data it got back was fake.
Real data is read straight from the upstream before the run, so every
record can be checked.

CI runs it for three minutes against the Docker stack on every push, and
fails if any person is refused, slowed or fed fake data, or if a declared
scraper gets real data. Run it locally with make simulate.

## Latest results

From a three minute run in CI, including the first minute or two when the
scorer has little history to go on:

    kind      requests   refused   slowed   fake records
    people       1,211        0%       0%             0%
    scrapers    10,935        0%       0%           100%
    stealth        438        0%     2.1%            46%
    botnet         208        0%       0%            11%

People came through untouched. Declared scrapers were caught by rules on
their first request and fed fake data throughout. Stealth crawlers and the
botnet can only be caught by the scorer, which needs a few rounds of
history before it can judge them, so a short run understates how much of
their traffic is caught once the scorer has settled. Nobody was refused,
because the default policy prefers to waste a bot's time and poison its
data rather than tell it to switch addresses.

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

## Known limits

A botnet that sends ten or more requests from each of many addresses, and
outnumbers real users, would again set the baseline. The learned model and
the plain rules still apply in that case, but the unusualness score would
not help. Comparing groups of clients that share a fingerprint, rather
than single clients, is the natural next step.

The simulator's people are simple. Real users vary far more, which makes
the baseline wider and bots relatively easier to spot, but also means
false positive rates should be watched in production with the dashboard's
client view, which shows every score with its reasons.
