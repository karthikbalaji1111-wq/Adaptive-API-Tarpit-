package telemetry

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProbe(t *testing.T) {
	var ready atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/readyz" && ready.Load():
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("db: down\n"))
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	addr := ":" + port

	var out bytes.Buffer
	if code := Probe(addr, nil, &out); code != 0 {
		t.Fatalf("live: %d %s", code, out.String())
	}
	if code := Probe(addr, []string{"ready"}, &out); code != 1 || !strings.Contains(out.String(), "db: down") {
		t.Fatalf("not ready: %d %q", code, out.String())
	}
	ready.Store(true)
	if code := Probe(addr, []string{"ready"}, &out); code != 0 {
		t.Fatalf("ready: %d", code)
	}
	if code := Probe(addr, []string{"sideways"}, &out); code != 2 {
		t.Fatalf("bad argument: %d", code)
	}
	if code := Probe("nonsense", nil, &out); code != 2 {
		t.Fatalf("bad address: %d", code)
	}
	srv.Close()
	if code := Probe(addr, nil, &out); code != 1 {
		t.Fatalf("server gone: %d", code)
	}
}

func TestLocalURL(t *testing.T) {
	for addr, want := range map[string]string{
		":9090":        "http://127.0.0.1:9090/healthz",
		"0.0.0.0:9090": "http://127.0.0.1:9090/healthz",
		"[::]:9090":    "http://[::1]:9090/healthz",
		"10.0.0.5:91":  "http://10.0.0.5:91/healthz",
	} {
		if got, err := localURL(addr, "/healthz"); err != nil || got != want {
			t.Errorf("localURL(%q) = %q, %v; want %q", addr, got, err, want)
		}
	}
}
