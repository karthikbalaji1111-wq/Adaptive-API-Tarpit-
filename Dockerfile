# One Dockerfile builds every service. Pick which with --build-arg SERVICE.

# The dashboard is a static app compiled into the control plane binary.
FROM --platform=$BUILDPLATFORM node:26-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# Go cross-compiles, so multi-arch images build at native speed.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /web/dist/app ./web/dist/app
ARG SERVICE=tarpit-proxy
ARG VERSION=""
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry.version=${VERSION}" \
    -o /out/app ./cmd/${SERVICE}

# Distroless has no shell or package manager, which keeps the image small
# and leaves very little for an attacker to work with.
FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
