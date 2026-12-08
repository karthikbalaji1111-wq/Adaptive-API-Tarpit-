# Alert webhooks

The dashboard shows what the tarpit found, but someone has to be looking
at it. Webhooks bring the news to wherever a team already works: a chat
channel, an incident tool, or a script that adds addresses to a
firewall.

## What gets sent

Each tenant can have up to ten webhooks. Each one picks the events it
wants, all three by default, and, for flagged clients, the risk score
that counts as flagged.

client.flagged is sent when a client's latest score reaches the
webhook's threshold, 80 by default. The data is the same summary the
clients page shows: the client id, its last address and user agent, how
many requests it sent and what the proxy did with them, its score and
the reasons behind it.

chain.detected is sent when the scorer links clients on different
addresses into one crawl that hands its work along, the way a rotating
botnet does. The data lists the chain's size, its riskiest members and
the address each was last seen on.

canary.followed is sent when a client asks for a record that exists only
in fake data, by the canary id slipped into a fake list. The data names
the client, its address and the path it asked for, and, when the canary
registry knows it, the canary itself and the client, address and time
it was first served to. That is often a different address, so this alert
ties a crawler's later visits back to the one that took the data.

The same bot, chain or canary follower is reported to a webhook at most
once every six hours, so a crawl that runs all day raises one alert, not one a minute.
TARPIT_ALERTS_COOLDOWN changes the quiet period.

A webhook can also ask for a Slack message instead of the full JSON. The
body is then one line of text in the shape Slack incoming webhooks
expect, which Mattermost and Rocket.Chat accept too, such as "Tarpit
[shop]: linked crawl 3f9a across 37 addresses, peak risk 98." Point the
webhook at the chat tool's incoming webhook URL and pick Slack message
on the alerts page, or send format slack through the API. Paths and ids
in the text come from the bots, so the characters Slack treats as markup
are escaped, and a crafted path cannot mention a channel or add a link.

## How it works

One control plane replica at a time looks for news, every 30 seconds by
default. The replicas agree on which one through a Postgres advisory
lock, which Postgres frees on its own if that replica dies, so another
takes over within a round. It reads the last fifteen minutes of scores
and chains from ClickHouse, so alerts follow the scorer by well under a
minute. Without ClickHouse there is nothing to read, and only test
deliveries work.

A delivery that fails is tried three times, a second apart and then two,
when the answer is a network error, 429 or a 5xx. It then goes back in
the queue for the next round. Once one delivery to a webhook has failed,
the rest wait for the next round too, so a receiver that is down gets one
try per round rather than a flood when it comes back. A 4xx answer other
than 429 is not retried, because sending the same thing again will not
change it. Every delivery is recorded for a week, with the answer, the
number of tries and the time taken, and the alerts page shows the latest
for each webhook.

## Checking a delivery

Every delivery is a JSON POST like this one.

    POST /tarpit HTTP/1.1
    Content-Type: application/json
    Tarpit-Event: client.flagged
    Tarpit-Delivery: 5f0c3e9a1b7d2c4e8a6f0b13
    Tarpit-Signature: t=1797000000,v1=3b8f...

    {"id":"5f0c3e9a1b7d2c4e8a6f0b13","type":"client.flagged","tenant":"shop",
     "at":"2026-12-08T09:00:00Z","data":{"client_id":"...","risk_score":94.2,...},
     "url":"https://tarpit.example.com/t/shop/clients/..."}

The signature is an HMAC-SHA256, keyed with the webhook's secret, of the
t value, a full stop and the raw body, written in hex. A receiver should
compute the same value from the body exactly as it arrived, compare the
two in constant time, and refuse a t more than five minutes from its own
clock, so a captured delivery cannot be replayed later. The Go package
internal/alerts has a Verify function that does all of this.

The same check in Python, given the raw body as bytes:

    import hashlib, hmac, time

    def verify(secret: bytes, header: str, body: bytes, tolerance=300) -> bool:
        pairs = [p.strip().split("=", 1) for p in header.split(",") if "=" in p]
        ts = next((v for k, v in pairs if k == "t"), "")
        if not ts.isdigit() or abs(time.time() - int(ts)) > tolerance:
            return False
        want = hmac.new(secret, ts.encode() + b"." + body, hashlib.sha256).hexdigest()
        return any(hmac.compare_digest(want, v) for k, v in pairs if k == "v1")

And in Node, given the raw body as a Buffer. Read it before any JSON
parsing, because parsing and printing it again changes the bytes:

    const crypto = require("node:crypto");

    function verify(secret, header, body, toleranceSeconds = 300) {
      const pairs = header.split(",").map((p) => p.trim().split("=", 2));
      const ts = (pairs.find(([k]) => k === "t") || [])[1] || "";
      if (!/^\d+$/.test(ts) || Math.abs(Date.now() / 1000 - Number(ts)) > toleranceSeconds) return false;
      const want = crypto.createHmac("sha256", secret).update(ts + ".").update(body).digest();
      return pairs.some(([k, v]) => {
        if (k !== "v1" || !/^[0-9a-f]{64}$/.test(v)) return false;
        return crypto.timingSafeEqual(want, Buffer.from(v, "hex"));
      });
    }

Both accept any of the v1 values, which matters while a secret is being
replaced, as described below. They were checked against headers made by
the Go sender, including one carrying two signatures.

The secret is shown once, when the webhook is created. Making a new one
from the alerts page or the API does not break the receiver: for a day
after, each delivery carries two v1 values, one from each secret, so a
receiver checking against either still accepts it. Update the receiver
within that day. Through the API, keep_old_secret_seconds sets the
overlap, up to seven days, and zero ends the old secret at once, which
is the right call when it may have leaked. The delivery id stays the same across the tries
within one round, so a receiver can drop a repeat when its earlier answer
was lost. An alert sent again in a later round gets a new id.

## Safety

Webhooks are set by tenant admins, so the sender treats every URL as
untrusted. URLs must use HTTPS and carry no user name or password. The
sender refuses to connect to loopback, private, link-local and shared
addresses, and it checks the address it actually dials, after DNS, so a
name that points inside the network is caught too. It does not follow
redirects, and it goes direct rather than through a proxy, which would
hide the real target from that check. For trying alerts on a laptop,
TARPIT_ALERTS_ALLOW_PRIVATE and TARPIT_ALERTS_ALLOW_HTTP lift these
limits; the local stack sets both. Never set them in production.

Secrets are kept as they are in Postgres, because they are needed to
sign. Anyone who can read that database can read them, the same as the
other secrets kept there.

## Settings

TARPIT_ALERTS turns the feature off when set to false. The Helm chart
sets it from control.alerts.enabled, along with control.alerts.interval
and control.alerts.cooldown.

TARPIT_DASHBOARD_URL is where people open the dashboard, such as
https://tarpit.example.com. When it is set, every message carries a url
field that opens the page about what it reports: the client, the list
of linked crawls, or the canary lookup with the id filled in. Slack
messages end with a clickable link instead. The chart takes it from
control.alerts.dashboardURL, or from the ingress host when that is empty
and the ingress is on. The tarpit_alerts_sent_total metric counts
deliveries by event type and outcome; a rising failed count means a
receiver needs attention.
