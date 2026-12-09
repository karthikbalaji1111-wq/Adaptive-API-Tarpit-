package telemetry

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAdminHandler(t *testing.T) {
	healthy := true
	h := AdminHandler(NewRegistry(), Check{Name: "db", Fn: func(context.Context) error {
		if healthy {
			return nil
		}
		return errors.New("down")
	}})

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	if rec := get("/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("healthz: %d", rec.Code)
	}
	if rec := get("/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("readyz healthy: %d", rec.Code)
	}
	healthy = false
	if rec := get("/readyz"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "db: down") {
		t.Fatalf("readyz unhealthy: %d %q", rec.Code, rec.Body.String())
	}
	if rec := get("/metrics"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "go_goroutines") {
		t.Fatalf("metrics: %d", rec.Code)
	}
}

func TestOptionalCheckOnlyDegrades(t *testing.T) {
	down := errors.New("down")
	dbUp, cacheUp := true, false
	check := func(up *bool) func(context.Context) error {
		return func(context.Context) error {
			if *up {
				return nil
			}
			return down
		}
	}
	checks := []Check{
		{Name: "db", Fn: check(&dbUp)},
		{Name: "cache", Fn: check(&cacheUp), Optional: true},
	}
	reg := NewRegistry()
	WatchDependencies(reg, checks...)
	h := AdminHandler(reg, checks...)

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	rec := get("/readyz")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cache: degraded: down") {
		t.Fatalf("optional outage should only degrade: %d %q", rec.Code, rec.Body.String())
	}
	metrics := get("/metrics").Body.String()
	for _, want := range []string{
		`tarpit_dependency_up{dependency="cache"} 0`,
		`tarpit_dependency_up{dependency="db"} 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s", want)
		}
	}

	dbUp = false
	rec = get("/readyz")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "db: down") {
		t.Fatalf("required outage should fail: %d %q", rec.Code, rec.Body.String())
	}
}

func TestNewLogger(t *testing.T) {
	var sb strings.Builder
	log, err := NewLogger(&sb, "warn", "svc")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hidden")
	log.Warn("shown")
	if strings.Contains(sb.String(), "hidden") || !strings.Contains(sb.String(), `"service":"svc"`) {
		t.Fatalf("unexpected output %q", sb.String())
	}
	if _, err := NewLogger(&sb, "loud", "svc"); err == nil {
		t.Fatal("bad level should fail")
	}
}

func TestRegistryReportsBuildInfo(t *testing.T) {
	mfs, err := NewRegistry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "tarpit_build_info" {
			continue
		}
		for _, l := range mf.GetMetric()[0].GetLabel() {
			if l.GetName() == "version" && l.GetValue() == "" {
				t.Fatal("build info has an empty version")
			}
		}
		return
	}
	t.Fatal("tarpit_build_info is missing")
}

func TestServeReturnsListenErrors(t *testing.T) {
	srv := &http.Server{Addr: "bad"}
	want := errors.New("address in use")
	if err := Serve(context.Background(), srv, time.Second, func() error { return want }); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func TestServeLetsRequestsFinishOnShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	srv := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(started)
			time.Sleep(200 * time.Millisecond)
			_, _ = io.WriteString(w, "done")
		}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, srv, 5*time.Second, func() error { return srv.Serve(ln) }) }()

	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String())
		if err != nil {
			answer <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		answer <- string(b)
	}()
	<-started
	cancel()

	if got := <-answer; got != "done" {
		t.Fatalf("in-flight request got %q", got)
	}
	if err := <-served; err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

func TestAdminServerBoundsReads(t *testing.T) {
	srv := AdminServer(":0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("unbounded reads: %+v", srv)
	}
	if srv.WriteTimeout != 0 {
		t.Fatal("a write timeout would cut CPU profiles short")
	}
	if srv.MaxHeaderBytes == 0 || srv.MaxHeaderBytes > 64<<10 {
		t.Fatalf("header limit = %d", srv.MaxHeaderBytes)
	}
}
