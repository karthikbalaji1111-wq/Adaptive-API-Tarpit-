# Operations

This is the runbook: how to deploy the tarpit, what to watch, what each
alert means and what to do about it, and how to handle the routine jobs.

## Deploying

On AWS, deploy/terraform/aws builds everything: a VPC across three zones,
an EKS Auto Mode cluster, Valkey on ElastiCache, MSK, Postgres on RDS, one
ClickHouse server in the cluster unless you give it a ClickHouse Cloud
DSN, and the Helm release itself. Copy terraform.tfvars.example to
terraform.tfvars, fill it in, then:

    terraform init
    terraform apply
    terraform output -raw admin_token

Point your API's DNS at the proxy_hostname output, and create a tenant for
it as described in the chart's notes. Without more settings the public
load balancer serves plain HTTP on port 80. For HTTPS on port 443, set
proxy_certificate_arn to an ACM certificate, and the load balancer ends
TLS, or set proxy_tls_secret to a TLS Secret that cert-manager keeps
renewed, and the proxy ends it. Only the second lets the proxy take
each client's JA4 fingerprint, one of its strongest signals.

Anywhere else, install the published chart and give it Redis, Kafka,
ClickHouse and Postgres of your own:

    helm install tarpit oci://ghcr.io/karthikbalaji1111-wq/charts/tarpit \
      --version 0.4.0 -n tarpit --create-namespace -f my-values.yaml

The values file in deploy/helm/tarpit explains every setting. Create the
Secret yourself in production rather than passing credentials as values,
and name it in secrets.existingSecret.

Where TLS ends decides what the proxy can see. Behind a load balancer or
CDN that ends TLS, the proxy only gets a client's JA4 fingerprint if
the edge passes it on in a header (proxy.ja4Header). The alternative is
to let the proxy end TLS itself: put a network load balancer in front
that passes TCP through, set proxy.tls.secretName to a kubernetes.io/tls
Secret, such as one cert-manager issues, and set proxy.service.port to
443. Renewed certificates are loaded within a minute without a restart,
and tarpit_tls_cert_expiry_timestamp_seconds says when the one being
served runs out.

The in-cluster ClickHouse that Terraform runs without clickhouse_dsn is
one server. Losing it loses nothing on the request path: the proxies
keep deciding, the control plane keeps serving policies, and only the
traffic views and scoring pause until it is back. For analytics that
survive a server too, there are two ways. ClickHouse Cloud replicates
on its own; give its DSN and nothing else. A self-managed cluster, such
as one run by the Altinity operator, needs the cluster's name in
scorer.clickhouseCluster (clickhouse_cluster in Terraform) and every
replica listed in the DSN, separated by commas. The scorer then creates
each table on every replica with ReplicatedMergeTree, and the services
move to the next replica in the list when one stops answering. Each
server needs ClickHouse Keeper and the shard and replica macros.
scripts/clickhouse-cluster.sh starts a two replica cluster on one
machine, which CI uses to test this.

Upstreams on HTTPS are checked against the system roots. For one signed
by a private CA, set TARPIT_UPSTREAM_CA_FILE, or proxy.upstreamTLS in
the chart, to a PEM file holding that CA; public upstreams still verify
as before. If the upstream requires mutual TLS, TARPIT_UPSTREAM_CERT_FILE
and TARPIT_UPSTREAM_KEY_FILE give the certificate the proxy presents,
which is reloaded within a minute of being renewed.

Every service answers /healthz while its process works and /readyz once
it can serve, on its admin port. Kubernetes probes those directly. The
images have no shell or curl, so on Docker, ECS or anything else that
checks health by running a command, run the service itself:
"/app healthcheck" checks that it is alive and "/app healthcheck ready"
that it is ready. The compose file uses the second.

## Releases

Pushing a tag such as v0.1.0 runs the release workflow. It refuses a tag
that does not match the chart's version and appVersion, then builds each
service for amd64 and arm64, attaches an SBOM and build provenance, signs
every image by digest with cosign keyless signing, pushes the chart to
GHCR as an OCI artifact and creates a GitHub release with the chart
attached. The chart runs the images of its own appVersion, so installing
a chart version always gets the matching code. Check a signature before
you trust an image:

    cosign verify ghcr.io/karthikbalaji1111-wq/tarpit-proxy:0.4.0 \
      --certificate-identity-regexp 'https://github.com/karthikbalaji1111-wq/Adaptive-API-Tarpit-/' \
      --certificate-oidc-issuer https://token.actions.githubusercontent.com

Each service also reports its release in the tarpit_build_info metric, so
a half finished rollout shows up as two versions side by side.

Once everything is published, the release workflow proves it the way a
user would meet it. It checks that every image carries a signature from
the release workflow, installs the chart from GHCR into a fresh kind
cluster with the published images, and sends traffic through it. The
same check can be run for any version from the verify-release workflow,
or locally with RELEASE=0.4.0 make kind-e2e.

To cut a release, bump version and appVersion in Chart.yaml together,
merge that, then tag the commit.

## Sizing

One proxy core handles roughly 11,000 allowed requests a second, and more
for blocked ones; see performance.md. The chart's autoscaler targets 65%
CPU, which leaves room for a sudden attack while new pods start. Give each
proxy memory for its tarpit pool: about 50 KiB per held connection, so the
default cap of 10,000 needs about 500 MiB above normal use.

Redis load grows with requests, not clients: one small Lua call per
request. A single shard of a modern instance handles well over 100,000
calls a second, and Redis Cluster spreads clients across more shards.

ClickHouse load grows with stored events and with the scorer's window.
The in-cluster single server is fine for a few thousand requests a second.
Beyond that, use ClickHouse Cloud or a replicated cluster.

Postgres load is small: configuration, accounts, audit entries and
failed sign ins. Each control plane replica opens up to 20 connections,
so three replicas need 60 plus headroom; set pool_max_conns in
TARPIT_DATABASE_URL to change it. Sessions show up in pg_stat_activity
as tarpit-control, and one left idle inside a transaction for a minute
is ended so it cannot hold locks. Both can be changed in the URL too.

## What to watch

Every service serves Prometheus metrics on its admin port, and the chart
can create a ServiceMonitor and the alert rules for the Prometheus
Operator. deploy/grafana has a dashboard with one row per concern and a
tenant selector, and with monitoring.grafanaDashboard.enabled the chart
ships it as a ConfigMap that Grafana's sidecar picks up. The numbers that matter most are the decision latency
histogram, requests by action and rule, upstream errors, tarpit pool use,
dropped events, the configuration version on each proxy, and scorer
rounds. The control plane reports its own API requests by route and
status in tarpit_control_requests_total, with answer times beside them.

## Alerts and what to do

TarpitStateStoreErrors means proxies cannot reach Redis. Requests are
still served, but rate limits and risk scores are not applied, so the API
is less protected until it is fixed. Check Redis health and failovers
first, then the network path and security groups from the nodes. The
tarpit_state_store_skipped gauge shows which proxies have set Redis aside;
they go back to it on their own once a probe succeeds.

TarpitUpstreamErrors means more than 5% of forwarded requests fail. This
is almost always the protected API itself, not the tarpit. Compare with
the API's own error rate. If only the proxy sees errors, check
TARPIT_UPSTREAM_TIMEOUT and the network path to the upstream.

TarpitPoolNearlyFull means the tarpit is holding nearly as many
connections as it may. New tarpit decisions are answered with 429 while it
is full, which is safe but less effective. A sustained attack is the usual
cause. Scale the proxies out, or raise proxy.maxTarpitted together with the
memory limit.

TarpitEventsDropped means proxies cannot send events as fast as they make
them, usually because Kafka is unavailable or slow. Requests are not
affected, but the scorer sees less traffic and scores go stale. Check
broker health and disk.

TarpitProxiesOnDifferentConfig means proxies disagree on the bundle
version for longer than a rollout should take. Look for proxies that
cannot reach the control plane, or a control plane replica that cannot
reach Postgres. A proxy keeps its last bundle while it is cut off, so
this is a consistency problem, not an outage.

TarpitConfigRejected means a proxy received a bundle it could not use
and kept its last one. It fires even when every proxy refuses alike,
which the alert above cannot see. Almost always a policy uses a field
that older proxies do not know: upgrade them, or take the field back
out. The proxy logs say what was wrong.

TarpitScorerStalled means no scoring round has finished for ten minutes.
Scores expire after fifteen minutes by default, after which risk rules stop
matching. Check the scorer's logs, then ClickHouse. If every replica
reports standby, a stale leader lock may be the cause; it expires on its
own within three intervals. A round gives up after two intervals, so a
log full of "context deadline exceeded" means the feature query is too
slow for the interval: ClickHouse is overloaded, or the window holds
more traffic than it can read in time. Lengthen TARPIT_SCORE_INTERVAL
or shorten TARPIT_SCORE_WINDOW until rounds finish, then scale
ClickHouse.

TarpitSlowDecisions means the 99th percentile decision time is over 10 ms.
The usual cause is a slow Redis. Check Redis latency and CPU, and whether
one shard is much busier than the others.

TarpitAlertDeliveriesFailing means more than half of webhook deliveries
have failed for half an hour. Bots are still caught, but the people who
should hear about them are not. The alerts page in the dashboard shows
each webhook's recent answers; a 4xx usually means the receiver changed
or no longer accepts the signature, and connection errors mean it is
down or unreachable from the cluster. Alerts that failed are sent again
once the receiver answers.

TarpitAlertsStalled means no control plane replica has finished a check
for new bots in ten minutes, so webhooks hear nothing at all, not even
failures. tarpit_alert_rounds_total splits rounds into ok, failed and
standby. Failed rounds point at ClickHouse or Postgres, and the logs
name which. If every replica reports standby, none holds the sending
lock: check for a stuck Postgres session holding advisory lock 7242003.
The control plane asks Postgres to probe its connections for liveness
after 30 seconds idle, so a lock held by a replica whose node died is
normally freed within a minute. The lock lives on one connection, so
connect the control plane to Postgres directly or through a pooler in
session mode; a transaction mode pooler such as PgBouncer's default can
hand the lock to the wrong client.

TarpitControlPlaneErrors means more than 5% of control plane API requests
have answered with a 5xx for ten minutes. Proxies keep serving with
their last configuration, so traffic is not affected, but people cannot
use the dashboard or change policies. tarpit_control_requests_total
breaks requests down by route: errors only on analytics routes point at
ClickHouse, errors everywhere at Postgres or the control plane itself.

TarpitTLSCertExpiring means a proxy that serves HTTPS itself has a
certificate with less than two weeks left. Issuers such as cert-manager
renew a month ahead, so a renewal has failed. Proxies load a renewed
certificate within a minute of the files changing, and keep serving the
old one if the new files do not load, so check the issuer's status and
the Secret named by proxy.tls.secretName.

TarpitDependencyDown means a control plane or scorer replica has not
reached one of its dependencies for five minutes; the dependency label
names it. The control plane stays up without ClickHouse or Redis, so
this is the alert that says its traffic views or canary lookups are
off. For the scorer, ClickHouse or Redis being down also stops scoring,
which TarpitScorerStalled reports too. Check the dependency itself
first, then the network policy and security groups between them.

## Routine jobs

Upgrading is a rolling update. Proxies never drop below their full count
during a rollout, stop taking new requests a few seconds before they shut
down, and give requests in flight up to 25 seconds to finish. Database
migrations run when the control plane and scorer start. Postgres
migrations take an advisory lock and ClickHouse ones only create what is
missing, so several replicas starting together is safe. Keep at most one version of
difference between replicas during a rollout.

Upgrade the proxies before the control plane when a release adds a
policy field, and publish policies that use it only once every proxy
runs the new version. A proxy that receives a field it does not know
refuses that bundle and keeps serving its last good one, so traffic is
never affected, but it takes no policy changes until it is upgraded.
TarpitConfigRejected fires while that lasts, on proxies from 0.4.0 on;
older ones log "received bundle is invalid". The changelog lists such
fields under Upgrading.

Rotating the read token: add the new value to the Secret's read-token key
and restart the control plane and then the proxies. Proxies that still
hold the old token keep their last bundle until they restart, so traffic
is never affected.

Rotating the admin token works the same way, restarting only the control
plane. Anything that used the old token must be updated.

Rotating the deception secret changes every fake number and makes canaries
planted before the change impossible to trace. Do it only when the secret
has leaked, and keep a record of when it happened.

Session cookies are signed with TARPIT_SESSION_SECRET, or with the
deception secret when it is not set. To rotate it without sending every
browser back to the start, move the current value to
TARPIT_SESSION_SECRET_PREVIOUS and set a new one. New cookies are signed
with the new secret, and cookies and challenges signed with the old one
stay valid. Remove the previous secret once the cookie lifetime, 24
hours by default, has passed. Rotating without it also works: browsers
simply earn a new cookie and start a fresh history.

Backups: RDS keeps 14 days of automated backups and snapshots on delete.
After restoring Postgres, the proxies may run a later configuration
version than the restored database holds. The first proxy to ask raises
the database's version past its own, the control plane logs that it did,
and every proxy then takes the restored configuration within seconds.
ClickHouse holds traffic, which is useful but can be lost; back it up if
you rely on it for investigations. It keeps raw traffic for
TARPIT_RETENTION_DAYS, scorer.retentionDays in the chart, 30 by default.
The scorer applies a changed value when it starts, and ClickHouse then
rewrites the stored data once in the background to match. Redis holds short lived counters and
scores, which rebuild on their own, but also the canary records, kept
for 180 days, which are what a canary lookup reads. Losing them means a
leaked canary can no longer be traced, so keep Redis snapshots: the
Terraform setup keeps seven days of daily ones, set by
redis_snapshot_days.

Webhook secrets can be rotated from the alerts page at any time. The old
secret keeps signing beside the new one for a day, so receivers can be
updated without missing an alert. If a secret has leaked, rotate it
through the API with keep_old_secret_seconds set to zero instead.

The audit log is kept forever by default. To keep it to a fixed window,
set TARPIT_AUDIT_RETENTION_DAYS, or control.auditRetentionDays in the
chart, to 7 or more. The control plane then deletes older entries once
an hour, a few thousand rows at a time so the table is never locked for
long. If your auditors need more than that window, archive the log
first through the export endpoint described in docs/api.md, which
returns it as JSON Lines.
Expired dashboard sessions and week old webhook deliveries are cleared
on the same hourly pass whatever the setting.

## Local tools

make up and make seed start the full stack in Docker. make simulate plays
people and bots through it and prints how each was treated. make loadtest
measures the proxy on this machine. make chaos breaks each dependency in
turn while traffic flows. make observe adds Prometheus, Grafana and Jaeger.
