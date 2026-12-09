#!/usr/bin/env bash
# Installs the Helm chart on a local Kubernetes cluster and checks that it
# really works there: pods become ready under the restricted Pod Security
# Standard, the proxies pick up configuration from the control plane,
# traffic through the proxy Service is treated the way the policy says,
# proxies on different nodes share one rate limit, and a rolling restart
# of the proxies under load fails no request.
#
# Needs docker, kind, kubectl and helm. Uses the current kind cluster named
# by CLUSTER (default tarpit), creating it if it does not exist.
#
# By default it builds the images and installs the chart from this checkout.
# With RELEASE set to a published version, such as 0.1.0, it installs that
# chart and its images from GHCR instead, to prove a release installs.
#
# Run it with: make kind-e2e
set -euo pipefail

cd "$(dirname "$0")/.."
CLUSTER=${CLUSTER:-tarpit}
NS=tarpit
RELEASE=${RELEASE:-}
REGISTRY=ghcr.io/karthikbalaji1111-wq
ADMIN_TOKEN=kind-admin-token-0123456789-0123456789
pids=()

step() { echo; echo "== $*"; }
fail() {
	echo "FAIL: $*" >&2
	kubectl get pods -A -o wide >&2 || true
	kubectl -n "$NS" get events --sort-by=.lastTimestamp >&2 | tail -30 || true
	kubectl -n "$NS" logs -l app.kubernetes.io/component=control --tail=40 >&2 || true
	kubectl -n "$NS" logs -l app.kubernetes.io/component=proxy --tail=40 >&2 || true
	exit 1
}
cleanup() {
	for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
}
trap cleanup EXIT

step "Cluster"
if ! kind get clusters | grep -qx "$CLUSTER"; then
	kind create cluster --name "$CLUSTER" --config deploy/kind/cluster.yaml --wait 180s
fi
kubectl config use-context "kind-$CLUSTER" >/dev/null

# The demo API is never published, so it is always built here.
services=(demo-api)
chart=(deploy/helm/tarpit)
if [ -n "$RELEASE" ]; then
	chart=("oci://$REGISTRY/charts/tarpit" --version "$RELEASE"
		--set image.registry="$REGISTRY" --set image.tag="$RELEASE" --set image.pullPolicy=IfNotPresent)
else
	services+=(tarpit-proxy tarpit-control tarpit-scorer)
fi

step "Building images and loading them into the cluster"
for svc in "${services[@]}"; do
	name=$svc
	[ "$svc" = demo-api ] && name=tarpit-demo-api
	docker build -q --build-arg SERVICE="$svc" -t "local/$name:ci" . >/dev/null
	kind load docker-image --name "$CLUSTER" "local/$name:ci" >/dev/null
	echo "loaded local/$name:ci"
done

step "Starting dependencies"
kubectl apply -f deploy/kind/deps.yaml >/dev/null
kubectl -n deps wait --for=condition=Available deploy --all --timeout=300s >/dev/null ||
	fail "dependencies did not start"
echo "Redis, Redpanda, ClickHouse, Postgres and the demo API are up"

step "Installing the chart"
# The same namespace rules production uses: restricted pods only.
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl label namespace "$NS" pod-security.kubernetes.io/enforce=restricted --overwrite >/dev/null
helm upgrade --install tarpit "${chart[@]}" -n "$NS" -f deploy/kind/values.yaml \
	--wait --timeout 10m || fail "helm install did not finish"
kubectl -n "$NS" get pods
echo "every pod is ready under the restricted Pod Security Standard"

forward() {
	kubectl -n "$NS" port-forward "svc/$1" "$2:$3" >/dev/null 2>&1 &
	pids+=($!)
}
forward tarpit-control 18081 8081
forward tarpit-proxy 18080 80
forward tarpit-proxy-admin 19090 9090
for _ in $(seq 1 30); do
	curl -sf -o /dev/null localhost:18081/v1/auth/config && curl -sf -o /dev/null localhost:19090/healthz && break
	sleep 1
done

step "Creating a tenant through the control plane"
api() { curl -sS --fail -H "Authorization: Bearer $ADMIN_TOKEN" "$@"; }
api -X POST localhost:18081/v1/tenants -H 'Content-Type: application/json' \
	-d '{"id":"demo","name":"Demo shop","hosts":["*"],"upstream":"http://demo-api.deps.svc.cluster.local:8000","owner_email":"admin@example.com"}' >/dev/null ||
	fail "could not create the tenant"
api -X PUT localhost:18081/v1/tenants/demo/policy --data-binary @deploy/policies/default.json >/dev/null ||
	fail "could not publish the policy"
want=$(api localhost:18081/v1/bundle | grep -o '"version":[0-9]*' | head -1 | cut -d: -f2)
on_config() { [ "$(curl -s localhost:19090/metrics | awk '$1 == "tarpit_config_version" {print $2}')" = "$want" ]; }
for _ in $(seq 1 30); do on_config && break; sleep 1; done
on_config || fail "proxy never reached configuration $want"
echo "proxies are on configuration $want"
if [ -n "$RELEASE" ]; then
	metrics=$(curl -s localhost:19090/metrics)
	grep -q "^tarpit_build_info{.*version=\"v$RELEASE\"" <<<"$metrics" ||
		fail "the proxy does not report version v$RELEASE"
	echo "the proxy reports version v$RELEASE"
fi

step "Sending traffic through the proxy Service"
browser=(-H "User-Agent: Mozilla/5.0 (X11; Linux x86_64) Chrome/131.0" -H "Accept: application/json" -H "Accept-Language: en-US")
code=$(curl -s -o /tmp/person.json -w '%{http_code}' "${browser[@]}" localhost:18080/api/products/7)
[ "$code" = 200 ] || fail "a person got $code"
# What the person got is the real record, since people pass untouched.
real=$(cat /tmp/person.json)
code=$(curl -s -o /tmp/scraper.json -w '%{http_code}' -H "User-Agent: python-requests/2.32" -H "Accept: */*" localhost:18080/api/products/7)
[ "$code" = 200 ] || fail "the scraper got $code"
[ "$(cat /tmp/scraper.json)" != "$real" ] || fail "the scraper got the real record"
code=$(curl -s -o /dev/null -w '%{http_code}' -H "User-Agent: Mozilla/5.0" -H "Accept:" localhost:18080/api/products/7)
[ "$code" = 403 ] || fail "a client without Accept got $code, expected 403"
echo "people get real data, scrapers get fake data, and header-less scripts are blocked"

step "Checking the cluster objects"
kubectl -n "$NS" get pdb tarpit-proxy tarpit-control tarpit-scorer >/dev/null || fail "disruption budgets missing"
kubectl -n "$NS" get networkpolicy tarpit-proxy tarpit-control tarpit-scorer >/dev/null || fail "network policies missing"
echo "disruption budgets and network policies are in place"

# incluster starts a throwaway pod in the deps namespace that runs a shell
# script with curl, so requests go through the proxy Service the way other
# pods would reach it, spread over every proxy. finished waits for it and
# prints what it wrote.
incluster() {
	kubectl -n deps delete pod "$1" --ignore-not-found >/dev/null
	kubectl -n deps run "$1" --restart=Never --image=curlimages/curl:8.11.1 \
		--command -- sh -c "$2" >/dev/null
}
finished() {
	kubectl -n deps wait --for=jsonpath='{.status.phase}'=Succeeded "pod/$1" --timeout="$2" >/dev/null ||
		fail "the in-cluster client $1 did not finish"
	kubectl -n deps logs "$1"
	kubectl -n deps delete pod "$1" --wait=false >/dev/null
}
partner=(-H "User-Agent: PartnerSync/1.0" -H "Accept: application/json")
svc=http://tarpit-proxy.$NS.svc.cluster.local

# proxy_metric sums one metric on one proxy pod. A port forward reaches the
# admin port without going through the network policy.
proxy_metric() {
	local port=$((20000 + RANDOM % 10000))
	kubectl -n "$NS" port-forward "pod/$1" "$port:9090" >/dev/null 2>&1 &
	local pf=$!
	local out=""
	for _ in $(seq 1 30); do
		out=$(curl -sf "localhost:$port/metrics") && break
		sleep 0.3
	done
	kill "$pf" 2>/dev/null || true
	awk -v m="$2" '$1 == m || index($1, m "{") == 1 {s += $2} END {print s + 0}' <<<"$out"
}
proxy_pods() { kubectl -n "$NS" get pods -l app.kubernetes.io/component=proxy -o jsonpath='{.items[*].metadata.name}'; }

step "Spreading proxies over nodes"
workers=$(kubectl get nodes -l '!node-role.kubernetes.io/control-plane' --no-headers | wc -l)
used=$(kubectl -n "$NS" get pods -l app.kubernetes.io/component=proxy \
	-o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u | wc -l)
if [ "$workers" -gt 1 ]; then
	[ "$used" -ge 2 ] || fail "every proxy runs on one node"
fi
echo "$(proxy_pods | wc -w) proxies run on $used of $workers worker nodes"

step "Sharing one rate limit between proxies"
api -X PUT localhost:18081/v1/tenants/demo/policy \
	-d '{"rules":[{"id":"search-limit","match":{"path_prefix":"/api/search"},"action":"throttle","rate_limit_per_minute":30}]}' >/dev/null ||
	fail "could not publish the limit policy"
want=$(api localhost:18081/v1/bundle | grep -o '"version":[0-9]*' | head -1 | cut -d: -f2)
for pod in $(proxy_pods); do
	for _ in $(seq 1 30); do
		[ "$(proxy_metric "$pod" tarpit_config_version)" = "$want" ] && break
		sleep 1
	done
	[ "$(proxy_metric "$pod" tarpit_config_version)" = "$want" ] || fail "$pod never reached configuration $want"
done
declare -A before
for pod in $(proxy_pods); do before[$pod]=$(proxy_metric "$pod" tarpit_requests_total); done
incluster limit-check "for i in \$(seq 1 90); do curl -s -o /dev/null -w '%{http_code}\\n' ${partner[*]@Q} '$svc/api/search?q=lamp'; done"
codes=$(finished limit-check 120s)
ok=$(grep -c '^200$' <<<"$codes" || true)
limited=$(grep -c '^429$' <<<"$codes" || true)
served=0
for pod in $(proxy_pods); do
	[ "$(proxy_metric "$pod" tarpit_requests_total)" -gt "${before[$pod]}" ] && served=$((served + 1))
done
[ $((ok + limited)) = 90 ] || fail "expected 90 answers of 200 or 429, got: $(sort <<<"$codes" | uniq -c | tr '\n' ' ')"
[ "$served" -ge 2 ] || fail "only $served proxy served the requests, so the limit was not shared"
# Counted on each proxy alone, 3 proxies would let up to 90 through.
[ "$ok" -ge 25 ] && [ "$ok" -le 33 ] || fail "$ok of 90 got through a limit of 30 a minute"
echo "$served proxies served 90 requests from one client and let $ok through a shared limit of 30 a minute"

step "Rolling out new proxies under load"
incluster rollout-load "end=\$((\$(date +%s) + 100)); while [ \$(date +%s) -lt \$end ]; do curl -s -o /dev/null --max-time 10 -w '%{http_code}\\n' ${partner[*]@Q} '$svc/api/products/7'; sleep 0.05; done"
sleep 15
kubectl -n "$NS" rollout restart deploy/tarpit-proxy >/dev/null
kubectl -n "$NS" rollout status deploy/tarpit-proxy --timeout=180s >/dev/null || fail "the proxy rollout did not finish"
echo "every proxy was replaced while requests kept coming"
codes=$(finished rollout-load 180s)
total=$(wc -l <<<"$codes")
bad=$(grep -vc '^200$' <<<"$codes" || true)
[ "$total" -ge 200 ] || fail "the load client only sent $total requests"
[ "$bad" = 0 ] || fail "$bad of $total requests failed during the rollout: $(sort <<<"$codes" | uniq -c | tr '\n' ' ')"
echo "all $total requests during the rollout were answered with 200"

echo
echo "Kubernetes test passed."
