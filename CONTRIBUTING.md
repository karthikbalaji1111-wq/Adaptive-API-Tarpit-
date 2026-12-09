# Contributing

Thanks for wanting to help. This file covers how to build the project,
how to test a change, and what a change needs before it is merged.

## Building

You need Go 1.26 or newer, Node 26 for the dashboard, and Docker for the
full local stack. make build builds the three services into bin. make
dashboard builds the React dashboard into web/dist, where the control
plane embeds it; without it the control plane serves a short notice in
place of the dashboard.

make up starts the whole stack in Docker: the proxy, control plane,
scorer, Redis, Redpanda, ClickHouse, Postgres and a demo API behind the
proxy. make seed creates a demo tenant. The dashboard is then on
localhost port 8081, and you sign in as admin@example.com with the
password in deploy/docker-compose.yml.

## Testing

make test runs the Go unit tests with the race detector. Tests that need
Postgres or ClickHouse skip themselves unless TARPIT_TEST_POSTGRES_DSN
or TARPIT_TEST_CLICKHOUSE_DSN point at a server they may create
databases on; each test gets a database of its own.
TARPIT_TEST_REDIS_CLUSTER, a comma separated list of node addresses,
runs the state store tests against a real Redis Cluster as well.
scripts/clickhouse-cluster.sh starts a two replica ClickHouse cluster;
with TARPIT_TEST_CLICKHOUSE_CLUSTER set to tarpit and
TARPIT_TEST_CLICKHOUSE_REPLICAS to 127.0.0.1:9501,127.0.0.1:9502 the
replicated schema is tested on it. make test-all runs
with Postgres. In web, npm test runs the dashboard tests and npm run
typecheck the type checker.

make lint runs golangci-lint with the settings in .golangci.yml. make
fuzz runs every fuzz test for 30 seconds each.

For a change to detection, run make simulate as well. It starts the
stack, sends a mix of people, scrapers and disguised bots through the
proxy, and fails if people are slowed or refused, if bots get real
data, or if the botnet goes unseen. Paste its summary table in the pull
request, since it is the number that shows whether detection got better.

make chaos freezes and stops each dependency while traffic flows, and
make kind-e2e installs the Helm chart on a local kind cluster. CI runs
all of these on every push.

## Changes

Keep each commit to one change, with a message that says what it does
in plain words. Add a line to the Unreleased section of CHANGELOG.md for
anything an operator would notice.

A new control plane route needs an entry in
internal/controlplane/openapi.yaml; a test fails until it has one. A
new setting needs a line in the Helm chart's values.yaml, its schema in
values.schema.json, and a mention in the docs that cover it. A change to
the Prometheus rules goes into both copies, the one in deploy and the
one the chart ships; CI checks they match. The Grafana dashboard is
generated: change deploy/grafana/build_dashboard.py, run it, and copy
the result to deploy/helm/tarpit/files/dashboard.json.

Comments say why code does what it does, briefly and in plain words.

## Reporting a security problem

Please do not open a public issue. See SECURITY.md.
