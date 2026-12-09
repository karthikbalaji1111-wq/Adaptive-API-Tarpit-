// Command tarpit-proxy runs the data plane: a reverse proxy that sits in
// front of an API and decides, request by request, what each client gets.
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/sync/errgroup"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/events"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policysync"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/proxy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/tarpit"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
)

type settings struct {
	listenAddr      string
	adminAddr       string
	upstream        string
	preserveHost    bool
	upstreamTimeout time.Duration
	readTimeout     time.Duration
	tlsCert         string
	tlsKey          string
	upstreamCA      string
	upstreamCert    string
	upstreamKey     string
	trustedProxies  []string
	ja4Header       string
	h2Header        string

	redisAddrs    []string
	redisPassword string
	redisCluster  bool
	redisTLS      bool
	authAddr      string
	kafkaTLS      bool
	redisPrefix   string
	stateTimeout  time.Duration
	failOpen      bool

	kafkaBrokers []string
	kafkaTopic   string
	proxyID      string

	deceptionSecret string
	sessionSecret   string
	sessionPrevious string
	maxTarpitted    int
	adminAPIToken   string

	policyFile   string
	controlURL   string
	controlToken string

	logLevel string
}

func loadSettings(env *config.Env) (*settings, error) {
	s := &settings{
		listenAddr:      env.String("TARPIT_LISTEN_ADDR", ":8080"),
		adminAddr:       env.String("TARPIT_ADMIN_ADDR", defaultAdminAddr),
		preserveHost:    env.Bool("TARPIT_PRESERVE_HOST", false),
		upstreamTimeout: env.Duration("TARPIT_UPSTREAM_TIMEOUT", 30*time.Second),
		readTimeout:     env.Duration("TARPIT_READ_TIMEOUT", 60*time.Second),
		tlsCert:         env.String("TARPIT_TLS_CERT_FILE", ""),
		tlsKey:          env.String("TARPIT_TLS_KEY_FILE", ""),
		upstreamCA:      env.String("TARPIT_UPSTREAM_CA_FILE", ""),
		upstreamCert:    env.String("TARPIT_UPSTREAM_CERT_FILE", ""),
		upstreamKey:     env.String("TARPIT_UPSTREAM_KEY_FILE", ""),
		trustedProxies:  env.List("TARPIT_TRUSTED_PROXIES"),
		ja4Header:       env.String("TARPIT_JA4_HEADER", ""),
		h2Header:        env.String("TARPIT_H2_HEADER", ""),
		redisAddrs:      env.List("TARPIT_REDIS_ADDRS"),
		redisPassword:   env.String("TARPIT_REDIS_PASSWORD", ""),
		redisCluster:    env.Bool("TARPIT_REDIS_CLUSTER", false),
		redisTLS:        env.Bool("TARPIT_REDIS_TLS", false),
		authAddr:        env.String("TARPIT_AUTH_ADDR", ""),
		kafkaTLS:        env.Bool("TARPIT_KAFKA_TLS", false),
		redisPrefix:     env.String("TARPIT_REDIS_PREFIX", "tarpit:"),
		stateTimeout:    env.Duration("TARPIT_STATE_TIMEOUT", 50*time.Millisecond),
		failOpen:        env.Bool("TARPIT_FAIL_OPEN", true),
		kafkaBrokers:    env.List("TARPIT_KAFKA_BROKERS"),
		kafkaTopic:      env.String("TARPIT_KAFKA_TOPIC", "tarpit.requests"),
		proxyID:         env.String("TARPIT_PROXY_ID", hostname()),
		deceptionSecret: env.String("TARPIT_DECEPTION_SECRET", ""),
		sessionSecret:   env.String("TARPIT_SESSION_SECRET", ""),
		sessionPrevious: env.String("TARPIT_SESSION_SECRET_PREVIOUS", ""),
		maxTarpitted:    env.Int("TARPIT_MAX_TARPITTED", 10_000),
		adminAPIToken:   env.String("TARPIT_ADMIN_API_TOKEN", ""),
		policyFile:      env.String("TARPIT_POLICY_FILE", ""),
		controlURL:      env.String("TARPIT_CONTROL_URL", ""),
		controlToken:    env.String("TARPIT_CONTROL_TOKEN", ""),
		logLevel:        env.String("TARPIT_LOG_LEVEL", "info"),
	}

	// With a control plane, each tenant brings its own upstream. Without
	// one, the proxy protects a single API given here.
	s.upstream = env.String("TARPIT_UPSTREAM_URL", "")
	if s.upstream != "" {
		u, err := url.Parse(s.upstream)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			env.Fail("TARPIT_UPSTREAM_URL must be an http or https URL")
		}
	}
	if s.controlURL == "" && s.upstream == "" {
		env.Fail("TARPIT_UPSTREAM_URL is required when there is no TARPIT_CONTROL_URL")
	}
	if s.ja4Header != "" && len(s.trustedProxies) == 0 {
		env.Fail("TARPIT_JA4_HEADER needs TARPIT_TRUSTED_PROXIES, so only the edge can set it")
	}
	if s.h2Header != "" && len(s.trustedProxies) == 0 {
		env.Fail("TARPIT_H2_HEADER needs TARPIT_TRUSTED_PROXIES, so only the edge can set it")
	}
	if (s.tlsCert == "") != (s.tlsKey == "") {
		env.Fail("TARPIT_TLS_CERT_FILE and TARPIT_TLS_KEY_FILE must be set together")
	}
	if s.deceptionSecret != "" && len(s.deceptionSecret) < 32 {
		env.Fail("TARPIT_DECEPTION_SECRET must be at least 32 characters")
	}
	if s.sessionSecret != "" && len(s.sessionSecret) < 32 {
		env.Fail("TARPIT_SESSION_SECRET must be at least 32 characters")
	}
	if s.sessionPrevious != "" && (len(s.sessionPrevious) < 32 || s.sessionSecret == "") {
		env.Fail("TARPIT_SESSION_SECRET_PREVIOUS must be at least 32 characters and needs TARPIT_SESSION_SECRET")
	}
	if s.adminAPIToken != "" && len(s.adminAPIToken) < 32 {
		env.Fail("TARPIT_ADMIN_API_TOKEN must be at least 32 characters")
	}
	if s.maxTarpitted < 1 {
		env.Fail("TARPIT_MAX_TARPITTED must be at least 1")
	}
	if s.readTimeout < 0 {
		env.Fail("TARPIT_READ_TIMEOUT cannot be negative; 0 turns it off")
	}
	// A zero upstream timeout means no limit, so a slow upstream could
	// hold every request. A zero state timeout was quietly replaced.
	if s.stateTimeout <= 0 {
		env.Fail("TARPIT_STATE_TIMEOUT must be positive")
	}
	if s.upstreamTimeout <= 0 {
		env.Fail("TARPIT_UPSTREAM_TIMEOUT must be positive")
	}
	if s.controlURL != "" && s.controlToken == "" {
		env.Fail("TARPIT_CONTROL_TOKEN is required when TARPIT_CONTROL_URL is set")
	}
	return s, env.Err()
}

// defaultAdminAddr is where health, readiness and metrics are served.
const defaultAdminAddr = ":9090"

func main() {
	// "healthcheck [live|ready]" asks a running service how it is, for
	// platforms that check health by running a command.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(telemetry.Probe(cmp.Or(os.Getenv("TARPIT_ADMIN_ADDR"), defaultAdminAddr), os.Args[2:], os.Stderr))
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tarpit-proxy:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadSettings(config.FromOS())
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log, err := telemetry.NewLogger(os.Stdout, cfg.logLevel, "tarpit-proxy")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.SetupTracing(ctx, "tarpit-proxy", telemetry.Version())
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracing(flushCtx)
	}()

	reg := telemetry.NewRegistry()

	initial, err := initialRoutes(cfg)
	if err != nil {
		return err
	}
	holder := policysync.NewHolder(initial)
	configVersion := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "tarpit", Name: "config_version", Help: "Version of the configuration bundle this proxy is running.",
	})
	tenants := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "tarpit", Name: "tenants", Help: "Tenants this proxy is serving.",
	})
	configRejected := prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "tarpit", Name: "config_rejected_total", Help: "Bundles from the control plane this proxy could not use.",
	})
	reg.MustRegister(configVersion, tenants, configRejected)
	track := func(rt *bundle.Runtime) {
		configVersion.Set(float64(rt.Version()))
		tenants.Set(float64(rt.Tenants()))
	}
	track(initial)
	holder.OnChange(track)

	rawStore, canaries, closeStore, err := newStores(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeStore()
	// After a few failures in a row, stop waiting on Redis for a second at
	// a time, so an outage costs a handful of slow requests, not all of them.
	storeOpen := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "tarpit", Name: "state_store_skipped",
		Help: "1 while the proxy has stopped calling the state store after repeated failures.",
	})
	reg.MustRegister(storeOpen)
	store := state.NewBreaker(rawStore, 5, time.Second, func(open bool) {
		if open {
			storeOpen.Set(1)
			log.Error("state store keeps failing, skipping it until it recovers", "fail_open", cfg.failOpen)
			return
		}
		storeOpen.Set(0)
		log.Info("state store recovered")
	})

	var deceiver *deception.Mutator
	if cfg.deceptionSecret != "" {
		if deceiver, err = deception.NewMutator([]byte(cfg.deceptionSecret)); err != nil {
			return err
		}
	} else {
		log.Warn("no TARPIT_DECEPTION_SECRET set, deceive rules will block instead")
	}

	// Session cookies are signed with their own secret, or with a key
	// derived from the deception secret when there is none. Every proxy
	// must share it, so a cookie from one is valid on all.
	var sessions *proxy.Sessions
	if secret := cmp.Or(cfg.sessionSecret, cfg.deceptionSecret); secret != "" {
		var previous [][]byte
		if cfg.sessionPrevious != "" {
			previous = append(previous, []byte(cfg.sessionPrevious))
		}
		if sessions, err = proxy.NewSessions([]byte(secret), previous...); err != nil {
			return err
		}
	} else {
		log.Warn("no TARPIT_SESSION_SECRET or TARPIT_DECEPTION_SECRET set, the session check is off")
	}

	ips, err := fingerprint.NewIPResolver(cfg.trustedProxies)
	if err != nil {
		return err
	}
	var tlsRec *fingerprint.TLSRecorder
	var certs *config.CertReloader
	if cfg.tlsCert != "" {
		tlsRec = fingerprint.NewTLSRecorder()
		if certs, err = config.NewCertReloader(cfg.tlsCert, cfg.tlsKey); err != nil {
			return err
		}
		// Renewed certificates are picked up within a minute.
		go certs.Watch(ctx, time.Minute, log)
		reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: "tarpit", Name: "tls_cert_expiry_timestamp_seconds",
			Help: "When the TLS certificate being served expires, as a Unix time.",
		}, func() float64 { return float64(certs.NotAfter().Unix()) }))
	}

	var fpOpts []fingerprint.Option
	if cfg.ja4Header != "" {
		fpOpts = append(fpOpts, fingerprint.WithEdgeJA4(cfg.ja4Header))
	}
	if cfg.h2Header != "" {
		fpOpts = append(fpOpts, fingerprint.WithEdgeH2(cfg.h2Header))
	}

	var sink events.Sink = events.Discard{}
	var eventRunner events.Runner
	if len(cfg.kafkaBrokers) > 0 {
		k, err := events.NewKafka(events.KafkaConfig{
			Brokers:  cfg.kafkaBrokers,
			TLS:      config.ClientTLS(cfg.kafkaTLS),
			Topic:    cfg.kafkaTopic,
			Logger:   log,
			Registry: reg,
		})
		if err != nil {
			return err
		}
		sink, eventRunner = k, k
	} else {
		log.Warn("no TARPIT_KAFKA_BROKERS set, request events are not recorded")
	}

	// The tracing wrappers cost CPU on every request, so they are only
	// added when spans are exported. Without them, a caller's trace
	// headers still reach the upstream untouched.
	tracing := telemetry.TracingEnabled()
	transport := proxy.NewTransport(cfg.upstreamTimeout)
	upstreamTLS, clientCerts, err := config.UpstreamTLS(cfg.upstreamCA, cfg.upstreamCert, cfg.upstreamKey)
	if err != nil {
		return fmt.Errorf("upstream TLS: %w", err)
	}
	if upstreamTLS != nil {
		transport.TLSClientConfig = upstreamTLS
	}
	if clientCerts != nil {
		go clientCerts.Watch(ctx, time.Minute, log)
	}
	var upstream http.RoundTripper = transport
	if tracing {
		upstream = otelhttp.NewTransport(upstream)
	}
	traced := func(h http.Handler, name string) http.Handler {
		if !tracing {
			return h
		}
		return telemetry.TraceHandler(h, name)
	}

	handler, err := proxy.New(proxy.Config{
		PreserveHost: cfg.preserveHost,
		Routes:       holder,
		Store:        store,
		Fingerprints: fingerprint.NewBuilder(ips, tlsRec, fpOpts...),
		StoreTimeout: cfg.stateTimeout,
		FailOpen:     cfg.failOpen,
		Tarpits:      tarpit.NewPool(cfg.maxTarpitted),
		Deceiver:     deceiver,
		Canaries:     canaries,
		Sessions:     sessions,
		Events:       sink,
		ProxyID:      cfg.proxyID,
		Transport:    upstream,
		Logger:       log,
		Metrics:      proxy.NewMetrics(reg),
	})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.listenAddr,
		Handler:           traced(handler, "proxy"),
		ReadHeaderTimeout: 10 * time.Second,
		// A client must finish sending its request, body included, in this
		// time. Without it a client could trickle a body forever and hold
		// a connection to the upstream while it does. Answers have no
		// limit, since the tarpit itself sends them slowly.
		ReadTimeout:    cfg.readTimeout,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		BaseContext:    func(net.Listener) context.Context { return ctx },
	}
	if tlsRec != nil {
		srv.TLSConfig = tlsRec.Wrap(&tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.GetCertificate})
		srv.ConnState = func(c net.Conn, s http.ConnState) {
			if s == http.StateClosed || s == http.StateHijacked {
				tlsRec.Forget(c.RemoteAddr().String())
			}
		}
	}

	var syncer *policysync.Client
	if cfg.controlURL != "" {
		syncer, err = policysync.NewClient(cfg.controlURL, cfg.controlToken, holder, log)
		if err != nil {
			return err
		}
		syncer.OnRejected(configRejected.Inc)
	}

	admin := telemetry.AdminServer(cfg.adminAddr, adminRoutes(reg, readiness(cfg, store, syncer), canaries, cfg.adminAPIToken))

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		log.Info("proxy listening", "addr", cfg.listenAddr, "tenants", holder.Current().Tenants(), "tls", tlsRec != nil)
		return telemetry.Serve(ctx, srv, 25*time.Second, func() error {
			if tlsRec != nil {
				return srv.ListenAndServeTLS("", "")
			}
			return srv.ListenAndServe()
		})
	})
	g.Go(func() error {
		return telemetry.Serve(ctx, admin, 5*time.Second, admin.ListenAndServe)
	})
	if cfg.authAddr != "" {
		// Decisions for gateways such as Envoy, ingress-nginx and Traefik.
		auth := &http.Server{
			Addr:              cfg.authAddr,
			Handler:           traced(handler.AuthHandler(), "proxy-auth"),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       cfg.readTimeout,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 << 10,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		log.Info("gateway decisions listening", "addr", cfg.authAddr)
		g.Go(func() error {
			return telemetry.Serve(ctx, auth, 25*time.Second, auth.ListenAndServe)
		})
	}
	if eventRunner != nil {
		g.Go(func() error { return eventRunner.Run(ctx) })
	}
	if syncer != nil {
		g.Go(func() error {
			syncer.Run(ctx)
			return nil
		})
	}

	err = g.Wait()
	log.Info("proxy stopped")
	return err
}

// initialRoutes picks what to serve before the control plane answers: the
// config file if there is one, otherwise a single tenant that lets
// everything through to TARPIT_UPSTREAM_URL, otherwise nothing at all.
func initialRoutes(cfg *settings) (*bundle.Runtime, error) {
	switch {
	case cfg.policyFile != "":
		return policysync.LoadFile(cfg.policyFile, cfg.upstream)
	case cfg.upstream != "":
		return bundle.Compile(bundle.Single(&policy.Policy{Rules: []policy.Rule{}}, cfg.upstream))
	default:
		return bundle.Empty(), nil
	}
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "proxy"
	}
	return h
}

// newStores picks Redis when addresses are given, and memory otherwise.
// It returns the rate store and the canary registry, which share a client.
func newStores(ctx context.Context, cfg *settings, log *slog.Logger) (state.Store, deception.Registry, func(), error) {
	if len(cfg.redisAddrs) == 0 {
		log.Warn("no TARPIT_REDIS_ADDRS set, using in-memory state; rates will not be shared between proxies")
		mem := state.NewMemory()
		sweepCtx, cancel := context.WithCancel(ctx)
		go func() {
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for {
				select {
				case <-sweepCtx.Done():
					return
				case now := <-t.C:
					mem.Sweep(now)
				}
			}
		}()
		reg := deception.NewMemoryRegistry()
		mem.CheckCanaries(func(token string) bool {
			_, err := reg.Lookup(context.Background(), token)
			return err == nil
		})
		return mem, reg, cancel, nil
	}

	client := redis.NewUniversalClient(&redis.UniversalOptions{
		Addrs:         cfg.redisAddrs,
		Password:      cfg.redisPassword,
		IsClusterMode: cfg.redisCluster,
		TLSConfig:     config.ClientTLS(cfg.redisTLS),
		DialTimeout:   2 * time.Second,
		ReadTimeout:   cfg.stateTimeout,
		WriteTimeout:  cfg.stateTimeout,
		PoolSize:      256,
		MinIdleConns:  16,
		// Every call here is a few hundred bytes, so the 32 KiB default
		// buffers would only cost memory, 64 KiB for each pooled conn.
		ReadBufferSize:  4 << 10,
		WriteBufferSize: 4 << 10,
	})

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		// Starting anyway matches fail open: the proxy serves traffic and
		// the state store error metric reports the problem.
		if !cfg.failOpen {
			_ = client.Close()
			return nil, nil, nil, fmt.Errorf("redis: %w", err)
		}
		log.Warn("redis not reachable at start up", "err", err)
	}
	closer := func() {
		if err := client.Close(); err != nil && !errors.Is(err, redis.ErrClosed) {
			log.Warn("closing redis", "err", err)
		}
	}
	return state.NewRedis(client, cfg.redisPrefix), deception.NewRedisRegistry(client, cfg.redisPrefix), closer, nil
}

// readiness lists what must work before the proxy takes traffic. Failing
// open, the proxy still serves every request while Redis is down, so Redis
// is left out: if it were checked, one Redis outage would pull every proxy
// out of the load balancer at once and turn a degraded service into no
// service. The state store error metric and its alert report the outage.
// Failing closed, the proxy refuses requests without Redis, so it should
// step aside until Redis is back.
//
// A proxy whose only source of configuration is the control plane is not
// ready until it has heard from it once. Before that it knows no hosts and
// would answer every request with an error, so a new pod started during a
// control plane outage stays out of the load balancer, and the pods
// already serving keep their last configuration. A policy file is a
// fallback to serve from, so with one the proxy is ready at once.
func readiness(cfg *settings, store state.Store, syncer *policysync.Client) []telemetry.Check {
	var checks []telemetry.Check
	if syncer != nil && cfg.policyFile == "" {
		checks = append(checks, telemetry.Check{Name: "configuration", Fn: func(context.Context) error {
			if !syncer.Synced() {
				return errors.New("waiting for the first configuration from the control plane")
			}
			return nil
		}})
	}
	if !cfg.failOpen {
		checks = append(checks, telemetry.Check{Name: "state-store", Fn: store.Ping})
	}
	return checks
}
