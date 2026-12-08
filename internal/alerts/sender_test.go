package alerts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testSender(allowPrivate bool) *Sender {
	return NewSender(SenderConfig{Timeout: 2 * time.Second, Attempts: 3, Backoff: time.Millisecond, AllowPrivate: allowPrivate})
}

func TestSendSignsAndDelivers(t *testing.T) {
	secret := []byte("whsec_abc")
	var got Message
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := Verify(secret, r.Header.Get(SignatureHeader), body, time.Now(), DefaultTolerance); err != nil {
			t.Errorf("signature: %v", err)
		}
		if r.Header.Get("Tarpit-Event") != "ping" || r.Header.Get("Tarpit-Delivery") != "d1" {
			t.Errorf("headers: %v", r.Header)
		}
		_ = json.Unmarshal(body, &got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	res := testSender(true).Send(context.Background(), Webhook{URL: srv.URL, Secret: secret}, Message{ID: "d1", Type: "ping", Tenant: "shop", Data: map[string]string{"hello": "world"}})
	if !res.OK() || res.Status != http.StatusNoContent || res.Attempts != 1 {
		t.Fatalf("result: %+v", res)
	}
	if got.Tenant != "shop" || got.Type != "ping" {
		t.Errorf("body: %+v", got)
	}
}

func TestSendAddsTheDashboardLink(t *testing.T) {
	var got Message
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	s := NewSender(SenderConfig{AllowPrivate: true, DashboardURL: "https://tarpit.example.com"})
	if res := s.Send(context.Background(), Webhook{URL: srv.URL}, Message{Type: EventPing, Tenant: "shop"}); !res.OK() {
		t.Fatalf("result: %+v", res)
	}
	if got.URL != "https://tarpit.example.com/t/shop/alerts" {
		t.Errorf("url = %q", got.URL)
	}
}

func TestSendSignsWithTheOldSecretToo(t *testing.T) {
	var header string
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Get(SignatureHeader)
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()

	h := Webhook{URL: srv.URL, Secret: []byte("whsec_new"), OldSecret: []byte("whsec_old")}
	if res := testSender(true).Send(context.Background(), h, Message{ID: "d1", Type: "ping"}); !res.OK() {
		t.Fatalf("result: %+v", res)
	}
	for _, s := range []string{"whsec_new", "whsec_old"} {
		if err := Verify([]byte(s), header, body, time.Now(), DefaultTolerance); err != nil {
			t.Errorf("a receiver with %s could not check it: %v", s, err)
		}
	}
}

func TestSendRetriesServerErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	res := testSender(true).Send(context.Background(), Webhook{URL: srv.URL, Secret: []byte("s")}, Message{Type: "ping"})
	if !res.OK() || res.Attempts != 3 {
		t.Fatalf("result: %+v", res)
	}
}

func TestSendDoesNotRetryClientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()

	res := testSender(true).Send(context.Background(), Webhook{URL: srv.URL, Secret: []byte("s")}, Message{Type: "ping"})
	if res.OK() || res.Status != http.StatusGone || calls.Load() != 1 {
		t.Fatalf("result: %+v after %d calls", res, calls.Load())
	}
}

func TestSendDoesNotFollowRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()

	res := testSender(true).Send(context.Background(), Webhook{URL: srv.URL, Secret: []byte("s")}, Message{Type: "ping"})
	if res.OK() || res.Status != http.StatusFound || res.Attempts != 1 {
		t.Fatalf("result: %+v", res)
	}
}

func TestSendBlocksPrivateAddresses(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
	}))
	defer srv.Close()

	res := testSender(false).Send(context.Background(), Webhook{URL: srv.URL, Secret: []byte("s")}, Message{Type: "ping"})
	if res.OK() || res.Attempts != 1 || !strings.Contains(res.Err, "not allowed") {
		t.Fatalf("result: %+v", res)
	}
	if calls.Load() != 0 {
		t.Error("the private server was reached")
	}
}

func TestSendStopsWhenContextEnds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	s := NewSender(SenderConfig{Attempts: 5, Backoff: time.Hour, AllowPrivate: true})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	res := s.Send(ctx, Webhook{URL: srv.URL, Secret: []byte("s")}, Message{Type: "ping"})
	if res.OK() || res.Attempts != 1 || res.Took > 5*time.Second {
		t.Fatalf("result: %+v", res)
	}
}

func TestPublic(t *testing.T) {
	cases := map[string]bool{
		"8.8.8.8":         true,
		"2606:4700::1111": true,
		"127.0.0.1":       false,
		"10.1.2.3":        false,
		"172.16.0.1":      false,
		"192.168.1.1":     false,
		"169.254.169.254": false,
		"100.64.0.1":      false,
		"0.0.0.0":         false,
		"::1":             false,
		"fd00::1":         false,
		"fe80::1":         false,
		"::ffff:10.0.0.1": false,
		"224.0.0.1":       false,
	}
	for s, want := range cases {
		if got := public(netip.MustParseAddr(s)); got != want {
			t.Errorf("%s: got %v, want %v", s, got, want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	good := []string{"https://hooks.example.com/tarpit", "https://example.com:8443/a?b=c"}
	for _, u := range good {
		if err := CheckURL(u, false); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{"http://example.com", "ftp://example.com", "https://", "https://u:p@example.com", "https://example.com/#x", "not a url", "https://" + strings.Repeat("a", 2100)}
	for _, u := range bad {
		if err := CheckURL(u, false); err == nil {
			t.Errorf("%s: accepted", u)
		}
	}
	if err := CheckURL("http://localhost:9000/hook", true); err != nil {
		t.Errorf("insecure allowed: %v", err)
	}
}
