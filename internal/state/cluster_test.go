package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
)

// clusterClient connects to the Redis Cluster named by
// TARPIT_TEST_REDIS_CLUSTER, a comma separated list of node addresses,
// and skips the test when it is not set. miniredis has no cluster mode,
// so only a real cluster shows whether every multi key command keeps its
// keys in one hash slot, as ElastiCache in cluster mode demands.
func clusterClient(t *testing.T) *redis.ClusterClient {
	t.Helper()
	addrs := os.Getenv("TARPIT_TEST_REDIS_CLUSTER")
	if addrs == "" {
		t.Skip("TARPIT_TEST_REDIS_CLUSTER is not set")
	}
	c := redis.NewClusterClient(&redis.ClusterOptions{Addrs: strings.Split(addrs, ",")})
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("cluster: %v", err)
	}
	return c
}

// freshPrefix keeps runs apart, since the contracts use fixed times.
func freshPrefix(t *testing.T) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "test-" + hex.EncodeToString(b) + ":"
}

func TestRedisClusterStore(t *testing.T) {
	c := clusterClient(t)
	storeContract(t, func(t *testing.T) Store { return NewRedis(c, freshPrefix(t)) })
	addrContract(t, NewRedis(c, freshPrefix(t)))
}

func TestRedisClusterCanaries(t *testing.T) {
	c := clusterClient(t)
	prefix := freshPrefix(t)
	reg := deception.NewRedisRegistry(c, prefix)
	canaryContract(t, NewRedis(c, prefix), func(tok string) {
		if err := reg.Record(context.Background(), deception.Sighting{Token: tok, TenantID: "acme", ClientID: "someone"}); err != nil {
			t.Fatal(err)
		}
	})
}

// A cluster has one script cache per node. Clients that land on a node
// that has never seen the script must still be served, with and without
// the address counter and canaries that ride beside it.
func TestRedisClusterLoadsScriptOnEveryNode(t *testing.T) {
	c := clusterClient(t)
	ctx := context.Background()
	if err := c.ForEachShard(ctx, func(ctx context.Context, n *redis.Client) error {
		return n.ScriptFlush(ctx).Err()
	}); err != nil {
		t.Fatal(err)
	}
	s := NewRedis(c, freshPrefix(t))
	now := time.Now()
	// Enough clients that some hash to each of the nodes.
	for i := range 60 {
		id := fmt.Sprintf("acme:client%d", i)
		addr := ""
		var canaries []string
		if i%2 == 0 {
			addr = fmt.Sprintf("acme:198.51.100.%d", i)
			canaries = []string{"123456789"}
		}
		obs, err := s.Hit(ctx, id, addr, now, canaries...)
		if err != nil {
			t.Fatalf("client %d: %v", i, err)
		}
		if obs.Rate != 1 || (addr != "" && obs.IPRate != 1) {
			t.Fatalf("client %d: %+v", i, obs)
		}
	}
}

// Scores are written in one pipeline that spans every node, and then read
// back by the hit script from each client's own slot.
func TestRedisClusterScores(t *testing.T) {
	c := clusterClient(t)
	ctx := context.Background()
	s := NewRedis(c, freshPrefix(t))
	scores := map[string]float64{}
	for i := range 40 {
		scores[fmt.Sprintf("acme:c%d", i)] = float64(i)
	}
	if err := s.SetScores(ctx, scores, time.Minute); err != nil {
		t.Fatal(err)
	}
	for id, want := range scores {
		obs, err := s.Hit(ctx, id, "", time.Now())
		if err != nil || obs.RiskScore != want {
			t.Fatalf("%s: %+v, %v, want score %v", id, obs, err, want)
		}
	}
	ok, err := s.Claim(ctx, "alert:x", time.Minute)
	if err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	if ok, _ := s.Claim(ctx, "alert:x", time.Minute); ok {
		t.Fatal("second claim won too")
	}
}
