COMPOSE := docker compose -f deploy/docker-compose.yml
ADMIN_TOKEN ?= local-admin-token-change-me-0123456789
TENANT ?= demo

.PHONY: build test test-all lint bench fuzz up observe seed down logs push-policy e2e simulate loadtest chaos kind-e2e dashboard

build:
	go build -trimpath -o bin/ ./cmd/...

# Builds the dashboard into web/dist, where the control plane embeds it.
dashboard:
	cd web && npm ci && npm run build

test:
	go test -race ./...

# Also runs the Postgres tests. Needs a database the tests may wipe.
test-all:
	TARPIT_TEST_POSTGRES_DSN=$${TARPIT_TEST_POSTGRES_DSN:?set TARPIT_TEST_POSTGRES_DSN} go test -race ./...

lint:
	golangci-lint run ./...

bench:
	go test -run '^$$' -bench . -benchmem ./internal/...

# Runs each fuzz test for FUZZTIME (default 30s).
fuzz:
	scripts/fuzz.sh

# Returns once every service reports itself healthy.
up:
	$(COMPOSE) up -d --build --wait --wait-timeout 300

# Like up, plus Prometheus on 9095, Grafana on 3000 and Jaeger on 16686,
# with tracing turned on.
observe:
	OTEL_EXPORTER_OTLP_ENDPOINT=http://jaeger:4318 $(COMPOSE) --profile observability up -d --build --wait --wait-timeout 300

# Adds the demo tenant with the default policy.
seed:
	./scripts/seed.sh

down:
	$(COMPOSE) --profile observability --profile gateway down

# Starts the full stack in Docker and checks it end to end.
e2e:
	./scripts/e2e.sh

# Plays people, scrapers, stealth crawlers and a botnet through the stack
# and prints how each was treated. DURATION=5m make simulate runs longer.
simulate:
	./scripts/simulate.sh

# Measures throughput and added latency for each decision path on this
# machine. Needs redis-server and taskset. See docs/performance.md.
loadtest:
	./scripts/loadtest.sh

# Breaks Redis, Redpanda, ClickHouse, Postgres, the control plane and one
# proxy in turn while traffic flows, and checks nothing reaches people.
chaos:
	./scripts/chaos.sh

# Installs the Helm chart on a local kind cluster and sends traffic
# through it. Needs kind, kubectl and helm.
kind-e2e:
	./scripts/kind-e2e.sh

logs:
	$(COMPOSE) logs -f proxy-a proxy-b control scorer

# Publishes deploy/policies/default.json to one tenant.
push-policy:
	curl -sS -X PUT http://localhost:8081/v1/tenants/$(TENANT)/policy \
		-H "Authorization: Bearer $(ADMIN_TOKEN)" \
		--data-binary @deploy/policies/default.json
