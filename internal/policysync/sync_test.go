package policysync

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

func engineAt(t *testing.T, version int64) *bundle.Runtime {
	t.Helper()
	rt, err := bundle.Compile(&bundle.Bundle{Version: version})
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestHolderNeverGoesBackwards(t *testing.T) {
	h := NewHolder(engineAt(t, 5))
	var changes atomic.Int32
	h.OnChange(func(*bundle.Runtime) { changes.Add(1) })

	if h.Swap(engineAt(t, 4)) || h.Swap(engineAt(t, 5)) {
		t.Fatal("old versions must be ignored")
	}
	if !h.Swap(engineAt(t, 6)) || h.Current().Version() != 6 {
		t.Fatal("new version must be installed")
	}
	if changes.Load() != 1 {
		t.Fatalf("OnChange ran %d times", changes.Load())
	}
}

func TestHolderConcurrentSwaps(t *testing.T) {
	h := NewHolder(engineAt(t, 0))
	var wg sync.WaitGroup
	for v := int64(1); v <= 50; v++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Swap(engineAt(t, v))
			_ = h.Current()
		}()
	}
	wg.Wait()
	if h.Current().Version() != 50 {
		t.Fatalf("ended at %d", h.Current().Version())
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	single := write("single.json", `{"version":2,"rules":[]}`)
	multi := write("bundle.json", `{"version":7,"tenants":[
		{"id":"shop","name":"Shop","hosts":["api.shop.example"],"upstream":"http://shop:8000","policy":{"rules":[]}}]}`)
	bad := write("bad.json", `{"rules":[{"id":"x"}]}`)
	typo := write("typo.json", `{"version":1,"tenants":[],"tenantz":[]}`)

	rt, err := LoadFile(single, "http://api:8000")
	if err != nil || rt.Version() != 2 {
		t.Fatalf("single policy: %v", err)
	}
	if r, ok := rt.Lookup("anything"); !ok || r.Upstream.Host != "api:8000" {
		t.Fatal("single policy should answer every host")
	}
	if _, err := LoadFile(single, ""); err == nil {
		t.Fatal("single policy without upstream should fail")
	}
	rt, err = LoadFile(multi, "")
	if err != nil || rt.Version() != 7 {
		t.Fatalf("bundle: %v", err)
	}
	if r, ok := rt.Lookup("api.shop.example"); !ok || r.TenantID != "shop" {
		t.Fatal("bundle tenant not found")
	}
	for _, p := range []string{bad, typo, filepath.Join(dir, "missing.json")} {
		if _, err := LoadFile(p, "http://api:8000"); err == nil {
			t.Errorf("%s should fail", filepath.Base(p))
		}
	}
}

// fakeControlPlane answers long polls from a scripted list of replies.
type fakeControlPlane struct {
	mu      sync.Mutex
	replies []func(w http.ResponseWriter)
	afters  []string
}

func (f *fakeControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer secret" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	f.afters = append(f.afters, r.URL.Query().Get("after"))
	var reply func(http.ResponseWriter)
	if len(f.replies) > 0 {
		reply, f.replies = f.replies[0], f.replies[1:]
	}
	f.mu.Unlock()

	if reply == nil {
		// Nothing scripted: behave like an idle long poll.
		select {
		case <-r.Context().Done():
		case <-time.After(200 * time.Millisecond):
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	reply(w)
}

func jsonReply(body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func statusReply(code int) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { w.WriteHeader(code) }
}

func TestClientAppliesUpdatesAndSurvivesErrors(t *testing.T) {
	cp := &fakeControlPlane{replies: []func(http.ResponseWriter){
		statusReply(http.StatusInternalServerError),
		jsonReply(`{"version":1,"tenants":[{"id":"bad"}]}`), // invalid, must be ignored
		jsonReply(`{"version":3,"tenants":[{"id":"shop","name":"Shop","hosts":["*"],"upstream":"http://shop:80","policy":{"rules":[{"id":"bots","action":"block"}]}}]}`),
	}}
	srv := httptest.NewServer(cp)
	defer srv.Close()

	h := NewHolder(engineAt(t, 0))
	c, err := NewClient(srv.URL, "secret", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.wait = 100 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go c.Run(ctx)

	for h.Current().Version() != 3 {
		select {
		case <-ctx.Done():
			t.Fatal("policy was never applied")
		case <-time.After(20 * time.Millisecond):
		}
	}

	// The next poll should ask for anything newer than 3.
	for {
		cp.mu.Lock()
		last := cp.afters[len(cp.afters)-1]
		cp.mu.Unlock()
		if last == "3" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("client did not continue polling from version 3")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestClientIsSyncedOnlyOnceTheControlPlaneAnswers(t *testing.T) {
	cp := &fakeControlPlane{replies: []func(http.ResponseWriter){
		statusReply(http.StatusBadGateway),
		statusReply(http.StatusBadGateway),
	}}
	srv := httptest.NewServer(cp)
	defer srv.Close()

	c, err := NewClient(srv.URL, "secret", NewHolder(engineAt(t, 0)), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.wait = 100 * time.Millisecond
	if c.Synced() {
		t.Fatal("synced before any poll")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go c.Run(ctx)

	// Two failures come first, with backoff between them, then an idle
	// answer that says the proxy is up to date.
	for !c.Synced() {
		select {
		case <-ctx.Done():
			t.Fatal("never synced")
		case <-time.After(20 * time.Millisecond):
		}
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if len(cp.afters) < 3 {
		t.Fatalf("synced after %d polls, want at least 3", len(cp.afters))
	}
}

// A proxy older than the control plane refuses a bundle with a field it
// does not know, keeps its last one, and says so.
func TestClientReportsRefusedBundles(t *testing.T) {
	cp := &fakeControlPlane{replies: []func(http.ResponseWriter){
		jsonReply(`{"version":2,"tenants":[{"id":"shop","name":"Shop","hosts":["*"],"upstream":"http://shop:80","policy":{"rules":[{"id":"bots","match":{"from_the_future":true},"action":"block"}]}}]}`),
		jsonReply(`{"version":3,"tenants":[{"id":"shop","name":"Shop","hosts":["*"],"upstream":"ftp://shop","policy":{}}]}`),
		statusReply(http.StatusBadGateway),
	}}
	srv := httptest.NewServer(cp)
	defer srv.Close()

	h := NewHolder(engineAt(t, 1))
	c, err := NewClient(srv.URL, "secret", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	var refused atomic.Int32
	c.OnRejected(func() { refused.Add(1) })

	for i := range 3 {
		if err := c.pollOnce(context.Background()); err == nil {
			t.Fatalf("poll %d: no error", i)
		}
	}
	// An unreachable control plane is not a refused bundle.
	if n := refused.Load(); n != 2 {
		t.Errorf("refused = %d, want 2", n)
	}
	if v := h.Current().Version(); v != 1 {
		t.Errorf("version = %d, want the old bundle's 1", v)
	}
}

// A bundle for many tenants is far bigger than any one policy.
func TestClientAcceptsLargeBundles(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"version":2,"tenants":[`)
	for i := 0; b.Len() < 3<<20; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":"tenant-%d","name":"Tenant %d","hosts":["shop%d.example.com"],"upstream":"http://shop:80","policy":{"rules":[{"id":"bots","action":"block"}]}}`, i, i, i)
	}
	b.WriteString(`]}`)

	cp := &fakeControlPlane{replies: []func(http.ResponseWriter){jsonReply(b.String())}}
	srv := httptest.NewServer(cp)
	defer srv.Close()

	h := NewHolder(engineAt(t, 1))
	c, err := NewClient(srv.URL, "secret", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.pollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := h.Current().Version(); v != 2 {
		t.Errorf("version = %d, want 2", v)
	}
}

// The control plane gzips bundles for clients that ask, and Go's client
// asks and unpacks on its own. This pins that, since a client that set
// its own Accept-Encoding would quietly lose it.
func TestClientTakesGzippedBundles(t *testing.T) {
	body := `{"version":2,"tenants":[{"id":"shop","name":"Shop","hosts":["*"],"upstream":"http://shop:80","policy":{}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			http.Error(w, "gzip not offered", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, body)
		_ = zw.Close()
	}))
	defer srv.Close()

	h := NewHolder(engineAt(t, 1))
	c, err := NewClient(srv.URL, "secret", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.pollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := h.Current().Version(); v != 2 {
		t.Errorf("version = %d, want 2", v)
	}
}

func TestNewClientRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "not a url", "/relative"} {
		if _, err := NewClient(u, "t", NewHolder(engineAt(t, 0)), nil); err == nil {
			t.Errorf("%q should be rejected", u)
		}
	}
}

// The sample policies shipped in the repo must always be valid.
func TestShippedPolicyIsValid(t *testing.T) {
	for _, f := range []string{"default.json", "web-app.json", "web-app-strict.json"} {
		if _, err := LoadFile("../../deploy/policies/"+f, "http://api:8000"); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

// The web app policy is the default plus the session check, and nothing
// else, so the two cannot drift apart.
func TestWebAppPolicyIsDefaultPlusSessions(t *testing.T) {
	read := func(name string) *policy.Policy {
		raw, err := os.ReadFile("../../deploy/policies/" + name)
		if err != nil {
			t.Fatal(err)
		}
		p, err := policy.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	def, web := read("default.json"), read("web-app.json")
	if web.Session == nil || def.Session != nil {
		t.Fatal("only web-app.json should turn the session check on")
	}
	var rest []policy.Rule
	for _, r := range web.Rules {
		if r.ID != "drops-session" {
			rest = append(rest, r)
		}
	}
	web.Session, web.Rules = nil, rest
	if !reflect.DeepEqual(def, web) {
		t.Fatal("web-app.json must be default.json plus the session block and the drops-session rule")
	}
}

func TestStrictPolicyIsWebAppPlusOneRule(t *testing.T) {
	read := func(name string) *policy.Policy {
		raw, err := os.ReadFile("../../deploy/policies/" + name)
		if err != nil {
			t.Fatal(err)
		}
		p, err := policy.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	web, strict := read("web-app.json"), read("web-app-strict.json")
	var rest []policy.Rule
	for _, r := range strict.Rules {
		if r.ID != "api-without-session" {
			rest = append(rest, r)
		}
	}
	strict.Rules = rest
	if !reflect.DeepEqual(web, strict) {
		t.Fatal("web-app-strict.json must be web-app.json plus the api-without-session rule")
	}
}
