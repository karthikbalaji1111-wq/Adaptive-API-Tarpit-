package scoring

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// human and bot make clients with typical behaviour, plus some noise.
func human(r *rand.Rand, id string) Client {
	return Client{
		TenantID:        "acme",
		ID:              id,
		Requests:        uint64(10 + r.IntN(30)),
		RatePerMinute:   2 + r.Float64()*6,
		DistinctPaths:   0.3 + r.Float64()*0.3,
		ErrorRatio:      r.Float64() * 0.05,
		RefererRatio:    0.7 + r.Float64()*0.3,
		GapCV:           0.8 + r.Float64()*1.5,
		SequentialRatio: r.Float64() * 0.05,
		HeaderShare:     0.2 + r.Float64()*0.3,
		TLSShare:        0.4 + r.Float64()*0.4,
		QuietAllows:     true,
	}
}

func bot(r *rand.Rand, id string, caught bool) Client {
	c := Client{
		TenantID:        "acme",
		ID:              id,
		Requests:        uint64(200 + r.IntN(400)),
		RatePerMinute:   40 + r.Float64()*100,
		DistinctPaths:   0.85 + r.Float64()*0.15,
		ErrorRatio:      0.1 + r.Float64()*0.2,
		RefererRatio:    r.Float64() * 0.1,
		GapCV:           r.Float64() * 0.2,
		SequentialRatio: 0.5 + r.Float64()*0.5,
		HeaderShare:     0.01,
		TLSShare:        0.02,
	}
	if caught {
		c.RuleHits = c.Requests
	}
	return c
}

func population(seed uint64, humans, bots int, caught float64) []Client {
	r := rand.New(rand.NewPCG(seed, 1))
	var out []Client
	for i := 0; i < humans; i++ {
		out = append(out, human(r, fmt.Sprintf("h%d", i)))
	}
	for i := 0; i < bots; i++ {
		out = append(out, bot(r, fmt.Sprintf("b%d", i), r.Float64() < caught))
	}
	return out
}

func TestBaselineIgnoresLoudMinority(t *testing.T) {
	vs := []Vector{{FeatRate: 5}, {FeatRate: 6}, {FeatRate: 5}, {FeatRate: 7}, {FeatRate: 1000}}
	b := NewBaseline(vs)
	// Rate is kept on a log scale, so the median is log(1 + 6).
	if b.Median[FeatRate] != math.Log1p(6) {
		t.Fatalf("median = %v", b.Median[FeatRate])
	}
	if z := b.Z(Vector{FeatRate: 1000}); z[FeatRate] < 4 {
		t.Fatalf("a client 150 times faster than normal should stand out, got z %v", z[FeatRate])
	}
	if z := b.Z(Vector{FeatRate: 1}); z[FeatRate] != 0 {
		t.Fatalf("slow clients must not be suspicious, got %v", z[FeatRate])
	}
}

func TestScoresSeparateBotsFromHumans(t *testing.T) {
	s := NewScorer(nil)
	results := s.Score(population(1, 400, 20, 0))

	var worstHuman, bestBot float64 = 0, 100
	for _, r := range results {
		if strings.HasPrefix(r.ClientID, "h") {
			worstHuman = math.Max(worstHuman, r.Score)
		} else {
			bestBot = math.Min(bestBot, r.Score)
		}
	}
	if bestBot < 90 || worstHuman > 50 {
		t.Fatalf("poor separation without training: lowest bot %.1f, highest human %.1f", bestBot, worstHuman)
	}
}

func TestModelLearnsFromRuleHits(t *testing.T) {
	s := NewScorer(nil)
	before := *s.Model()
	for i := uint64(0); i < 10; i++ {
		s.Score(population(i, 300, 60, 0.8))
	}
	if s.Model().Trained != 10 {
		t.Fatalf("trained %d times, want 10", s.Model().Trained)
	}
	if s.Model().Weights == before.Weights {
		t.Fatal("weights did not change")
	}
	for f, w := range s.Model().Weights {
		if w < 0 {
			t.Fatalf("weight %d went negative: %v", f, w)
		}
	}

	// The trained model should rate an uncaught bot high and a human low.
	r := rand.New(rand.NewPCG(99, 2))
	batch := append(population(42, 300, 0, 0), bot(r, "sneaky", false))
	var sneaky, maxHuman float64
	for _, res := range s.Score(batch) {
		if res.ClientID == "sneaky" {
			sneaky = res.Score
			if len(res.Reasons) == 0 {
				t.Error("a high score should come with reasons")
			}
		} else {
			maxHuman = math.Max(maxHuman, res.Score)
		}
	}
	if sneaky < 90 || maxHuman > 50 {
		t.Fatalf("sneaky bot %.1f, highest human %.1f", sneaky, maxHuman)
	}
}

func TestNoTrainingWithoutBothLabels(t *testing.T) {
	s := NewScorer(nil)
	s.Score(population(1, 300, 0, 0))
	if s.Model().Trained != 0 {
		t.Fatal("must not train on one class only")
	}
}

func TestModelRoundTrip(t *testing.T) {
	m := NewModel()
	m.Trained = 7
	b, err := m.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	var back Model
	if err := back.UnmarshalBinary(b); err != nil || back != *m {
		t.Fatalf("got %+v, %v", back, err)
	}
}

func TestReasons(t *testing.T) {
	var c Vector
	c[FeatSequential] = 3
	c[FeatRate] = 5
	c[FeatNoReferer] = 0.1
	got := Reasons(c, 3)
	if len(got) != 2 || !strings.Contains(got[0], "faster") || !strings.Contains(got[1], "ids in order") {
		t.Fatalf("got %v", got)
	}
}

func TestVectorEdgeCases(t *testing.T) {
	c := Client{Requests: 2, GapCV: 0, TLSShare: -1, RefererRatio: 1, HeaderShare: 1}
	v := c.Vector()
	if v[FeatRegularity] != 0 || v[FeatTLSMismatch] != 0 || v[FeatNoReferer] != 0 || v[FeatHeaderRarity] != 0 {
		t.Fatalf("too little data should not look suspicious: %v", v)
	}
	if len(FeatureNames()) != numFeatures {
		t.Fatal("every feature needs a name")
	}
}

func BenchmarkScore10k(b *testing.B) {
	batch := population(1, 9500, 500, 0.5)
	s := NewScorer(nil)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.Score(batch)
	}
}

func TestEachTenantHasItsOwnNormal(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var clients []Client
	// A search API where every client is busy, and a quiet shop API.
	for i := range 60 {
		c := human(r, fmt.Sprintf("s%d", i))
		c.TenantID = "search"
		c.RatePerMinute = 60 + r.Float64()*20
		clients = append(clients, c)
	}
	for i := range 60 {
		c := human(r, fmt.Sprintf("q%d", i))
		c.TenantID = "shop"
		clients = append(clients, c)
	}
	// The same pace is ordinary on search and odd on the shop.
	busySearch := human(r, "busy")
	busySearch.TenantID, busySearch.RatePerMinute = "search", 70
	busyShop := busySearch
	busyShop.TenantID, busyShop.ID = "shop", "busy"
	clients = append(clients, busySearch, busyShop)

	got := map[string]float64{}
	for _, res := range NewScorer(nil).Score(clients) {
		got[res.TenantID+":"+res.ClientID] = res.Score
	}
	if got["search:busy"] >= got["shop:busy"] {
		t.Fatalf("search:busy=%v shop:busy=%v, want the shop client to look odder", got["search:busy"], got["shop:busy"])
	}
	if got["search:busy"] > 50 {
		t.Fatalf("search:busy=%v, a normal pace for that API should not look like a bot", got["search:busy"])
	}
}

// TestSwarmCannotMakePeopleLookOdd covers a botnet that spreads a crawl
// over hundreds of addresses. Each address is slow and quiet, and there
// are many more of them than people. If they set the median, people look
// odd next to it and a stealth crawler that shares their habits looks
// normal. People must stay low and both kinds of bot must stand out.
func TestSwarmCannotMakePeopleLookOdd(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 1))
	var clients []Client
	for i := range 200 {
		// Each address carries the crawl on from where the last one stopped.
		first := int64(i*5 + 1)
		clients = append(clients, Client{
			Runs:     []Run{{StartID: first, EndID: first + 4, StartMS: int64(i) * 4000, EndMS: int64(i)*4000 + 3000}},
			TenantID: "acme", ID: fmt.Sprintf("swarm%d", i),
			Requests:        uint64(3 + r.IntN(6)),
			RatePerMinute:   0.3 + r.Float64()*0.5,
			DistinctPaths:   1,
			RefererRatio:    0,
			GapCV:           0.3 + r.Float64()*3,
			SequentialRatio: 0.8 + r.Float64()*0.2,
			HeaderShare:     0.9,
			TLSShare:        -1,
		})
	}
	for i := range 20 {
		clients = append(clients, Client{
			TenantID: "acme", ID: fmt.Sprintf("person%d", i),
			Requests:        uint64(40 + r.IntN(40)),
			RatePerMinute:   12 + r.Float64()*20,
			DistinctPaths:   0.7 + r.Float64()*0.3,
			RefererRatio:    0.9 + r.Float64()*0.1,
			GapCV:           0.7 + r.Float64()*0.6,
			SequentialRatio: r.Float64() * 0.03,
			HeaderShare:     0.9,
			TLSShare:        -1,
			QuietAllows:     true,
		})
	}
	for i := range 3 {
		clients = append(clients, Client{
			TenantID: "acme", ID: fmt.Sprintf("stealth%d", i),
			Requests:        uint64(250 + r.IntN(500)),
			RatePerMinute:   25 + r.Float64()*50,
			DistinctPaths:   1,
			RefererRatio:    0,
			GapCV:           0.05,
			SequentialRatio: 0.95,
			HeaderShare:     0.9,
			TLSShare:        -1,
		})
	}

	s := NewScorer(nil)
	for range 5 {
		for _, res := range s.Score(clients) {
			switch {
			case strings.HasPrefix(res.ClientID, "person") && res.Score >= 50:
				t.Fatalf("%s scored %.1f; people must stay under 50 (reasons %v)", res.ClientID, res.Score, res.Reasons)
			case strings.HasPrefix(res.ClientID, "stealth") && res.Score < 90:
				t.Fatalf("%s scored %.1f; a steady sequential crawler should be over 90 (reasons %v)", res.ClientID, res.Score, res.Reasons)
			case strings.HasPrefix(res.ClientID, "swarm") && res.Score < 90:
				t.Fatalf("%s scored %.1f; a swarm address carrying on another's crawl should be over 90 (reasons %v)", res.ClientID, res.Score, res.Reasons)
			}
		}
	}
}

// A crawl split across many addresses in random order leaves no run of
// ids to follow, but each address opens items nobody else opens, while
// people crowd onto the same best sellers.
func TestScatteredCrawlStandsOutByLoneItems(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 5))
	scattered := func(lone float64) []Client {
		var clients []Client
		for i := range 200 {
			clients = append(clients, Client{
				TenantID: "acme", ID: fmt.Sprintf("scatter%d", i),
				Requests:        uint64(3 + r.IntN(4)),
				RatePerMinute:   0.3 + r.Float64()*0.5,
				DistinctPaths:   1,
				GapCV:           0.3 + r.Float64()*1.5,
				SequentialRatio: 0,
				HeaderShare:     0.4,
				TLSShare:        0.6,
				LoneRatio:       lone,
			})
		}
		for i := range 40 {
			c := human(r, fmt.Sprintf("h%d", i))
			c.LoneRatio = 0.25 + r.Float64()*0.2
			clients = append(clients, c)
		}
		// Someone who only looks at items nobody else wants.
		niche := human(r, "niche")
		niche.LoneRatio = 1
		return append(clients, niche)
	}

	lowest := func(results []Result) (float64, Result) {
		low := 100.0
		var niche Result
		for _, res := range results {
			if strings.HasPrefix(res.ClientID, "scatter") {
				low = math.Min(low, res.Score)
			}
			if res.ClientID == "niche" {
				niche = res
			}
		}
		return low, niche
	}

	with, niche := lowest(NewScorer(nil).Score(scattered(0.95)))
	if with < 90 {
		t.Fatalf("lowest scattered address scored %.1f, want 90 or more", with)
	}
	if niche.Score >= 50 {
		t.Fatalf("a person with niche taste scored %.1f (reasons %v)", niche.Score, niche.Reasons)
	}
	without, _ := lowest(NewScorer(nil).Score(scattered(0.35)))
	t.Logf("lowest scattered address: %.1f with lone items, %.1f without; niche person %.1f", with, without, niche.Score)
	if without >= 70 {
		t.Fatalf("without lone items the scattered addresses still scored %.1f; the test no longer shows the feature", without)
	}
}

func TestOldModelsGainNewWeights(t *testing.T) {
	var m Model
	if err := m.UnmarshalBinary([]byte(`{"weights":[2,2,2,2,2,2,2,2],"bias":-5,"trained":7}`)); err != nil {
		t.Fatal(err)
	}
	if m.Weights[0] != 2 || m.Weights[FeatHandoff] != anomalyWeights[FeatHandoff] || m.Bias != -5 || m.Trained != 7 {
		t.Fatalf("model = %+v", m)
	}
}

// A client whose headers contradict its claimed browser is suspicious on
// its own, even when it otherwise behaves like a person, and even after
// the model has learned from caught bots that never pretend to be
// browsers.
func TestContradictionsCountWhateverTheModelLearned(t *testing.T) {
	s := NewScorer(nil)
	for i := uint64(0); i < 10; i++ {
		s.Score(population(i, 300, 60, 0.8))
	}

	r := rand.New(rand.NewPCG(7, 3))
	disguised := human(r, "disguised")
	disguised.QuietAllows = false
	disguised.FlaggedRatio = 1
	res := scoreOf(t, s.Score(append(population(43, 300, 0, 0), disguised)), "disguised")
	if res.Score < 70 {
		t.Fatalf("disguised client scored %.1f, want at least 70", res.Score)
	}
	if !strings.Contains(strings.Join(res.Reasons, ";"), "contradict") {
		t.Fatalf("reasons %v should name the contradiction", res.Reasons)
	}
}

// Disguised bots must not be able to make contradictions look normal by
// outnumbering people, as they could with a crowd-relative feature.
func TestCrowdOfDisguisedBotsStaysSuspicious(t *testing.T) {
	r := rand.New(rand.NewPCG(8, 4))
	var batch []Client
	for i := range 20 {
		batch = append(batch, human(r, fmt.Sprintf("h%d", i)))
	}
	for i := range 60 {
		c := human(r, fmt.Sprintf("d%d", i))
		c.FlaggedRatio = 1
		batch = append(batch, c)
	}
	results := NewScorer(nil).Score(batch)
	for _, res := range results {
		isBot := strings.HasPrefix(res.ClientID, "d")
		if isBot && res.Score < 70 || !isBot && res.Score >= 50 {
			t.Fatalf("%s scored %.1f", res.ClientID, res.Score)
		}
	}
}

func scoreOf(t *testing.T, results []Result, id string) Result {
	t.Helper()
	for _, r := range results {
		if r.ClientID == id {
			return r
		}
	}
	t.Fatalf("no result for %s", id)
	return Result{}
}
