COMPOSE := docker compose -f deploy/docker-compose.yml
ADMIN_TOKEN ?= local-admin-token-change-me

.PHONY: build test test-all lint bench up down logs push-policy

build:
	go build -trimpath -o bin/ ./cmd/...

test:
	go test -race ./...

# Also runs the Postgres tests. Needs a database the tests may wipe.
test-all:
	TARPIT_TEST_POSTGRES_DSN=$${TARPIT_TEST_POSTGRES_DSN:?set TARPIT_TEST_POSTGRES_DSN} go test -race ./...

lint:
	golangci-lint run ./...

bench:
	go test -run '^$$' -bench . -benchmem ./internal/...

up:
	$(COMPOSE) up -d --build

down:
	$(COMPOSE) down

logs:
	$(COMPOSE) logs -f proxy-a proxy-b control

# Publishes deploy/policies/default.json through the control plane.
push-policy:
	curl -sS -X PUT http://localhost:8081/v1/policy \
		-H "Authorization: Bearer $(ADMIN_TOKEN)" \
		-H "X-Author: $${USER:-local}" \
		--data-binary @deploy/policies/default.json
