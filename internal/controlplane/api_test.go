package controlplane

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

const (
	adminToken = "admin-token-0123456789"
	readToken  = "read-token-0123456789"
)

func newTestAPI(t *testing.T) (*API, *httptest.Server) {
	t.Helper()
	store := NewMemoryStore()
	initial, _ := store.Latest(context.Background())
	api, err := NewAPI(APIConfig{
		Store:       store,
		Broadcaster: NewBroadcaster(initial),
		AdminToken:  adminToken,
		ReadToken:   readToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	return api, srv
}

// reply is the part of a response the tests look at. The body is read and
// closed inside call, so tests never leak connections.
type reply struct {
	StatusCode int
	Header     http.Header
}

func call(t *testing.T, method, url, token, body string, hdr map[string]string) (*reply, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return &reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(data)
}

const validPolicy = `{"rules":[{"id":"bots","match":{"user_agent_regex":"curl"},"action":"block"}]}`

func TestAuth(t *testing.T) {
	_, srv := newTestAPI(t)

	if resp, _ := call(t, "GET", srv.URL+"/v1/policy", "", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	if resp, _ := call(t, "GET", srv.URL+"/v1/policy", "wrong-token-xxxxxxxx", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", resp.StatusCode)
	}
	if resp, _ := call(t, "GET", srv.URL+"/v1/policy", readToken, "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("read token: %d", resp.StatusCode)
	}
	if resp, _ := call(t, "GET", srv.URL+"/v1/policy", adminToken, "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("admin token on read: %d", resp.StatusCode)
	}
	if resp, _ := call(t, "PUT", srv.URL+"/v1/policy", readToken, validPolicy, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("read token must not publish: %d", resp.StatusCode)
	}
}

func TestPublishAndRead(t *testing.T) {
	_, srv := newTestAPI(t)

	resp, body := call(t, "PUT", srv.URL+"/v1/policy", adminToken, validPolicy, map[string]string{"X-Author": "karthik"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("publish: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("ETag") != `"1"` {
		t.Fatalf("etag = %q", resp.Header.Get("ETag"))
	}

	resp, body = call(t, "GET", srv.URL+"/v1/policy", readToken, "", nil)
	var p policy.Policy
	if err := json.Unmarshal([]byte(body), &p); err != nil || p.Version != 1 || len(p.Rules) != 1 {
		t.Fatalf("get: %d %s", resp.StatusCode, body)
	}

	_, body = call(t, "GET", srv.URL+"/v1/policy/history", readToken, "", nil)
	if !strings.Contains(body, `"author":"karthik"`) {
		t.Fatalf("history: %s", body)
	}

	if resp, _ := call(t, "GET", srv.URL+"/v1/policy/versions/1", readToken, "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("version 1: %d", resp.StatusCode)
	}
	if resp, _ := call(t, "GET", srv.URL+"/v1/policy/versions/9", readToken, "", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("version 9: %d", resp.StatusCode)
	}
}

func TestPublishRejectsInvalidPolicy(t *testing.T) {
	_, srv := newTestAPI(t)
	resp, body := call(t, "PUT", srv.URL+"/v1/policy", adminToken, `{"rules":[{"id":"x","action":"nope"}]}`, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "unknown action") {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}
	big := `{"rules":[],"x":"` + strings.Repeat("a", maxPolicyBytes) + `"}`
	if resp, _ := call(t, "PUT", srv.URL+"/v1/policy", adminToken, big, nil); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", resp.StatusCode)
	}
}

func TestPublishConflict(t *testing.T) {
	_, srv := newTestAPI(t)
	if resp, _ := call(t, "PUT", srv.URL+"/v1/policy", adminToken, validPolicy, map[string]string{"If-Match": `"0"`}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	// A second editor still thinks version 0 is current.
	if resp, _ := call(t, "PUT", srv.URL+"/v1/policy", adminToken, validPolicy, map[string]string{"If-Match": `"0"`}); resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("stale edit: %d", resp.StatusCode)
	}
}

func TestWatchWakesOnPublish(t *testing.T) {
	_, srv := newTestAPI(t)

	type result struct {
		code    int
		version int64
	}
	done := make(chan result, 1)
	go func() {
		resp, body := call(t, "GET", srv.URL+"/v1/policy/watch?after=0&timeout=5s", readToken, "", nil)
		var p policy.Policy
		_ = json.Unmarshal([]byte(body), &p)
		done <- result{resp.StatusCode, p.Version}
	}()

	time.Sleep(50 * time.Millisecond)
	if resp, _ := call(t, "PUT", srv.URL+"/v1/policy", adminToken, validPolicy, nil); resp.StatusCode != http.StatusCreated {
		t.Fatalf("publish: %d", resp.StatusCode)
	}

	select {
	case r := <-done:
		if r.code != http.StatusOK || r.version != 1 {
			t.Fatalf("watch got %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not wake up")
	}
}

func TestWatchTimesOut(t *testing.T) {
	_, srv := newTestAPI(t)
	start := time.Now()
	resp, _ := call(t, "GET", srv.URL+"/v1/policy/watch?after=0&timeout=100ms", readToken, "", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("got %d", resp.StatusCode)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("returned too early")
	}
}

func TestWatchValidatesInput(t *testing.T) {
	_, srv := newTestAPI(t)
	for _, q := range []string{"", "?after=-1", "?after=x", "?after=0&timeout=5m", "?after=0&timeout=nope"} {
		if resp, _ := call(t, "GET", srv.URL+"/v1/policy/watch"+q, readToken, "", nil); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: got %d", q, resp.StatusCode)
		}
	}
}

func TestNewAPIRejectsWeakTokens(t *testing.T) {
	bc := NewBroadcaster(&policy.Policy{})
	cases := []APIConfig{
		{Store: NewMemoryStore(), Broadcaster: bc, AdminToken: "short", ReadToken: readToken},
		{Store: NewMemoryStore(), Broadcaster: bc, AdminToken: adminToken, ReadToken: adminToken},
		{Broadcaster: bc, AdminToken: adminToken, ReadToken: readToken},
	}
	for i, c := range cases {
		if _, err := NewAPI(c); err == nil {
			t.Errorf("case %d: expected an error", i)
		}
	}
}

func TestBroadcasterIgnoresOldVersions(t *testing.T) {
	bc := NewBroadcaster(&policy.Policy{Version: 5})
	if bc.Offer(&policy.Policy{Version: 4}) || bc.Offer(&policy.Policy{Version: 5}) {
		t.Fatal("older or equal versions must be ignored")
	}
	if !bc.Offer(&policy.Policy{Version: 6}) || bc.Latest().Version != 6 {
		t.Fatal("newer version must be taken")
	}
}
