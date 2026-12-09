// Package scoring rates how likely each client is to be a bot.
//
// Every few seconds the scorer reads recent traffic from ClickHouse, works
// out a handful of behaviour features for each client, and turns them into
// a risk score from 0 to 100. Scores go to Redis, where every proxy reads
// them on the next request from that client.
//
// Two things feed the score. The first is how unusual a client looks
// next to everyone else right now, which needs no training at all. The
// second is a small model that learns from the proxy's own decisions:
// clients that clear rules caught are examples of bots, and long, quiet,
// rule-free sessions are examples of people. As traffic changes, both
// parts adjust on their own.
package scoring

import "math"

// Feature indexes. The order matters, because features travel as plain
// vectors between the stages.
const (
	FeatRate = iota
	FeatPathBreadth
	FeatErrorRatio
	FeatNoReferer
	FeatRegularity
	FeatSequential
	FeatHeaderRarity
	FeatTLSMismatch
	FeatHandoff
	FeatInconsistent
	numFeatures
)

// featureInfo says what each feature is called and which way is
// suspicious. Only movement in the suspicious direction raises a score:
// browsing unusually slowly is not a sign of a bot.
var featureInfo = [numFeatures]struct {
	name   string
	reason string
}{
	FeatRate:         {"rate", "sends requests much faster than other clients"},
	FeatPathBreadth:  {"path_breadth", "visits an unusually wide spread of pages"},
	FeatErrorRatio:   {"error_ratio", "hits many errors and missing pages"},
	FeatNoReferer:    {"no_referer", "rarely sends a Referer header"},
	FeatRegularity:   {"regularity", "sends requests at machine-like regular intervals"},
	FeatSequential:   {"sequential", "walks through ids in order"},
	FeatHeaderRarity: {"header_rarity", "sends a header set that few other clients use"},
	FeatTLSMismatch:  {"tls_mismatch", "TLS handshake does not match its claimed browser"},
	FeatHandoff:      {"handoff", "picks up a crawl where other addresses left off, like a botnet rotating exits"},
	FeatInconsistent: {"inconsistent", "headers or TLS handshake contradict the browser it claims to be"},
}

// FeatureNames lists the features in vector order.
func FeatureNames() []string {
	out := make([]string, numFeatures)
	for i, f := range featureInfo {
		out[i] = f.name
	}
	return out
}

// Vector holds one value per feature.
type Vector [numFeatures]float64

// Client is one client's recent behaviour, as read from ClickHouse.
type Client struct {
	TenantID string
	ID       string
	Requests uint64

	// Raw measurements.
	RatePerMinute   float64
	DistinctPaths   float64 // share of requests that went to a new path
	ErrorRatio      float64 // share of 4xx and 5xx answers
	RefererRatio    float64 // share of requests with a Referer
	GapCV           float64 // spread of time between requests; low means regular
	SequentialRatio float64 // share of requests for the id right after the last
	HeaderShare     float64 // share of the tenant's clients using the same header set
	TLSShare        float64 // share of same-browser clients with this TLS hash; -1 if unknown
	FlaggedRatio    float64 // share of requests that contradict the claimed browser

	// Runs are the stretches where the client asked for ids one after
	// another (n, n+1, n+2...). They let the scorer see one crawl being
	// passed from address to address.
	Runs []Run

	// Label hints from the proxy's own rules.
	RuleHits    uint64 // requests stopped or fooled by rules that do not use the score
	QuietAllows bool   // a long session with nothing but plain allows
}

// Vector turns the raw measurements into features where a bigger number
// always means more bot-like.
func (c *Client) Vector() Vector {
	var v Vector
	v[FeatRate] = c.RatePerMinute
	v[FeatPathBreadth] = c.DistinctPaths
	v[FeatErrorRatio] = c.ErrorRatio
	v[FeatNoReferer] = 1 - c.RefererRatio
	// Regular gaps have a small spread, so flip it. Fewer than three
	// requests tell us nothing about timing.
	if c.Requests >= 3 {
		v[FeatRegularity] = 1 / (1 + c.GapCV)
	}
	v[FeatSequential] = c.SequentialRatio
	v[FeatHeaderRarity] = rarity(c.HeaderShare)
	if c.TLSShare >= 0 {
		v[FeatTLSMismatch] = rarity(c.TLSShare)
	}
	v[FeatInconsistent] = c.FlaggedRatio
	return v
}

// rarestShare is the smallest share told apart from the next. Below one
// client in ten thousand, a header set or handshake is simply unique.
const rarestShare = 1e-4

// rarity measures how rare a header set or TLS handshake is in powers of
// ten: 0 when every client sends it, 1 when one in ten does, 2 for one in
// a hundred. On a plain 1 - share scale a browser one person in fifty uses
// scores 0.98 and a one-off script 0.9999, so people on a less common
// browser, or behind a company proxy that redoes TLS, looked as odd as
// scripts. Powers of ten keep those far apart.
func rarity(share float64) float64 {
	return -math.Log10(min(max(share, rarestShare), 1))
}

// Run is a stretch of at least minRunLength ids asked for in order, with
// when it started and ended in unix milliseconds.
type Run struct {
	StartID, EndID int64
	StartMS, EndMS int64
}
