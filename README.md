# Adaptive API Tarpit

A reverse proxy that sits in front of an API and tries to tell people from scrapers. People go straight through. Scrapers get slowed down, or worse, they get quietly handed fake data that looks real. The idea is that a scraper you block just switches IP, but a scraper you feed bad prices has no idea anything is wrong.

I built it because plain rate limiting doesn't do much anymore. Anyone scraping seriously rotates through residential proxies, copies a browser's user agent and keeps each address under the limit. So this looks at a lot of weaker signals together and keeps learning from the traffic.

## How it works

There are three Go services. The proxy handles every request, keeps no state of its own, and reads rates and scores from Redis, so you can run as many as you like. The control plane stores policies in Postgres and pushes them to every proxy as one versioned bundle, and it also serves the dashboard. The scorer reads request events out of ClickHouse (the proxy ships them through Kafka in the background), works out a risk score from 0 to 100 for every active client every few seconds, and writes it back to Redis. The proxy picks up the score in the same Redis call it already makes to count the request, so scoring costs nothing on the request path.

For each client the scorer looks at ten things, like how fast it is, whether it walks ids in order, how regular its timing is, how rare its headers are, and whether its TLS handshake fits the browser it says it is. Every score is saved with plain reasons such as "walks through ids in order", because a score you can't explain is a score you can't trust.

The proxy can allow, throttle, block, tarpit or deceive. Tarpit sends the real answer back a few bytes at a time, so to the scraper it just looks like a slow server. Deceive keeps the JSON exactly the same shape but nudges prices and counts, seeded by the client, so the same scraper always sees the same fake numbers. It also slips one made up record with a canary id into each list. If that id ever shows up somewhere else, the control plane can say which client took it, from where, and when. If a crawler later asks for that record by id, it has outed itself from whatever address it moved to.

## Things that went wrong

Most of what makes the detection decent came from a simulator that plays people and different kinds of bots against the whole stack at once and checks every record they got back against the real data. It found more bugs in my thinking than the unit tests did.

The first runs slowed down 18% of people's requests and fed them fake data 7% of the time. The cause was the botnet. Two hundred botnet addresses outnumbered twenty people ten to one, so they became the median the scorer compared everyone to, and next to them a normal person looked wildly fast. Rate is now compared on a log scale, and only clients seen at least ten times get a say in what normal looks like.

The simulator also had a bug of its own. Each simulated client was seeded by the length of its kind's name, and "scraper" and "stealth" are both seven letters, so they ended up on the same addresses. For a while the stealth crawler looked well caught, partly because it was borrowing the scraper's score.

The botnet looked almost invisible at first: 7 of 44 addresses flagged. It turned out the scorer was flagging them, just after each address had already moved on, and I was only counting the score the proxy used on a live request. Counting what the scorer actually said took it to 37 of 37. That gap is still real though, since a score that arrives after the address is gone doesn't poison anything.

Adding a column to the events table broke ingestion on upgraded installs. ClickHouse reads Kafka through a special table that cannot be altered and that refuses columns with a default value, so recreating it failed and events quietly stopped arriving. The queue table now lists its own columns and ignores fields it doesn't know.

Session cookies were encoded as base64 without padding, which leaves a few spare bits in the last character. The decoder ignored them, so every cookie had 16 valid spellings, each one a separate session with its own rate budget. With proof of work turned on, that made one solved puzzle worth 16 identities. Cookies are now decoded strictly.

Two pieces of work landed separately and collided. A faster hand written event encoder from the performance pass didn't know about the browser contradiction field from the detection work, so that field was silently dropped until the two were joined up.

And a small one: curl sends "Accept: */*" unless you tell it not to, so my first check of the "no Accept header" rule wasn't testing what I thought it was.

## What it catches, and what it doesn't

In the latest simulation no person was refused, slowed or given fake data. Declared scrapers, stealth crawlers that copy a browser's user agent, headless Chrome and AI agents using Node's fetch all got fake data on every record. Most of that comes from checking each request against the browser it claims to be. Real Chrome sends client hints that match its user agent, Firefox and Safari never send them, and every modern browser offers TLS 1.3 and HTTP/2 first. Scripts that only change the user agent get that wrong almost every time, and the proxy can see it on the first request.

Rotating botnets are the hard case. For sites used from a browser, the proxy can hand every client a signed cookie, and a crawler that drops it when it switches address gets fake data after a three second grace period. That took a rotating botnet from 15% to 66% fake records. A careful crawler keeps one cookie jar per address instead, which dropped a perfect Chrome impersonator back to under 3%. Making the browser earn its cookie by solving a small hash puzzle (about 70 milliseconds) brought that back to 24%. That's still the weakest spot, and docs/detection.md is honest about it.

On a two core slice of a small cloud VM the proxy adds about a quarter of a millisecond per request and handles about 22,000 allowed requests a second. If Redis freezes, it keeps answering within a few milliseconds instead of hanging. The profiling notes are in docs/performance.md. The biggest single win was replacing json.Marshal for events, which was about 85% of the cost of recording a request.

## Running it

You need Docker and Go. Run make up to start everything locally, then make seed to create a demo tenant with the default policy. The proxies are on ports 8080 and 8082, and the dashboard is on 8081 (sign in as admin@example.com with the password change-me-local-password). The fun test is sending the same request once as a browser and once with a python-requests user agent, then comparing the prices.

make test, make e2e, make simulate, make chaos and make loadtest run the same checks CI runs. The chaos test freezes or kills each dependency in turn while traffic flows and checks that people still get fast, correct answers.

For a real deployment there's a Helm chart in deploy/helm/tarpit and an AWS Terraform setup in deploy/terraform/aws. If you already run Envoy, nginx or Traefik, the proxy can answer their external auth calls instead of sitting in the path, though then it can only allow, slow or refuse, not fake the data. docs/gateways.md has the configs.

## More detail

docs/architecture.md covers how the pieces fit and fail, docs/policy.md how to write rules, docs/detection.md the simulator results, docs/sessions.md the cookies and puzzles, docs/security.md the threat model, and docs/operations.md the runbook. Settings are environment variables, listed at the top of each service's main.go.
