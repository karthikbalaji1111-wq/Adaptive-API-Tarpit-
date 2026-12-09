package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/pow"
)

// catalogServer serves a small catalog. When lie is true it plays a
// deceiving proxy for anything that is not a browser: it doubles prices
// and adds a planted record to lists.
func catalogServer(t *testing.T, lie bool) *httptest.Server {
	t.Helper()
	items := make([]Product, 40)
	for i := range items {
		items[i] = Product{ID: int64(i + 1), Price: float64(10 + i), Stock: i}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake := lie && strings.HasPrefix(r.UserAgent(), "python")
		if lie && r.Header.Get("Sec-Fetch-Mode") == "" && !fake {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		mangle := func(p Product) Product {
			if fake {
				p.Price *= 2
			}
			return p
		}
		w.Header().Set("Content-Type", "application/json")
		if id, ok := strings.CutPrefix(r.URL.Path, "/api/products/"); ok {
			n, _ := strconv.Atoi(id)
			if n < 1 || n > len(items) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(mangle(items[n-1]))
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		var out []Product
		for i := (page - 1) * 20; i < min(page*20, len(items)); i++ {
			out = append(out, mangle(items[i]))
		}
		if fake && len(out) > 0 {
			out = append(out, Product{ID: 900000001, Price: 1})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": out})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLoadTruth(t *testing.T) {
	srv := catalogServer(t, false)
	truth, err := LoadTruth(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(truth) != 40 || truth[7].Price != 16 {
		t.Fatalf("truth = %d items, item 7 = %+v", len(truth), truth[7])
	}
}

func TestLoadTruthReadsALargeCatalog(t *testing.T) {
	const n = 25_000
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var out []Product
		for i := (page-1)*20 + 1; i <= min(page*20, n); i++ {
			out = append(out, Product{ID: int64(i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": out})
	}))
	t.Cleanup(srv.Close)
	truth, err := LoadTruth(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(truth) != n {
		t.Fatalf("read %d of %d products", len(truth), n)
	}
}

func TestPeopleFavourPopularItems(t *testing.T) {
	pick := newPopularPicker(rand.New(rand.NewPCG(1, 2)), 20_000)
	const draws = 20_000
	top, seen := 0, map[int]bool{}
	for range draws {
		r := pick()
		if r < 0 || r >= 20_000 {
			t.Fatalf("rank %d out of range", r)
		}
		if r < 100 {
			top++
		}
		seen[r] = true
	}
	// Under a Zipf law the top 100 of 20,000 items take about half the
	// views, yet the long tail still gets thousands of distinct visits.
	if share := float64(top) / draws; share < 0.4 || share > 0.7 {
		t.Fatalf("top 100 items got %.0f%% of views", share*100)
	}
	if len(seen) < 2_000 {
		t.Fatalf("only %d distinct items opened", len(seen))
	}
}

func TestPopularityIsSharedAndStable(t *testing.T) {
	ids := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	a, b := byPopularity(ids, 7), byPopularity(ids, 7)
	if !slices.Equal(a, b) {
		t.Fatal("the same seed gave two rankings")
	}
	if slices.Equal(a, ids) {
		t.Fatal("ranking is just id order, which would look like a crawl")
	}
	if !slices.Equal(ids, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
		t.Fatal("ranking changed the caller's slice")
	}
}

func TestRunSeesWhatEachKindGot(t *testing.T) {
	truthSrv := catalogServer(t, false)
	proxy := catalogServer(t, true)
	truth, err := LoadTruth(context.Background(), truthSrv.Client(), truthSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Target:     proxy.URL,
		Duration:   1500 * time.Millisecond,
		Counts:     map[Kind]int{Human: 2, Scraper: 1, Stealth: 1},
		BotnetSize: 4,
		Seed:       1,
	}
	rep := Run(context.Background(), cfg, truth)

	scr := rep.Kinds[Scraper]
	if scr.Requests == 0 || scr.FakeShare() < 0.9 || scr.Canaries == 0 {
		t.Fatalf("scraper = %+v, fake share %.2f", scr, scr.FakeShare())
	}
	// Stealth sends browser headers here, so this fake proxy lets it by.
	if st := rep.Kinds[Stealth]; st.Requests == 0 || st.FakeShare() != 0 || st.Refused() != 0 {
		t.Fatalf("stealth = %+v", st)
	}
	if h := rep.Kinds[Human]; h.Requests == 0 || h.FakeShare() != 0 || h.Refused() != 0 {
		t.Fatalf("human = %+v", h)
	}

	var buf bytes.Buffer
	rep.Write(&buf)
	out := buf.String()
	if !strings.Contains(out, "scraper") || strings.Contains(out, "botnet") {
		t.Fatalf("report:\n%s", out)
	}
}

func TestLoad(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-For") == "" {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	res, err := Load(context.Background(), LoadConfig{URL: srv.URL, Concurrency: 4, Duration: 300 * time.Millisecond, Warmup: 50 * time.Millisecond, Clients: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requests == 0 || res.Status[200] != res.Requests || res.P50 <= 0 || res.P99 < res.P50 {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(res.String(), "req/s") {
		t.Fatal(res.String())
	}
}

func TestReportSurvivesJSON(t *testing.T) {
	rep := newReport()
	rep.Kinds[Human].Clients = 1
	rep.record(Human, outcome{status: 200, latency: time.Millisecond, records: 1})
	rep.record(Human, outcome{status: 429, latency: 3 * time.Second})
	rep.finish()

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(rep); err != nil {
		t.Fatal(err)
	}
	got, err := ReadReport(&buf)
	if err != nil {
		t.Fatal(err)
	}
	h := got.Kinds[Human]
	if h.Requests != 2 || h.Refused() != 0.5 || h.Slowed() != 0.5 {
		t.Fatalf("after a round trip: requests %d refused %v slowed %v", h.Requests, h.Refused(), h.Slowed())
	}
	var text bytes.Buffer
	got.Write(&text)
	if !strings.Contains(text.String(), "50.0%") {
		t.Fatalf("text report = %q", text.String())
	}
}

func TestJudgeCountsFlaggedAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/v1/tenants/demo/analytics/clients" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`[
			{"ip":"198.18.0.1","peak_risk":90},
			{"ip":"198.18.0.2","peak_risk":10},
			{"ip":"198.18.0.2","peak_risk":60},
			{"ip":"198.18.0.3","peak_risk":20},
			{"ip":"198.18.0.9","risk_score":80,"peak_risk":0}
		]`))
	}))
	defer srv.Close()

	rep := newReport()
	for _, ip := range []string{"198.18.0.1", "198.18.0.2", "198.18.0.9"} {
		rep.record(Botnet, outcome{ip: ip, status: 200})
	}
	rep.record(Human, outcome{ip: "198.18.0.3", status: 200})
	rep.finish()

	cfg := JudgeConfig{Control: srv.URL, Token: "tok", Tenant: "demo", Threshold: 50}
	if err := Judge(context.Background(), srv.Client(), cfg, rep); err != nil {
		t.Fatal(err)
	}
	// .9 was scored as a bot after its last request, which still counts.
	if b := rep.Kinds[Botnet]; b.Addresses != 3 || b.Flagged != 3 {
		t.Fatalf("botnet = %d of %d flagged, want 3 of 3", b.Flagged, b.Addresses)
	}
	if h := rep.Kinds[Human]; h.Flagged != 0 {
		t.Fatalf("human flagged = %d", h.Flagged)
	}
	rep.Kinds[Botnet].Clients = 1
	var buf bytes.Buffer
	rep.Write(&buf)
	if !strings.Contains(buf.String(), "3 of 3") {
		t.Fatalf("report:\n%s", buf.String())
	}

	cfg.Token = "wrong"
	if err := Judge(context.Background(), srv.Client(), cfg, rep); err == nil {
		t.Fatal("a refused read should fail")
	}
}

func TestClientsNeverShareAnAddress(t *testing.T) {
	seen := map[string]Kind{}
	for _, kind := range Kinds {
		for n := range 50 {
			a := newAgent(Config{Seed: 1}, kind, n, nil, newReport())
			if other, dup := seen[a.ip]; dup {
				t.Fatalf("%s %d has the same address as a %s", kind, n, other)
			}
			seen[a.ip] = kind
		}
	}
}

func TestBrowsersSendCookiesBack(t *testing.T) {
	truthSrv := catalogServer(t, false)
	truth, err := LoadTruth(context.Background(), truthSrv.Client(), truthSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	returned := map[string]int{} // user agent family -> requests that carried the cookie
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		family := "bot"
		if r.Header.Get("Referer") != "" || strings.Contains(r.UserAgent(), "Firefox") {
			family = "person"
		}
		if c, err := r.Cookie("s"); err == nil && c.Value == "1" {
			mu.Lock()
			returned[family]++
			mu.Unlock()
		} else {
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1", Secure: true})
		}
		_, _ = w.Write([]byte(`{"id":1,"price":10,"stock":0}`))
	}))
	defer srv.Close()

	Run(context.Background(), Config{
		Target: srv.URL, Duration: 1500 * time.Millisecond, Seed: 3,
		Counts: map[Kind]int{Human: 3, Scraper: 1},
	}, truth)
	mu.Lock()
	defer mu.Unlock()
	// People send the cookie back, even a Secure one over plain HTTP,
	// since the simulator plays the HTTPS edge; the scraper never does.
	if returned["person"] == 0 {
		t.Fatalf("people never sent the cookie back: %v", returned)
	}
	for _, k := range []Kind{Scraper, Botnet, Stealth, Agent} {
		if keepsCookies(k) {
			t.Fatalf("%s should not keep cookies", k)
		}
	}
}

func TestImpersonatorKeepsOneJarPerAddress(t *testing.T) {
	a := newAgent(Config{}, Impersonator, 0, nil, newReport())
	a.ip = "198.18.1.1"
	a.jar()["s"] = "one"
	a.ip = "198.18.1.2"
	if len(a.jar()) != 0 {
		t.Fatal("a new address should start with an empty jar")
	}
	a.ip = "198.18.1.1"
	if a.jar()["s"] != "one" {
		t.Fatal("an address should keep its own cookies")
	}
	if newAgent(Config{}, Scraper, 0, nil, newReport()).jar() != nil {
		t.Fatal("a scraper keeps no cookies")
	}
}

func TestBrowsersEarnSessionsWhenThePageHasTheScript(t *testing.T) {
	const challenge = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA.BBBBBBBBBBBBBBBBBBBBBB"
	var mu sync.Mutex
	redeemed := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case sessionPrefix + "challenge":
			_, _ = w.Write([]byte(`{"challenge":"` + challenge + `","bits":12}`))
		case sessionPrefix + "session":
			var sol struct{ Challenge, Nonce string }
			if json.NewDecoder(r.Body).Decode(&sol) != nil || pow.LeadingZeroBits(sol.Challenge, sol.Nonce) < 12 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mu.Lock()
			redeemed[r.Header.Get("X-Forwarded-For")] = true
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1"})
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		kind   Kind
		script bool
		want   bool
	}{
		{Human, true, true},
		{Headless, true, true},
		{Human, false, false},
		{Impersonator, true, false},
		{Scraper, true, false},
	} {
		mu.Lock()
		clear(redeemed)
		mu.Unlock()
		a := newAgent(Config{Target: srv.URL, SessionScript: tc.script}, tc.kind, 0, nil, newReport())
		a.earnSession(context.Background())
		mu.Lock()
		got := redeemed[a.ip]
		mu.Unlock()
		if got != tc.want || (a.jar() != nil && (a.jar()["s"] == "1") != tc.want) {
			t.Fatalf("%s with script %v: redeemed %v, want %v", tc.kind, tc.script, got, tc.want)
		}
	}
}
