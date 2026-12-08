# Using the tarpit with an existing gateway

The tarpit can sit in front of an API as a reverse proxy, which is how it
does everything it can do. Many teams already run a gateway, though, and
would rather not add another hop. For them, the proxy also answers the
question gateways ask an external authorization service: may this request
go ahead?

## How it works

Set TARPIT_AUTH_ADDR, for example to :8083, or proxy.gatewayAuth.enabled
in the Helm chart. Before forwarding each request, the gateway sends its
method, path and headers to that port. The tarpit identifies the client,
counts the request, reads its risk score, runs the tenant's policy and
records the event, exactly as it does for traffic it proxies itself. Then
it answers:

    allow      200, with X-Tarpit-Client-Id, X-Tarpit-Decision and
               X-Tarpit-Rule headers the gateway can pass to the API
    throttle   429 with Retry-After
    block      403
    tarpit     held for the rule's delay, then 200
    deceive    403

The gateway goes ahead on 200 and sends anything else back to the client.

## What you give up

A gateway asks before the request and never shows the tarpit the
response. So a tarpit can hold a request but cannot trickle the body out
slowly, and deception cannot swap fake data in. Deceive rules refuse the
request instead. If fake data matters to you, run the tarpit as a proxy,
at least for the routes scrapers want most.

The gateway terminates TLS, so the tarpit cannot see the handshake
itself. If the gateway or the CDN in front of it can compute JA4, pass it
in a header and set TARPIT_JA4_HEADER to that header's name. Otherwise
the other signals all still work, and the browser consistency checks
still use X-Forwarded-Proto to tell whether the client used HTTPS.

## Sessions

Gateways send the client's cookies along with everything else, so a
session cookie names the client in auth mode just as it does in the
proxy, across addresses. What a gateway cannot do is set a cookie on the
answer. So behind a gateway the session check needs proof of work, and
the gateway must send the paths under /.well-known/tarpit/ to the
tarpit's proxy port, without asking the auth port first. Browsers earn
their cookie there; see sessions.md. Without proof of work there is
nowhere to get a cookie, and every client passes the check. The Envoy
example below has the route.

## Trust

The auth port believes the gateway's description of the request, so only
the gateway may reach it. The Helm chart serves it on its own Service and
network policy; narrow proxy.gatewayAuth.from to your gateway's namespace.
Set TARPIT_TRUSTED_PROXIES to the gateway's addresses so the client
address is read from the X-Forwarded-For header the gateway adds.

## Envoy

Add the HTTP ext_authz filter before the router, and a cluster for the
tarpit. deploy/gateways/envoy.yaml is a complete, working example; the
local stack runs it with docker compose --profile gateway, on port 10000,
and the end to end test checks it. The essential part:

    - name: envoy.filters.http.ext_authz
      typed_config:
        "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthz
        transport_api_version: V3
        failure_mode_allow: true
        allowed_headers:
          patterns: [{ safe_regex: { regex: ".*" } }]
        http_service:
          server_uri: { uri: "http://tarpit-proxy-auth:8083", cluster: tarpit_auth, timeout: 10s }
          authorization_response:
            allowed_upstream_headers:
              patterns: [{ prefix: "x-tarpit-", ignore_case: true }]

Set use_remote_address: true on the connection manager so that Envoy adds
the client's address to X-Forwarded-For. failure_mode_allow keeps the API
up if the tarpit cannot answer, which matches the proxy's own default.

## ingress-nginx and plain nginx

ingress-nginx is no longer maintained upstream, but plenty of clusters
still run it, and plain nginx's auth_request works the same way. Annotate the Ingress of the API you want to protect:

    nginx.ingress.kubernetes.io/auth-url: "http://tarpit-proxy-auth.tarpit.svc.cluster.local:8083/"
    nginx.ingress.kubernetes.io/auth-response-headers: "X-Tarpit-Client-Id,X-Tarpit-Decision,X-Tarpit-Rule"

ingress-nginx sends the original URL in X-Original-URL and the method in
X-Original-Method, which the tarpit reads. Note that ingress-nginx turns
any answer other than 2xx, 401 and 403 into a 500, so throttled clients
see 500 rather than 429.

## Traefik

Define a ForwardAuth middleware and attach it to the API's router:

    apiVersion: traefik.io/v1alpha1
    kind: Middleware
    metadata:
      name: tarpit
    spec:
      forwardAuth:
        address: http://tarpit-proxy-auth.tarpit.svc.cluster.local:8083/
        authResponseHeaders: [X-Tarpit-Client-Id, X-Tarpit-Decision, X-Tarpit-Rule]

Traefik describes the request in X-Forwarded-Method, X-Forwarded-Host and
X-Forwarded-Uri, which the tarpit reads.
