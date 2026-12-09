package scoring

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/chconn"
)

// clusterReplicas returns the replica addresses of a test ClickHouse
// cluster named in TARPIT_TEST_CLICKHOUSE_CLUSTER, from
// TARPIT_TEST_CLICKHOUSE_REPLICAS. It skips the test when either is unset.
func clusterReplicas(t *testing.T) (string, []string) {
	t.Helper()
	name := os.Getenv("TARPIT_TEST_CLICKHOUSE_CLUSTER")
	addrs := os.Getenv("TARPIT_TEST_CLICKHOUSE_REPLICAS")
	if name == "" || addrs == "" {
		t.Skip("TARPIT_TEST_CLICKHOUSE_CLUSTER and TARPIT_TEST_CLICKHOUSE_REPLICAS are not set")
	}
	return name, strings.Split(addrs, ",")
}

func TestReplicatedSchema(t *testing.T) {
	cluster, replicas := clusterReplicas(t)
	if len(replicas) < 2 {
		t.Fatal("need at least two replicas")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	db := fmt.Sprintf("tarpit_cluster_%d", time.Now().UnixNano())
	admin, err := chconn.Open(ctx, "clickhouse://"+replicas[0]+"/default", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	if err := admin.Exec(ctx, "CREATE DATABASE "+db+" ON CLUSTER "+quote(cluster)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" ON CLUSTER "+quote(cluster)+" SYNC")
	})

	// A DSN that lists a dead host first must still connect.
	dsn := "clickhouse://127.0.0.1:1," + strings.Join(replicas, ",") + "/" + db
	w, err := OpenWarehouse(ctx, dsn)
	if err != nil {
		t.Fatalf("open with a dead host first: %v", err)
	}
	defer func() { _ = w.Close() }()

	cfg := SchemaConfig{Cluster: cluster}
	for range 2 {
		if err := w.Migrate(ctx, cfg); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}

	// Each replica has every table, replicated.
	for _, addr := range replicas {
		c, err := chconn.Open(ctx, "clickhouse://"+addr+"/"+db, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		var n uint64
		if err := c.QueryRow(ctx, `SELECT count() FROM system.tables
			WHERE database = currentDatabase() AND engine = 'ReplicatedMergeTree'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Fatalf("%s has %d replicated tables, want 2", addr, n)
		}
	}

	// A score written through the warehouse shows up on every replica.
	if err := w.SaveScores(ctx, time.Now(), []Result{{TenantID: "shop", ClientID: "c1", Score: 90}}); err != nil {
		t.Fatal(err)
	}
	for _, addr := range replicas {
		c, err := chconn.Open(ctx, "clickhouse://"+addr+"/"+db, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if err := c.Exec(ctx, "SYSTEM SYNC REPLICA client_scores"); err != nil {
			t.Fatal(err)
		}
		var n uint64
		if err := c.QueryRow(ctx, "SELECT count() FROM client_scores WHERE client_id = 'c1'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("%s has %d scores, want 1", addr, n)
		}
	}
}
