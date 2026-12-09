package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
)

func TestCanaryCandidates(t *testing.T) {
	cases := []struct {
		path, query string
		want        []string
	}{
		{"/products/123456789", "", []string{"123456789"}},
		{"/products/42", "", nil},
		{"/users/3f2504e0-4f89-41d3-9f0c-0305e82c3301", "", nil}, // variant is not "a"
		{"/users/3f2504e0-4f89-41d3-a90c-0305e82c3301", "", []string{"3f2504e0-4f89-41d3-a90c-0305e82c3301"}},
		{"/a/deadbeef/b/123456789/c/abcdef0123/d/feedface", "", []string{"deadbeef", "123456789", "abcdef0123"}},
		{"/search", "", nil},
		{"/products/123456789;jsessionid=1", "", []string{"123456789"}},
		{"/product", "id=123456789", []string{"123456789"}},
		{"/product", "id=%31%32%33%34%35%36%37%38%39", []string{"123456789"}},
		{"/product", "q=shoes&page=2&id=deadbeef", []string{"deadbeef"}},
		{"/product", "123456789&id&id=%zz", nil},
		{"/products", "ids=42,deadbeef,7", []string{"deadbeef"}},
		{"/products", "ids=123456789%2Cdeadbeef", []string{"123456789", "deadbeef"}},
		{"/products/123456789", "id=deadbeef", []string{"123456789", "deadbeef"}},
		{"/a/deadbeef/b/123456789/c/abcdef0123", "id=feedface", []string{"deadbeef", "123456789", "abcdef0123"}},
	}
	for _, c := range cases {
		if got := canaryCandidates(c.path, c.query); !slices.Equal(got, c.want) {
			t.Errorf("%s?%s: got %v, want %v", c.path, c.query, got, c.want)
		}
	}
}

// A crawler reads a fake list, then asks for each record in it by id. The
// canary record exists only in what it was served, so asking for it gives
// the crawler away, even from a fresh address.
func TestRequestingACanaryIsCaught(t *testing.T) {
	p, err := policy.Parse([]byte(`{"version": 1, "rules": [
		{"id": "canary", "match": {"follows_canary": true}, "action": "block"},
		{"id": "fake", "match": {"path_prefix": "/fake"}, "action": "deceive"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(catalogUpstreamAny))
	defer upstream.Close()

	reg := deception.NewMemoryRegistry()
	store := state.NewMemory()
	store.CheckCanaries(func(tok string) bool {
		_, err := reg.Lookup(context.Background(), tok)
		return err == nil
	})
	mut, _ := deception.NewMutator([]byte("0123456789abcdef0123456789abcdef"))
	sink := &eventCollector{}
	metrics := NewMetrics(prometheus.NewRegistry())
	ips, _ := fingerprint.NewIPResolver(nil)
	px, err := New(Config{
		Routes:       routesFor(t, p, upstream.URL),
		Store:        store,
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		Deceiver:     mut,
		Canaries:     reg,
		Metrics:      metrics,
		Events:       sink,
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := serve(px, "/fake/products")
	var page struct {
		Items []struct {
			ID json.Number `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	// The canary is the one record the real catalog does not have.
	canary := ""
	for _, it := range page.Items {
		if id := it.ID.String(); id != "1" && id != "2" && id != "3" {
			canary = id
		}
	}
	if canary == "" {
		t.Fatalf("the fake list has no canary: %s", rec.Body.String())
	}

	// A real id goes through; the canary's id is refused.
	if rec := serveFrom(px, "/products/123456780", "198.51.100.77:1"); rec.Code != http.StatusOK {
		t.Fatalf("a real id was refused: %d", rec.Code)
	}
	if rec := serveFrom(px, "/products/"+canary, "198.51.100.77:1"); rec.Code != http.StatusForbidden {
		t.Fatalf("the canary id got %d, want 403", rec.Code)
	}
	if n := testutil.ToFloat64(metrics.canaryHits); n != 1 {
		t.Errorf("canary hits = %v", n)
	}
	sink.mu.Lock()
	last := sink.got[len(sink.got)-1]
	sink.mu.Unlock()
	if last.ClientFlags&uint16(fingerprint.FlagFollowsCanary) == 0 || last.Rule != "canary" {
		t.Errorf("event = %+v", last)
	}

	// Having followed a canary, the client stays caught on ordinary ids,
	// but only the canary request counts as a canary hit.
	if rec := serveFrom(px, "/products/123456780", "198.51.100.77:1"); rec.Code != http.StatusForbidden {
		t.Fatalf("a real id after the canary got %d, want 403", rec.Code)
	}
	if n := testutil.ToFloat64(metrics.canaryHits); n != 1 {
		t.Errorf("canary hits after a follow-up = %v", n)
	}
	if n := testutil.ToFloat64(metrics.canaryMarked); n != 1 {
		t.Errorf("marked requests = %v, want 1", n)
	}
	sink.mu.Lock()
	last = sink.got[len(sink.got)-1]
	sink.mu.Unlock()
	if last.ClientFlags&uint16(fingerprint.FlagFollowsCanary) != 0 || last.Rule != "canary" {
		t.Errorf("follow-up event = %+v", last)
	}
	// Another client is not affected.
	if rec := serveFrom(px, "/products/123456780", "198.51.100.78:1"); rec.Code != http.StatusOK {
		t.Fatalf("an unrelated client got %d", rec.Code)
	}
	// The same id in a query string gives a crawler away too.
	if rec := serveFrom(px, "/product?id="+canary, "198.51.100.79:1"); rec.Code != http.StatusForbidden {
		t.Fatalf("the canary id in a query got %d, want 403", rec.Code)
	}
	if n := testutil.ToFloat64(metrics.canaryHits); n != 2 {
		t.Errorf("canary hits after a query = %v, want 2", n)
	}
}

func catalogUpstreamAny(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(catalogJSON))
}

func serveFrom(px http.Handler, path, remote string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = remote
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	px.ServeHTTP(rec, req)
	return rec
}

// FuzzCanaryCandidates checks that any path and query give at most maxCanaryChecks
// candidates, each one a single segment shaped like a canary.
func FuzzCanaryCandidates(f *testing.F) {
	f.Add("/api/products/734218650")
	f.Add("/a/deadbeef/deadbeef/deadbeef/deadbeef")
	f.Add("//3f2b9c1e-7d4a-4b2c-a1d3-9e8f7a6b5c4d/")
	f.Add("/item?id=%31%32%33%34%35%36%37%38%39&x=deadbeef")
	f.Fuzz(func(t *testing.T, target string) {
		path, query, _ := strings.Cut(target, "?")
		got := canaryCandidates(path, query)
		if len(got) > maxCanaryChecks {
			t.Fatalf("%d candidates for %q", len(got), target)
		}
		for _, c := range got {
			if strings.Contains(c, "/") || !deception.LooksLikeCanary(c) {
				t.Fatalf("bad candidate %q from %q", c, target)
			}
		}
	})
}
