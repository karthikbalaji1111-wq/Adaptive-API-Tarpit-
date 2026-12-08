#!/usr/bin/env bash
# Adds a demo tenant to a running local stack and gives it the default
# policy, or the one named in TARPIT_POLICY. The tenant answers on every
# host and forwards to the demo API. Running it again is harmless.
set -euo pipefail

cd "$(dirname "$0")/.."
CONTROL=${TARPIT_CONTROL:-http://localhost:8081}
TOKEN=${TARPIT_ADMIN_TOKEN:-local-admin-token-change-me-0123456789}
TENANT=${TARPIT_TENANT:-demo}
POLICY=${TARPIT_POLICY:-deploy/policies/default.json}
auth=(-H "Authorization: Bearer $TOKEN")

for _ in $(seq 1 60); do
	curl -sf "$CONTROL/v1/auth/config" >/dev/null && break
	sleep 1
done

status=$(curl -s -o /dev/null -w '%{http_code}' "${auth[@]}" "$CONTROL/v1/tenants/$TENANT")
if [ "$status" = "404" ]; then
	curl -sS --fail "${auth[@]}" -X POST "$CONTROL/v1/tenants" -H 'Content-Type: application/json' \
		-d "{\"id\":\"$TENANT\",\"name\":\"Demo shop\",\"hosts\":[\"*\"],\"upstream\":\"http://demo-api:8000\",\"owner_email\":\"${TARPIT_BOOTSTRAP_ADMIN_EMAIL:-admin@example.com}\"}" >/dev/null
	echo "created tenant $TENANT"
fi

curl -sS --fail "${auth[@]}" -X PUT "$CONTROL/v1/tenants/$TENANT/policy" \
	--data-binary "@$POLICY" >/dev/null
echo "published $POLICY to tenant $TENANT"
