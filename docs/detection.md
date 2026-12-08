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
record can be checked. After the run it waits for the scorer's last round
and asks the control plane which addresses were rated as bots, so it can
also report what was spotted, not only what was served.

CI runs it for three minutes against the Docker stack on every push. It
fails if any person is refused, slowed or fed fake data, if more than one
person in twenty is flagged, if a declared scraper gets real data, or if
fewer than four in five botnet addresses are flagged. Run it locally with
make simulate.

## Latest results

From a three minute run in CI, including the first minute or two when the
scorer has little history to go on:

    kind      requests   refused   slowed   fake records   flagged
    people       1,211        0%       0%             0%   0 of 20
    scrapers    10,920        0%       0%           100%    3 of 3
    stealth        441        0%     2.0%            46%    3 of 3
    botnet         208        0%       0%            11%  37 of 37

People came through untouched and none was flagged. Declared scrapers
were caught by rules on their first request and fed fake data throughout.
Stealth crawlers and the botnet can only be caught by the scorer, which
needs a few rounds of history before it can judge them, so a short run
understates how much of their traffic is caught once the scorer has
settled. Nobody was refused, because the default policy prefers to waste a
bot's time and poison its data rather than tell it to switch addresses.

Every botnet address was spotted, but only 11% of the botnet's records
were fake. That gap is the nature of a rotating botnet: an address is
usually rated after it has moved on, and the rating only bites when it
comes back. Scores last for fifteen minutes, so in a longer crawl the share
of poisoned data rises as addresses return.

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

## Known limits

A scraper that changes its user agent on every request is a new client to
the scorer each time. The proxy's per address limits, described in
security.md, are the answer to that, not the scorer.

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
