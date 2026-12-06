package state

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis is a Store shared by every proxy. It works with a single Redis,
// Sentinel, or Redis Cluster, because it takes a UniversalClient.
type Redis struct {
	client redis.UniversalClient
	prefix string
}

// NewRedis wraps a Redis client. Keys are written under prefix, which lets
// several environments share one Redis safely.
func NewRedis(client redis.UniversalClient, prefix string) *Redis {
	return &Redis{client: client, prefix: prefix}
}

// hitScript bumps this minute's counter and reads last minute's in one
// round trip. Both keys carry the same {hash tag}, so in Redis Cluster
// they always live on the same node and the script stays legal.
var hitScript = redis.NewScript(`
local curr = redis.call('INCR', KEYS[1])
if curr == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
local prev = redis.call('GET', KEYS[2])
return {curr, tonumber(prev) or 0}
`)

// Hit implements Store.
func (r *Redis) Hit(ctx context.Context, clientID string, now time.Time) (float64, error) {
	b := bucketOf(now)
	base := r.prefix + "rate:{" + clientID + "}:"
	keys := []string{base + strconv.FormatInt(b, 10), base + strconv.FormatInt(b-1, 10)}

	// Keep each bucket for two windows so it is still there to be read as
	// "last minute" during the next one.
	ttl := strconv.FormatInt((2 * window).Milliseconds(), 10)

	res, err := hitScript.Run(ctx, r.client, keys, ttl).Int64Slice()
	if err != nil {
		return 0, fmt.Errorf("redis hit: %w", err)
	}
	if len(res) != 2 {
		return 0, fmt.Errorf("redis hit: unexpected reply length %d", len(res))
	}
	return slidingRate(res[1], res[0], now), nil
}

// Ping implements Store.
func (r *Redis) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}
