package policysync

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

func engineAt(t *testing.T, version int64) *policy.Engine {
	t.Helper()
	e, err := policy.Compile(&policy.Policy{Version: version})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestHolderNeverGoesBackwards(t *testing.T) {
	h := NewHolder(engineAt(t, 5))
	var changes atomic.Int32
	h.OnChange(func(*policy.Engine) { changes.Add(1) })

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
	good := filepath.Join(dir, "good.json")
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(good, []byte(`{"version":2,"rules":[]}`), 0o600)
	_ = os.WriteFile(bad, []byte(`{"rules":[{"id":"x"}]}`), 0o600)

	if e, err := LoadFile(good); err != nil || e.Version() != 2 {
		t.Fatalf("good file: %v", err)
	}
	if _, err := LoadFile(bad); err == nil {
		t.Fatal("bad file should fail")
	}
	if _, err := LoadFile(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing file should fail")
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
		jsonReply(`{"version":1,"rules":[{"id":"x","action":"explode"}]}`), // invalid, must be ignored
		jsonReply(`{"version":3,"rules":[{"id":"bots","action":"block"}]}`),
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

func TestNewClientRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "not a url", "/relative"} {
		if _, err := NewClient(u, "t", NewHolder(engineAt(t, 0)), nil); err == nil {
			t.Errorf("%q should be rejected", u)
		}
	}
}

// The sample policy shipped in the repo must always be valid.
func TestShippedPolicyIsValid(t *testing.T) {
	if _, err := LoadFile("../../deploy/policies/default.json"); err != nil {
		t.Fatal(err)
	}
}
