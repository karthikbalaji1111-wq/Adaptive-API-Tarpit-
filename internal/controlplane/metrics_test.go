package controlplane

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestHTTPMetricsLabelByRoute(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := newHTTPMetrics(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/tenants/{tenant}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	mux.HandleFunc("GET /v1/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	h := m.wrap(mux)

	for _, path := range []string{"/v1/tenants/a", "/v1/tenants/b", "/v1/ok", "/nowhere"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	// Two tenants share one series: the label is the pattern, not the path.
	if n := testutil.ToFloat64(m.requests.WithLabelValues("GET /v1/tenants/{tenant}", "418")); n != 2 {
		t.Errorf("tenant route = %v, want 2", n)
	}
	if n := testutil.ToFloat64(m.requests.WithLabelValues("GET /v1/ok", "200")); n != 1 {
		t.Errorf("ok route = %v, want 1", n)
	}
	if n := testutil.ToFloat64(m.requests.WithLabelValues("unmatched", "404")); n != 1 {
		t.Errorf("unmatched = %v, want 1", n)
	}
	if n := testutil.CollectAndCount(m.seconds); n != 3 {
		t.Errorf("latency series = %d, want 3", n)
	}
}

// Long polls flush and extend their write deadline through
// http.ResponseController, which must reach the real writer.
func TestHTTPMetricsKeepFlushing(t *testing.T) {
	m := newHTTPMetrics(prometheus.NewRegistry())
	h := m.wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("part"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush through the metrics writer: %v", err)
		}
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/bundle/watch", nil))
	if !rec.Flushed {
		t.Fatal("the response was not flushed")
	}
}
