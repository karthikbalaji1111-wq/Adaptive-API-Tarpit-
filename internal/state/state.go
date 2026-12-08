// Package state keeps track of how fast each client is sending requests.
//
// Every proxy in the cluster writes to the same store, so a scraper that
// spreads its traffic over many proxies is still seen as one client.
package state

import (
	"context"
	"time"
)

// Observation is what the store knows about a client right now.
type Observation struct {
	// Rate is requests per minute, counting the current request.
	Rate float64

	// IPRate is requests per minute from every client at the client's
	// address. Zero unless Hit was given an address key.
	IPRate float64

	// RiskScore is the latest score from the scoring service, from 0 for
	// clearly human to 100 for clearly a bot. Zero when there is none.
	RiskScore float64

	// Age is how long ago this client's first request was seen, within
	// the last firstSeenTTL. Zero on its first request.
	Age time.Duration

	// Canary is the first of the ids passed to Hit that is a canary the
	// proxies handed out in fake data. Empty when none is.
	Canary string

	// Tripped is a canary this client asked for on an earlier request,
	// within TrippedFor. A crawler that follows one canary stays marked,
	// so rules keep catching it before the scorer has caught up.
	Tripped string
}

// firstSeenTTL is how long a client's first sighting is remembered. A
// client that goes quiet for longer starts over.
const firstSeenTTL = 30 * time.Minute

// TrippedFor is how long a client stays marked after asking for a canary.
const TrippedFor = time.Hour

// Store records requests and reports what is known about each client.
type Store interface {
	// Hit records one request from the client and returns its current
	// rate and risk score, in a single round trip. When addrKey is not
	// empty the request is also counted for that address, and IPRate is
	// filled in. Any canaries given are ids from the request that might be
	// canaries; Canary names the first that is, and the client is then
	// marked as Tripped on its requests for the next TrippedFor.
	Hit(ctx context.Context, clientID, addrKey string, now time.Time, canaries ...string) (Observation, error)

	// SetScores saves risk scores from the scoring service. Scores expire
	// after ttl, so a client the scorer stops seeing goes back to zero.
	SetScores(ctx context.Context, scores map[string]float64, ttl time.Duration) error

	// Claim reports whether this is the first claim of key within ttl.
	// It makes one-time tokens, such as a solved challenge, single use
	// across every proxy.
	Claim(ctx context.Context, key string, ttl time.Duration) (bool, error)

	// Ping checks that the store can be reached.
	Ping(ctx context.Context) error
}

// window is the length of one counting bucket.
const window = time.Minute

// slidingRate estimates requests in the last minute from two fixed buckets.
//
// Keeping a timestamp for every request would be exact but costly. Instead
// we keep one counter for this minute and one for the last minute, and
// count the last minute's requests in proportion to how much of it is still
// inside the sliding window. This is the method Cloudflare and others use,
// and in practice it is within a few percent of the exact answer.
func slidingRate(prev, curr int64, now time.Time) float64 {
	elapsed := now.Sub(now.Truncate(window))
	weight := 1 - float64(elapsed)/float64(window)
	return float64(prev)*weight + float64(curr)
}

func bucketOf(now time.Time) int64 {
	return now.Unix() / int64(window/time.Second)
}
