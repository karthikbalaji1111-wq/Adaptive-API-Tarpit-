// Package state keeps track of how fast each client is sending requests.
//
// Every proxy in the cluster writes to the same store, so a scraper that
// spreads its traffic over many proxies is still seen as one client.
package state

import (
	"context"
	"time"
)

// Store records requests and reports request rates.
type Store interface {
	// Hit records one request from the client and returns how many
	// requests per minute the client is now sending, this one included.
	Hit(ctx context.Context, clientID string, now time.Time) (float64, error)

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
