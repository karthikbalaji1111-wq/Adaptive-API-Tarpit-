// Package sim drives realistic traffic at a protected API and reports how
// each kind of client was treated, from the client's own point of view.
//
// It plays several kinds of clients at once: people browsing, a scraper
// that admits what it is, a stealth crawler that looks like a browser, a
// botnet that spreads a crawl over many addresses, a headless browser, a
// TLS impersonator that copies Chrome exactly, and an AI agent fetching
// pages for a language model. Because the proxy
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
	Human        Kind = "human"
	Scraper      Kind = "scraper"
	Stealth      Kind = "stealth"
	Botnet       Kind = "botnet"
	Headless     Kind = "headless"
	Impersonator Kind = "impersonator"
	Agent        Kind = "agent"
)

// Kinds lists every kind in report order.
var Kinds = []Kind{Human, Scraper, Stealth, Botnet, Headless, Impersonator, Agent}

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

	// JA4Header, when set, is the header each client's TLS fingerprint is
	// sent in, the way a TLS-terminating edge passes it on. Every request
	// also says it arrived over HTTPS, as it would behind such an edge.
	JA4Header string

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
	start(Scraper, cfg.Counts[Scraper], func(ctx context.Context, a *agent) { a.crawl(ctx, ids, 50*time.Millisecond) })
	start(Stealth, cfg.Counts[Stealth], func(ctx context.Context, a *agent) { a.crawl(ctx, ids, 250*time.Millisecond) })
	if n := cfg.Counts[Botnet]; n > 0 {
		// The botnet is one crawl split across many addresses, each of
		// which only sends a handful of requests.
		start(Botnet, n, func(ctx context.Context, a *agent) { a.swarm(ctx, ids, max(cfg.BotnetSize, 1)) })
	}
	start(Headless, cfg.Counts[Headless], func(ctx context.Context, a *agent) { a.click(ctx, ids) })
	start(Impersonator, cfg.Counts[Impersonator], func(ctx context.Context, a *agent) { a.scatter(ctx, ids, max(cfg.BotnetSize, 1)) })
	start(Agent, cfg.Counts[Agent], func(ctx context.Context, a *agent) { a.fetchForModel(ctx, ids) })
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
	prof   profile
	ip     string

	// cookies holds what the server set, for clients that keep cookies.
	// It sends every cookie back, Secure ones too, because the simulator
	// plays the HTTPS edge as well.
	cookies map[string]string
}

// keepsCookies says which kinds send cookies back as a browser does.
// People and headless Chrome are real browsers. The other bots send each
// request on its own, as curl_cffi, requests and Go do unless told to
// keep a session.
func keepsCookies(kind Kind) bool {
	return kind == Human || kind == Headless
}

func newAgent(cfg Config, kind Kind, n int, truth Truth, rep *Report) *agent {
	// Each client gets its own random stream. Keying it by the length of
	// the kind's name once gave scrapers and stealth crawlers the same
	// seed, and so the same address, which blurred who was flagged.
	stream := uint64(kindIndex(kind)+1)<<32 | uint64(n) //nolint:gosec // n is a small client number
	rng := rand.New(rand.NewPCG(cfg.Seed, stream))      //nolint:gosec // simulated behaviour, not security
	a := &agent{
		kind:   kind,
		cfg:    cfg,
		client: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 4}},
		rng:    rng,
		truth:  truth,
		rep:    rep,
		ip:     ownIP(kind, n),
	}
	a.prof = profileFor(kind, rng)
	if keepsCookies(kind) {
		a.cookies = map[string]string{}
	}
	return a
}

// Addresses come from 198.18.0.0/15, which is set aside for benchmarks,
// so nothing real is named. Each kind gets its own block of 8192, so two
// kinds never share an address and a flagged address always belongs to
// one kind. A client's own address is its number in the block; rotating
// pools draw from the top half.
const kindBlock = 8192

func ownIP(kind Kind, n int) string {
	return blockIP(kind, uint32(n)%(kindBlock/2)) //nolint:gosec // n is a small client number
}

func poolIP(kind Kind, rng *rand.Rand) string {
	return blockIP(kind, kindBlock/2+rng.Uint32N(kindBlock/2))
}

func blockIP(kind Kind, offset uint32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], 0xC6120000+kindIndex(kind)*kindBlock+offset)
	return netip.AddrFrom4(b).String()
}

// kindIndex is the kind's place in Kinds.
func kindIndex(kind Kind) uint32 {
	for i, k := range Kinds {
		if k == kind {
			return uint32(i)
		}
	}
	return uint32(len(Kinds)) //nolint:gosec // Kinds has a handful of entries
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
		a.get(ctx, path, referer)
		referer = "https://shop.example" + path
		// Reading time: mostly a few seconds, sometimes much longer.
		sleep(ctx, time.Duration(500+a.rng.ExpFloat64()*2500)*time.Millisecond)
	}
}

// crawl walks every id in order at a steady pace.
func (a *agent) crawl(ctx context.Context, ids []int64, gap time.Duration) {
	for ctx.Err() == nil {
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			if id%20 == 1 {
				a.get(ctx, fmt.Sprintf("/api/products?page=%d", id/20+1), "")
			}
			a.get(ctx, fmt.Sprintf("/api/products/%d", id), "")
			sleep(ctx, gap)
		}
	}
}

// swarm crawls from many addresses, a few requests from each, the way a
// residential proxy network rotates exits.
func (a *agent) swarm(ctx context.Context, ids []int64, size int) {
	pool := make([]string, size)
	for i := range pool {
		pool[i] = poolIP(a.kind, a.rng)
	}
	i := a.rng.IntN(len(ids))
	for ctx.Err() == nil {
		a.ip = pool[a.rng.IntN(len(pool))]
		for range 3 + a.rng.IntN(5) {
			a.get(ctx, fmt.Sprintf("/api/products/%d", ids[i%len(ids)]), "")
			i++
			sleep(ctx, time.Duration(300+a.rng.IntN(700))*time.Millisecond)
		}
	}
}

// click acts like a headless browser driven page by page: it opens a list
// page, then each product on it in a random order, with the list page as
// Referer, the way a script clicking through links would.
func (a *agent) click(ctx context.Context, ids []int64) {
	const perPage = 20
	pages := (len(ids) + perPage - 1) / perPage
	for ctx.Err() == nil {
		for _, p := range a.rng.Perm(pages) {
			if ctx.Err() != nil {
				return
			}
			list := fmt.Sprintf("/api/products?page=%d", p+1)
			a.get(ctx, list, "")
			onPage := ids[p*perPage : min((p+1)*perPage, len(ids))]
			for _, j := range a.rng.Perm(len(onPage)) {
				if ctx.Err() != nil {
					return
				}
				sleep(ctx, time.Duration(400+a.rng.IntN(800))*time.Millisecond)
				a.get(ctx, fmt.Sprintf("/api/products/%d", onPage[j]), "https://shop.example"+list)
			}
		}
	}
}

// scatter crawls in a random order from a rotating pool of addresses,
// a few requests from each. With a perfect browser disguise and no order
// to the ids, there is very little left for per-client features to see.
func (a *agent) scatter(ctx context.Context, ids []int64, size int) {
	pool := make([]string, size)
	for i := range pool {
		pool[i] = poolIP(a.kind, a.rng)
	}
	order := a.rng.Perm(len(ids))
	i := 0
	for ctx.Err() == nil {
		a.ip = pool[a.rng.IntN(len(pool))]
		for range 2 + a.rng.IntN(5) {
			a.get(ctx, fmt.Sprintf("/api/products/%d", ids[order[i%len(order)]]), "")
			i++
			sleep(ctx, time.Duration(300+a.rng.IntN(1200))*time.Millisecond)
		}
	}
}

// fetchForModel acts like an AI agent gathering pages to answer a
// question: list pages, searches and products in no particular order,
// faster than a person reads, from one cloud address.
func (a *agent) fetchForModel(ctx context.Context, ids []int64) {
	for ctx.Err() == nil {
		var path string
		switch r := a.rng.Float64(); {
		case r < 0.25:
			path = fmt.Sprintf("/api/products?page=%d", 1+a.rng.IntN(max(len(ids)/20, 1)))
		case r < 0.35:
			path = "/api/search?q=" + []string{"laptop", "phone", "audio", "camera", "best", "cheap"}[a.rng.IntN(6)]
		default:
			path = fmt.Sprintf("/api/products/%d", ids[a.rng.IntN(len(ids))])
		}
		a.get(ctx, path, "")
		sleep(ctx, time.Duration(200+a.rng.IntN(600))*time.Millisecond)
	}
}

func (a *agent) get(ctx context.Context, path, referer string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.Target+path, nil)
	if err != nil {
		return
	}
	if a.cfg.Host != "" {
		req.Host = a.cfg.Host
	}
	for k, v := range a.prof.headers {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", a.prof.ua)
	req.Header.Set("X-Forwarded-For", a.ip)
	if a.cfg.JA4Header != "" {
		req.Header.Set(a.cfg.JA4Header, a.prof.ja4)
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	for name, value := range a.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value}) //nolint:gosec // a request cookie carries no attributes
	}

	start := time.Now()
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			a.rep.record(a.kind, outcome{ip: a.ip, failed: true, latency: time.Since(start)})
		}
		return
	}
	if a.cookies != nil {
		for _, c := range resp.Cookies() {
			a.cookies[c.Name] = c.Value
		}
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
