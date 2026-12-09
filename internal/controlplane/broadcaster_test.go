package controlplane

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
)

func testBundle(version int64) *bundle.Bundle {
	return &bundle.Bundle{Version: version, Tenants: []bundle.Tenant{{
		ID: "shop", Name: "Shop", Hosts: []string{"shop.example"}, Upstream: "http://shop:8000",
	}}}
}

// Every proxy waking for a bundle gets the same encoding, made once.
func TestPublishedEncodesOnce(t *testing.T) {
	p := &Published{Bundle: testBundle(7)}
	var wg sync.WaitGroup
	raws := make([][]byte, 16)
	for i := range raws {
		wg.Go(func() {
			raw, _, err := p.Encoded()
			if err != nil {
				t.Error(err)
			}
			raws[i] = raw
		})
	}
	wg.Wait()
	for _, r := range raws[1:] {
		if &r[0] != &raws[0][0] {
			t.Fatal("the bundle was encoded more than once")
		}
	}

	raw, gz, _ := p.Encoded()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	unzipped, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(unzipped, raw) {
		t.Fatalf("gzipped copy differs: %v", err)
	}
	var back bundle.Bundle
	if err := json.Unmarshal(raw, &back); err != nil || back.Version != 7 || back.Tenants[0].ID != "shop" {
		t.Fatalf("decoded %+v, %v", back, err)
	}
}

func TestBroadcasterWakesWaiters(t *testing.T) {
	b := NewBroadcaster(testBundle(1))
	got := make(chan *Published, 1)
	go func() { got <- b.WaitNewer(context.Background(), 1) }()
	time.Sleep(20 * time.Millisecond)
	if b.Offer(testBundle(1)) {
		t.Fatal("accepted a bundle that is not newer")
	}
	if !b.Offer(testBundle(2)) {
		t.Fatal("refused a newer bundle")
	}
	select {
	case p := <-got:
		if p.Bundle.Version != 2 || p != b.Latest() {
			t.Fatalf("woke with version %d", p.Bundle.Version)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter never woke")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if p := b.WaitNewer(ctx, 2); p != nil {
		t.Fatal("returned a bundle that is not newer")
	}
}

func TestWriteBundleGzipsWhenAsked(t *testing.T) {
	a := &API{log: testLogger()}
	p := &Published{Bundle: testBundle(3)}
	raw, gz, _ := p.Encoded()
	for accept, want := range map[string][]byte{
		"":                    raw,
		"gzip":                gz,
		"br, GZIP;q=0.5":      gz,
		"gzip;q=0":            raw,
		"identity, gzip; q=0": raw,
		"x-gzip":              raw,
	} {
		r := httptest.NewRequest(http.MethodGet, "/v1/bundle", nil)
		if accept != "" {
			r.Header.Set("Accept-Encoding", accept)
		}
		w := httptest.NewRecorder()
		a.writeBundle(w, r, p)
		if !bytes.Equal(w.Body.Bytes(), want) {
			t.Errorf("Accept-Encoding %q: wrong body", accept)
		}
		gzipped := w.Header().Get("Content-Encoding") == "gzip"
		if gzipped != bytes.Equal(want, gz) {
			t.Errorf("Accept-Encoding %q: Content-Encoding %q", accept, w.Header().Get("Content-Encoding"))
		}
		if w.Header().Get("Content-Length") != strconv.Itoa(len(want)) || w.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("Accept-Encoding %q: headers %v", accept, w.Header())
		}
	}
}
