package deception

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Sighting records who a canary was handed to.
type Sighting struct {
	Token     string    `json:"token"`
	TenantID  string    `json:"tenant_id"`
	ClientID  string    `json:"client_id"`
	IP        string    `json:"ip"`
	Route     string    `json:"route"`
	FirstSeen time.Time `json:"first_seen"`
}

// Registry remembers which client received which canary, so a canary found
// in the wild can be traced back.
type Registry interface {
	Record(ctx context.Context, s Sighting) error
	Lookup(ctx context.Context, token string) (*Sighting, error)
}

// ErrUnknownCanary means the token was never handed out, or has expired.
var ErrUnknownCanary = errors.New("unknown canary")

// canaryTTL is how long a canary can be traced. Stolen data often turns up
// weeks later, so this is generous.
const canaryTTL = 180 * 24 * time.Hour

// RedisRegistry stores canaries in Redis, shared by every proxy.
type RedisRegistry struct {
	client redis.UniversalClient
	prefix string
}

// NewRedisRegistry returns a registry that writes under prefix.
func NewRedisRegistry(client redis.UniversalClient, prefix string) *RedisRegistry {
	return &RedisRegistry{client: client, prefix: prefix}
}

// Record keeps the first sighting of a token. Later calls only refresh its
// expiry, so the record always names the client that got it first.
func (r *RedisRegistry) Record(ctx context.Context, s Sighting) error {
	key := r.prefix + "canary:" + s.Token
	pipe := r.client.TxPipeline()
	pipe.HSetNX(ctx, key, "tenant_id", s.TenantID)
	pipe.HSetNX(ctx, key, "client_id", s.ClientID)
	pipe.HSetNX(ctx, key, "ip", s.IP)
	pipe.HSetNX(ctx, key, "route", s.Route)
	pipe.HSetNX(ctx, key, "first_seen", s.FirstSeen.UTC().Format(time.RFC3339))
	pipe.Expire(ctx, key, canaryTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("record canary: %w", err)
	}
	return nil
}

// Lookup implements Registry.
func (r *RedisRegistry) Lookup(ctx context.Context, token string) (*Sighting, error) {
	vals, err := r.client.HGetAll(ctx, r.prefix+"canary:"+token).Result()
	if err != nil {
		return nil, fmt.Errorf("lookup canary: %w", err)
	}
	if len(vals) == 0 {
		return nil, ErrUnknownCanary
	}
	seen, _ := time.Parse(time.RFC3339, vals["first_seen"])
	return &Sighting{
		Token:     token,
		TenantID:  vals["tenant_id"],
		ClientID:  vals["client_id"],
		IP:        vals["ip"],
		Route:     vals["route"],
		FirstSeen: seen,
	}, nil
}

// MemoryRegistry keeps canaries in process. For single proxies and tests.
type MemoryRegistry struct {
	mu   sync.Mutex
	seen map[string]Sighting
}

// NewMemoryRegistry returns an empty registry.
func NewMemoryRegistry() *MemoryRegistry {
	return &MemoryRegistry{seen: make(map[string]Sighting)}
}

// Record implements Registry.
func (r *MemoryRegistry) Record(_ context.Context, s Sighting) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.seen[s.Token]; !ok {
		r.seen[s.Token] = s
	}
	return nil
}

// Lookup implements Registry.
func (r *MemoryRegistry) Lookup(_ context.Context, token string) (*Sighting, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.seen[token]
	if !ok {
		return nil, ErrUnknownCanary
	}
	return &s, nil
}
