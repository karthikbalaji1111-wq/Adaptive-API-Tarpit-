package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
)

// watchedBody counts what is read from the upstream and notes when the
// proxy is done with it.
type watchedBody struct {
	io.ReadCloser
	read   *atomic.Int64
	closed *atomic.Bool
}

func (b watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Add(int64(n))
	return n, err
}

func (b watchedBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

type watchedTransport struct {
	read   atomic.Int64
	closed atomic.Bool
}

func (t *watchedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := strings.Repeat("x", 1<<20)
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"text/plain"}},
		Body:          watchedBody{io.NopCloser(strings.NewReader(body)), &t.read, &t.closed},
		ContentLength: int64(len(body)),
		Request:       r,
	}, nil
}

// firstWrite remembers whether the upstream was already released when
// the first byte went to the client.
type firstWrite struct {
	*httptest.ResponseRecorder
	upstream *watchedTransport
	released atomic.Bool
	wrote    bool
}

func (w *firstWrite) Write(p []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
		w.released.Store(w.upstream.closed.Load())
	}
	return w.ResponseRecorder.Write(p)
}

func newHeldProxy(t *testing.T, tarpitJSON string) (*Proxy, *watchedTransport) {
	t.Helper()
	pol, err := policy.Parse([]byte(`{"version":1,"rules":[
		{"id":"slow","match":{"path_prefix":"/"},"action":"tarpit","tarpit":` + tarpitJSON + `}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	ips, _ := fingerprint.NewIPResolver(nil)
	up := &watchedTransport{}
	px, err := New(Config{
		Routes:       routesFor(t, pol, "http://upstream.internal"),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		Metrics:      NewMetrics(prometheus.NewRegistry()),
		Transport:    up,
	})
	if err != nil {
		t.Fatal(err)
	}
	return px, up
}

func TestTarpitReleasesUpstreamBeforeDrip(t *testing.T) {
	// 2000 bytes a second for one second is at most 2200 bytes.
	px, up := newHeldProxy(t, `{"delay_ms":0,"bytes_per_second":2000,"max_seconds":1}`)
	w := &firstWrite{ResponseRecorder: httptest.NewRecorder(), upstream: up}
	req := httptest.NewRequest(http.MethodGet, "/big", nil)
	px.ServeHTTP(w, req)

	if !w.released.Load() {
		t.Fatal("upstream body was still open when the drip started")
	}
	if n := up.read.Load(); n > 4096 {
		t.Fatalf("read %d bytes from the upstream for a client that can take about 2200", n)
	}
	if got := w.Body.Len(); got == 0 || got > 2200 {
		t.Fatalf("client got %d bytes", got)
	}
	if w.Header().Get("Content-Type") != "text/plain" || w.Code != http.StatusOK {
		t.Fatalf("headers not passed on: %d %v", w.Code, w.Header())
	}
}

func TestFastTarpitStreams(t *testing.T) {
	// 1 MB a second could send far more than is worth keeping in memory.
	px, up := newHeldProxy(t, `{"delay_ms":0,"bytes_per_second":1000000,"max_seconds":5}`)
	w := &firstWrite{ResponseRecorder: httptest.NewRecorder(), upstream: up}
	px.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/big", nil))

	if w.released.Load() {
		t.Fatal("a fast tarpit should stream from the upstream, not buffer")
	}
	if w.Body.Len() != 1<<20 {
		t.Fatalf("client got %d bytes", w.Body.Len())
	}
}

func TestIsUpgrade(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/ws", nil)
	if isUpgrade(r) {
		t.Fatal("plain request seen as upgrade")
	}
	r.Header.Set("Connection", "keep-alive, Upgrade")
	if !isUpgrade(r) {
		t.Fatal("upgrade not seen")
	}
}

// Streams must still reach the client as they are written, even though
// ordinary answers are no longer flushed after every write.
func TestStreamedResponsesAreNotBuffered(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, state.NewMemory(), true)
	h.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
	})
	front := httptest.NewServer(h.proxy)
	defer front.Close()
	defer close(release)

	req, _ := http.NewRequest(http.MethodGet, front.URL+"/events", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64)
	n, err := resp.Body.Read(buf)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "data: first") {
		t.Fatalf("first event did not arrive while the stream was open: %q %v", buf[:n], err)
	}
}
