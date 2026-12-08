package state

import (
	"context"
	"errors"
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

// hitScript bumps this minute's counter, reads last minute's, and reads
// the risk score, all in one round trip. Every key carries the same
// {hash tag}, so in Redis Cluster they live on the same node and the
// script stays legal. The score comes back as a string because Redis
// turns Lua numbers into integers.
// The fourth key remembers when the client was first seen: SET NX keeps
// the first time, and GET returns it. The fifth holds a canary the client
// followed recently, if any.
var hitScript = redis.NewScript(`
local curr = redis.call('INCR', KEYS[1])
if curr == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
local prev = redis.call('GET', KEYS[2])
local score = redis.call('GET', KEYS[3])
local first = redis.call('SET', KEYS[4], ARGV[2], 'NX', 'GET', 'PX', ARGV[3])
local tripped = redis.call('GET', KEYS[5])
return {curr, tonumber(prev) or 0, score or "0", first or ARGV[2], tripped or ""}
`)

// Hit implements Store.
func (r *Redis) Hit(ctx context.Context, clientID, addrKey string, now time.Time, canaries ...string) (Observation, error) {
	b := bucketOf(now)
	base := r.prefix + "rate:{" + clientID + "}:"
	keys := []string{
		base + strconv.FormatInt(b, 10),
		base + strconv.FormatInt(b-1, 10),
		r.scoreKey(clientID),
		base + "first",
		base + "tripped",
	}

	// Keep each bucket for two windows so it is still there to be read as
	// "last minute" during the next one.
	args := []any{
		strconv.FormatInt((2 * window).Milliseconds(), 10),
		strconv.FormatInt(now.UnixMilli(), 10),
		strconv.FormatInt(firstSeenTTL.Milliseconds(), 10),
	}

	if addrKey == "" && len(canaries) == 0 {
		res, err := hitScript.Run(ctx, r.client, keys, args...).Slice()
		if err != nil {
			return Observation{}, fmt.Errorf("redis hit: %w", err)
		}
		return parseHit(res, now)
	}

	// The address counter and the canaries live in other hash slots, so
	// they cannot join the script. Sending them in one pipeline keeps it
	// to one round trip.
	pipe := r.client.Pipeline()
	client := hitScript.EvalSha(ctx, pipe, keys, args...)
	var addrCurr *redis.IntCmd
	var addrPrev *redis.StringCmd
	if addrKey != "" {
		addrBase := r.prefix + "addr:{" + addrKey + "}:"
		curr := addrBase + strconv.FormatInt(b, 10)
		addrCurr = pipe.Incr(ctx, curr)
		pipe.PExpire(ctx, curr, 2*window)
		addrPrev = pipe.Get(ctx, addrBase+strconv.FormatInt(b-1, 10))
	}
	found := make([]*redis.IntCmd, len(canaries))
	for i, c := range canaries {
		found[i] = pipe.Exists(ctx, r.CanaryKey(c))
	}
	_, _ = pipe.Exec(ctx) // each command's error is checked below

	res, err := client.Slice()
	if redis.HasErrorPrefix(err, "NOSCRIPT") {
		// The node had not cached the script yet, for example after a
		// restart. Run sends it in full. The address was already counted,
		// so only the script is repeated.
		res, err = hitScript.Run(ctx, r.client, keys, args...).Slice()
	}
	if err != nil {
		return Observation{}, fmt.Errorf("redis hit: %w", err)
	}
	obs, err := parseHit(res, now)
	if err != nil {
		return Observation{}, err
	}
	if addrKey != "" {
		n, err := addrCurr.Result()
		if err != nil {
			return Observation{}, fmt.Errorf("redis hit: %w", err)
		}
		prev, err := addrPrev.Int64()
		if err != nil && !errors.Is(err, redis.Nil) {
			return Observation{}, fmt.Errorf("redis hit: %w", err)
		}
		obs.IPRate = slidingRate(prev, n, now)
	}
	for i, cmd := range found {
		// A failed check only loses this signal, so it does not fail the hit.
		if n, err := cmd.Result(); err == nil && n > 0 {
			obs.Canary = canaries[i]
			break
		}
	}
	if obs.Canary != "" {
		// Canary requests are rare, so marking the client costs a second
		// round trip only then. A failed mark loses only the follow-up.
		_ = r.client.Set(ctx, keys[4], obs.Canary, TrippedFor).Err()
	}
	return obs, nil
}

// CanaryKey is where the canary registry keeps a token. It must match
// deception.RedisRegistry, which writes under the same prefix.
func (r *Redis) CanaryKey(token string) string { return r.prefix + "canary:" + token }

// parseHit reads the reply of hitScript.
func parseHit(res []any, now time.Time) (Observation, error) {
	if len(res) != 5 {
		return Observation{}, fmt.Errorf("redis hit: unexpected reply length %d", len(res))
	}
	curr, ok1 := res[0].(int64)
	prev, ok2 := res[1].(int64)
	raw, ok3 := res[2].(string)
	firstRaw, ok4 := res[3].(string)
	tripped, ok5 := res[4].(string)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return Observation{}, fmt.Errorf("redis hit: unexpected reply %v", res)
	}
	score, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		score = 0
	}
	obs := Observation{Rate: slidingRate(prev, curr, now), RiskScore: score, Tripped: tripped}
	if first, err := strconv.ParseInt(firstRaw, 10, 64); err == nil {
		obs.Age = max(now.Sub(time.UnixMilli(first)), 0)
	}
	return obs, nil
}

// SetScores implements Store. Scores are written in one pipeline. In
// Redis Cluster the client splits the pipeline by node for us.
func (r *Redis) SetScores(ctx context.Context, scores map[string]float64, ttl time.Duration) error {
	if len(scores) == 0 {
		return nil
	}
	pipe := r.client.Pipeline()
	for id, v := range scores {
		pipe.Set(ctx, r.scoreKey(id), strconv.FormatFloat(v, 'f', 2, 64), ttl)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("redis set scores: %w", err)
	}
	return nil
}

func (r *Redis) scoreKey(clientID string) string {
	return r.prefix + "score:{" + clientID + "}"
}

// Claim implements Store.
func (r *Redis) Claim(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	ok, err := r.client.SetNX(ctx, r.prefix+"claim:"+key, 1, ttl).Result()
	if err != nil {
		return false, fmt.Errorf("redis claim: %w", err)
	}
	return ok, nil
}

// Ping implements Store.
func (r *Redis) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}
