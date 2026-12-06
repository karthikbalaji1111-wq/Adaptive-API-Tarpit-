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
	if b.Median[FeatRate] != 6 {
		t.Fatalf("median = %v", b.Median[FeatRate])
	}
	z := b.Z(Vector{FeatRate: 1000})
	if z[FeatRate] != 10 {
		t.Fatalf("z should be capped at 10, got %v", z[FeatRate])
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
