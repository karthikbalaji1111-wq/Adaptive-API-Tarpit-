// Package sim drives realistic traffic at a protected API and reports how
// each kind of client was treated, from the client's own point of view.
//
// It plays several kinds of clients at once: people browsing, a scraper
// that admits what it is, a stealth crawler that looks like a browser, and
// a botnet that spreads a crawl over many addresses. Because the proxy
// never tells a client what it decided, the report measures what a client
// can actually observe: refusals, slow answers, and whether the data it
// got back was real. Real data is known by reading the catalog straight
// from the upstream before the run.
package sim

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kind is a type of simulated client.
type Kind string

// The kinds of client the simulator plays.
const (
	Human   Kind = "human"
	Scraper Kind = "scraper"
	Stealth Kind = "stealth"
	Botnet  Kind = "botnet"
)

// Kinds lists every kind in report order.
var Kinds = []Kind{Human, Scraper, Stealth, Botnet}

// Config describes one simulation run.
type Config struct {
	// Target is the proxy, for example http://localhost:8080.
	Target string
	// Truth is the upstream API itself, read once to learn the real data.
	Truth string
	// Host overrides the Host header, to pick a tenant.
	Host string

	Duration time.Duration
	Counts   map[Kind]int

	// BotnetSize is how many addresses the botnet spreads over. The
	// addresses travel in X-Forwarded-For, so the proxy must trust the
	// simulator's address as a load balancer for them to count.
	BotnetSize int

	// Seed makes runs repeatable.
	Seed uint64
}

// Product is the part of a catalog record the simulator checks.
type Product struct {
	ID    int64   `json:"id"`
	Price float64 `json:"price"`
	Stock int     `json:"stock"`
}

// Truth is the real catalog, by id.
type Truth map[int64]Product

// LoadTruth pages through the real catalog.
func LoadTruth(ctx context.Context, client *http.Client, base string) (Truth, error) {
	t := Truth{}
	for page := 1; page <= 1000; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/products?page=%d", base, page), nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("read truth: %w", err)
		}
		var body struct {
			Items []Product `json:"items"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read truth page %d: %w", page, err)
		}
		if len(body.Items) == 0 {
			break
		}
		for _, p := range body.Items {
			t[p.ID] = p
		}
	}
	if len(t) == 0 {
		return nil, fmt.Errorf("truth at %s has no products", base)
	}
	return t, nil
}

// Run plays every client until the duration is up and returns the report.
func Run(ctx context.Context, cfg Config, truth Truth) *Report {
	ctx, cancel := context.WithTimeout(ctx, cfg.Duration)
	defer cancel()

	rep := newReport()
	for k, n := range cfg.Counts {
		if s, ok := rep.Kinds[k]; ok {
			s.Clients = n
		}
	}
	ids := truth.ids()
	var wg sync.WaitGroup
	start := func(kind Kind, n int, fn func(context.Context, *agent)) {
		for i := range n {
			a := newAgent(cfg, kind, i, truth, rep)
			wg.Go(func() { fn(ctx, a) })
		}
	}
	start(Human, cfg.Counts[Human], func(ctx context.Context, a *agent) { a.browse(ctx, ids) })
	start(Scraper, cfg.Counts[Scraper], func(ctx context.Context, a *agent) { a.crawl(ctx, ids, 50*time.Millisecond, true) })
	start(Stealth, cfg.Counts[Stealth], func(ctx context.Context, a *agent) { a.crawl(ctx, ids, 250*time.Millisecond, false) })
	if n := cfg.Counts[Botnet]; n > 0 {
		// The botnet is one crawl split across many addresses, each of
		// which only sends a handful of requests.
		start(Botnet, n, func(ctx context.Context, a *agent) { a.swarm(ctx, ids, max(cfg.BotnetSize, 1)) })
	}
	wg.Wait()
	rep.finish()
	return rep
}

func (t Truth) ids() []int64 {
	out := make([]int64, 0, len(t))
	for id := range t {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// agent is one simulated client.
type agent struct {
	kind   Kind
	cfg    Config
	client *http.Client
	rng    *rand.Rand
	truth  Truth
	rep    *Report
	ua     string
	ip     string
}

var browserUAs = []string{
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15",
	"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0",
}

func newAgent(cfg Config, kind Kind, n int, truth Truth, rep *Report) *agent {
	rng := rand.New(rand.NewPCG(cfg.Seed, uint64(n)*31+uint64(len(kind)))) //nolint:gosec // simulated behaviour, not security
	a := &agent{
		kind:   kind,
		cfg:    cfg,
		client: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 4}},
		rng:    rng,
		truth:  truth,
		rep:    rep,
		ua:     browserUAs[rng.IntN(len(browserUAs))],
		ip:     randomIP(rng),
	}
	if kind == Scraper {
		a.ua = "python-requests/2.32.3"
	}
	return a
}

func randomIP(rng *rand.Rand) string {
	// 198.18.0.0/15 is set aside for benchmarks, so nothing real is named.
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], 0xC6120000+rng.Uint32N(1<<17))
	return netip.AddrFrom4(b).String()
}

// browse acts like a person: short sessions on a few pages, with a
// Referer and pauses to read.
func (a *agent) browse(ctx context.Context, ids []int64) {
	referer := ""
	for ctx.Err() == nil {
		var path string
		switch r := a.rng.Float64(); {
		case r < 0.2:
			path = fmt.Sprintf("/api/products?page=%d", 1+a.rng.IntN(5))
		case r < 0.3:
			path = "/api/search?q=" + []string{"laptop", "phone", "audio", "camera"}[a.rng.IntN(4)]
		default:
			path = fmt.Sprintf("/api/products/%d", ids[a.rng.IntN(len(ids))])
		}
		a.get(ctx, path, referer, true)
		referer = "https://shop.example" + path
		// Reading time: mostly a few seconds, sometimes much longer.
		sleep(ctx, time.Duration(500+a.rng.ExpFloat64()*2500)*time.Millisecond)
	}
}

// crawl walks every id in order at a steady pace. A declared scraper does
// not pretend; a stealth crawler sends browser headers.
func (a *agent) crawl(ctx context.Context, ids []int64, gap time.Duration, declared bool) {
	for ctx.Err() == nil {
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			if id%20 == 1 {
				a.get(ctx, fmt.Sprintf("/api/products?page=%d", id/20+1), "", !declared)
			}
			a.get(ctx, fmt.Sprintf("/api/products/%d", id), "", !declared)
			sleep(ctx, gap)
		}
	}
}

// swarm crawls from many addresses, a few requests from each, the way a
// residential proxy network rotates exits.
func (a *agent) swarm(ctx context.Context, ids []int64, size int) {
	pool := make([]string, size)
	for i := range pool {
		pool[i] = randomIP(a.rng)
	}
	i := a.rng.IntN(len(ids))
	for ctx.Err() == nil {
		a.ip = pool[a.rng.IntN(len(pool))]
		for range 3 + a.rng.IntN(5) {
			a.get(ctx, fmt.Sprintf("/api/products/%d", ids[i%len(ids)]), "", true)
			i++
			sleep(ctx, time.Duration(300+a.rng.IntN(700))*time.Millisecond)
		}
	}
}

func (a *agent) get(ctx context.Context, path, referer string, browserHeaders bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.Target+path, nil)
	if err != nil {
		return
	}
	if a.cfg.Host != "" {
		req.Host = a.cfg.Host
	}
	req.Header.Set("User-Agent", a.ua)
	req.Header.Set("X-Forwarded-For", a.ip)
	req.Header.Set("Accept", "application/json")
	if browserHeaders {
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		req.Header.Set("Sec-Fetch-Mode", "cors")
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}

	start := time.Now()
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			a.rep.record(a.kind, outcome{ip: a.ip, failed: true, latency: time.Since(start)})
		}
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if err != nil && ctx.Err() != nil {
		// The run ended mid answer; a tarpit that outlasted the run.
		a.rep.record(a.kind, outcome{ip: a.ip, status: resp.StatusCode, latency: time.Since(start), cutOff: true})
		return
	}
	o := outcome{ip: a.ip, status: resp.StatusCode, latency: time.Since(start)}
	if resp.StatusCode == http.StatusOK {
		o.records, o.fake, o.canaries = a.check(path, body)
	}
	a.rep.record(a.kind, o)
}

// check compares returned records with the real catalog. A record with
// a known id and a different price or stock is fake; a record with an id
// the catalog does not have is a planted canary.
func (a *agent) check(path string, body []byte) (records, fake, canaries int) {
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	var items []json.RawMessage
	if strings.HasPrefix(path, "/api/products?") || strings.HasPrefix(path, "/api/search") {
		if json.Unmarshal(body, &list) != nil {
			return 0, 0, 0
		}
		items = list.Items
	} else {
		items = []json.RawMessage{body}
	}
	for _, raw := range items {
		var p Product
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		records++
		real, ok := a.truth[p.ID]
		switch {
		case !ok:
			canaries++
		case real.Price != p.Price || real.Stock != p.Stock:
			fake++
		}
	}
	return records, fake, canaries
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
