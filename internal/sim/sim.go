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
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/pow"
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

	// SessionScript says the site's pages load the proxy's session.js,
	// so browsers solve its challenge for a session cookie before they
	// start. Bots that run no script never do.
	SessionScript bool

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

// maxTruthPages bounds how far LoadTruth reads, a million products at
// twenty a page, so a catalog that never ends cannot hang the run.
const maxTruthPages = 50_000

// LoadTruth pages through the real catalog.
func LoadTruth(ctx context.Context, client *http.Client, base string) (Truth, error) {
	t := Truth{}
	for page := 1; ; page++ {
		if page > maxTruthPages {
			return nil, fmt.Errorf("truth at %s has more than %d pages", base, maxTruthPages)
		}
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
	popular := byPopularity(ids, cfg.Seed)
	start(Human, cfg.Counts[Human], func(ctx context.Context, a *agent) { a.browse(ctx, popular) })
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

// byPopularity ranks the catalog from most to least popular. Every person
// shares the ranking, as shoppers share a taste for best sellers.
func byPopularity(ids []int64, seed uint64) []int64 {
	out := slices.Clone(ids)
	rng := rand.New(rand.NewPCG(seed, 0x706f70)) //nolint:gosec // simulated behaviour, not security
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// newPopularPicker picks catalog ranks the way shoppers do, with a Zipf
// law: the best seller is opened about twice as often as the second, and
// most items are rarely opened at all. Real shops look like this, and a
// crawl that opens every item evenly stands out against it.
func newPopularPicker(rng *rand.Rand, n int) func() int {
	if n < 2 {
		return func() int { return 0 }
	}
	z := rand.NewZipf(rng, 1.01, 1, uint64(n-1))
	return func() int { return int(z.Uint64()) } //nolint:gosec // below n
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

	// jars hold what the server set, for clients that keep cookies, keyed
	// by address for clients that keep one jar per address. Every cookie
	// goes back, Secure ones too, because the simulator plays the HTTPS
	// edge as well.
	jars        map[string]map[string]string
	jarPerAddr  bool
	runsScripts bool
}

// keepsCookies says which kinds send cookies back. People and headless
// Chrome are real browsers. The impersonator keeps one jar per exit
// address, so a cookie never links two of its addresses. The other bots
// send each request on its own, as requests and Go do unless told to
// keep a session.
func keepsCookies(kind Kind) bool {
	return kind == Human || kind == Headless || kind == Impersonator
}

// isBrowser says which kinds run a page's scripts.
func isBrowser(kind Kind) bool {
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
		a.jars = map[string]map[string]string{}
		a.jarPerAddr = kind == Impersonator
	}
	a.runsScripts = cfg.SessionScript && isBrowser(kind)
	return a
}

// do sends one request the way this client sends them, with its headers,
// address and cookies, and keeps any cookies the answer sets.
func (a *agent) do(ctx context.Context, method, path string, body []byte, referer string) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.cfg.Target+path, rd)
	if err != nil {
		return nil, err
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
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	jar := a.jar()
	for name, value := range jar {
		req.AddCookie(&http.Cookie{Name: name, Value: value}) //nolint:gosec // a request cookie carries no attributes
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	if jar != nil {
		for _, c := range resp.Cookies() {
			jar[c.Name] = c.Value
		}
	}
	return resp, nil
}

// jar returns the cookies for the current address, or nil for clients
// that keep none.
func (a *agent) jar() map[string]string {
	if a.jars == nil {
		return nil
	}
	key := ""
	if a.jarPerAddr {
		key = a.ip
	}
	j := a.jars[key]
	if j == nil {
		j = map[string]string{}
		a.jars[key] = j
	}
	return j
}

// earnSession does what session.js does when a page loads: fetch a
// challenge, solve it and trade the answer for a session cookie. The
// time it takes counts against the client, as it would for a person.
func (a *agent) earnSession(ctx context.Context) {
	if !a.runsScripts {
		return
	}
	var c struct {
		Challenge string `json:"challenge"`
		Bits      int    `json:"bits"`
	}
	resp, err := a.do(ctx, http.MethodGet, sessionPrefix+"challenge", nil, "")
	if err != nil {
		return
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&c)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || c.Challenge == "" || c.Bits > 24 {
		return
	}
	body, _ := json.Marshal(map[string]string{"challenge": c.Challenge, "nonce": pow.Solve(c.Challenge, c.Bits)})
	if resp, err = a.do(ctx, http.MethodPost, sessionPrefix+"session", body, ""); err == nil {
		_ = resp.Body.Close()
	}
}

const sessionPrefix = "/.well-known/tarpit/"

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
func (a *agent) browse(ctx context.Context, ranked []int64) {
	a.earnSession(ctx)
	pick := newPopularPicker(a.rng, len(ranked))
	referer := ""
	for ctx.Err() == nil {
		var path string
		switch r := a.rng.Float64(); {
		case r < 0.2:
			path = fmt.Sprintf("/api/products?page=%d", 1+a.rng.IntN(5))
		case r < 0.3:
			path = "/api/search?q=" + []string{"laptop", "phone", "audio", "camera"}[a.rng.IntN(4)]
		default:
			path = fmt.Sprintf("/api/products/%d", ranked[pick()])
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
// Referer, the way a script clicking through links would. When the list
// was fake, so are some of the links, canary included. Half the records
// are asked for by query rather than by path, as many APIs do it.
func (a *agent) click(ctx context.Context, ids []int64) {
	const perPage = 20
	pages := (len(ids) + perPage - 1) / perPage
	a.earnSession(ctx)
	for ctx.Err() == nil {
		for _, p := range a.rng.Perm(pages) {
			if ctx.Err() != nil {
				return
			}
			list := fmt.Sprintf("/api/products?page=%d", p+1)
			// Follow the links the page actually shows, as a script
			// clicking through it would, fake records included.
			onPage := listedIDs(a.get(ctx, list, ""))
			if len(onPage) == 0 {
				onPage = ids[p*perPage : min((p+1)*perPage, len(ids))]
			}
			for _, j := range a.rng.Perm(len(onPage)) {
				if ctx.Err() != nil {
					return
				}
				sleep(ctx, time.Duration(400+a.rng.IntN(800))*time.Millisecond)
				record := fmt.Sprintf("/api/products/%d", onPage[j])
				if j%2 == 1 {
					record = fmt.Sprintf("/api/product?id=%d", onPage[j])
				}
				a.get(ctx, record, "https://shop.example"+list)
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

// get fetches path, records how it went and returns the body of a 200
// answer, or nil.
func (a *agent) get(ctx context.Context, path, referer string) []byte {
	start := time.Now()
	resp, err := a.do(ctx, http.MethodGet, path, nil, referer)
	if err != nil {
		if ctx.Err() == nil {
			a.rep.record(a.kind, outcome{ip: a.ip, failed: true, latency: time.Since(start)})
		}
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if err != nil && ctx.Err() != nil {
		// The run ended mid answer; a tarpit that outlasted the run.
		a.rep.record(a.kind, outcome{ip: a.ip, status: resp.StatusCode, latency: time.Since(start), cutOff: true})
		return nil
	}
	o := outcome{ip: a.ip, status: resp.StatusCode, latency: time.Since(start)}
	if resp.StatusCode != http.StatusOK {
		a.rep.record(a.kind, o)
		return nil
	}
	o.records, o.fake, o.canaries = a.check(path, body)
	a.rep.record(a.kind, o)
	return body
}

// listedIDs reads the product ids from a list page, in order.
func listedIDs(body []byte) []int64 {
	var list struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &list) != nil {
		return nil
	}
	ids := make([]int64, 0, len(list.Items))
	for _, it := range list.Items {
		ids = append(ids, it.ID)
	}
	return ids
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
