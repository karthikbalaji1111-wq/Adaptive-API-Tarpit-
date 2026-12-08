package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
)

// productJSON is about the size of one product from the demo API.
const productJSON = `{"id":7,"sku":"SKU-0007","name":"Walnut desk lamp","category":"lighting",` +
	`"price":89.99,"currency":"USD","stock":42,"rating":4.6,"reviews":318,` +
	`"tags":["desk","lamp","walnut"],"updated_at":"2026-12-01T10:00:00Z"}`

// staticTransport answers every request in memory, so a benchmark
// measures the proxy and not the network or an upstream server.
type staticTransport struct{ body string }

func (t staticTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(t.body)),
		ContentLength: int64(len(t.body)),
		Request:       r,
	}, nil
}

// benchProxy builds a proxy with the shipped default policy, an in memory
// rate store and an in memory upstream.
func benchProxy(b *testing.B) *Proxy {
	b.Helper()
	raw, err := os.ReadFile("../../deploy/policies/default.json")
	if err != nil {
		b.Fatal(err)
	}
	pol, err := policy.Parse(raw)
	if err != nil {
		b.Fatal(err)
	}
	trusted, err := fingerprint.NewIPResolver([]string{"127.0.0.1/32"})
	if err != nil {
		b.Fatal(err)
	}
	mut, err := deception.NewMutator([]byte("bench-deception-secret-0123456789abcdef"))
	if err != nil {
		b.Fatal(err)
	}
	px, err := New(Config{
		Routes:       routesFor(b, pol, "http://upstream.internal"),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(trusted, nil),
		FailOpen:     true,
		Deceiver:     mut,
		Canaries:     deception.NewMemoryRegistry(),
		Metrics:      NewMetrics(prometheus.NewRegistry()),
		Transport:    staticTransport{body: productJSON},
	})
	if err != nil {
		b.Fatal(err)
	}
	return px
}

// benchPaths are the decision paths measured by the load test, with the
// headers that send a request down each one.
var benchPaths = []struct {
	name   string
	header http.Header
}{
	{"allow", http.Header{
		"User-Agent":      {"Mozilla/5.0 (X11; Linux x86_64) Chrome/131.0"},
		"Accept":          {"application/json"},
		"Accept-Language": {"en-US"},
	}},
	{"block", http.Header{"User-Agent": {"Mozilla/5.0"}}},
	{"deceive", http.Header{"User-Agent": {"python-requests/2.32"}, "Accept": {"*/*"}}},
}

// BenchmarkServeHTTP measures one request through the proxy on each path,
// with clients spread over many addresses as in the load test.
func BenchmarkServeHTTP(b *testing.B) {
	for _, bp := range benchPaths {
		b.Run(bp.name, func(b *testing.B) {
			px := benchProxy(b)
			// Cloning a template is close to what the server allocates
			// for each request it reads.
			tmpl := httptest.NewRequest(http.MethodGet, "http://shop.example/api/products/7", nil)
			tmpl.RemoteAddr = "127.0.0.1:40000"
			tmpl.Header = bp.header
			var next atomic.Uint64
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					n := next.Add(1) % 50_000
					req := tmpl.Clone(tmpl.Context())
					req.Header.Set("X-Forwarded-For", "10.0."+strconv.Itoa(int(n>>8))+"."+strconv.Itoa(int(n&0xff)))
					w := httptest.NewRecorder()
					px.ServeHTTP(w, req)
					if w.Code >= 500 {
						b.Fatalf("status %d", w.Code)
					}
				}
			})
		})
	}
}
