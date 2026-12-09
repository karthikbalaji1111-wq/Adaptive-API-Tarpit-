package scoring

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/chconn"
)

// Warehouse reads recent traffic from ClickHouse and writes scores back.
type Warehouse struct {
	conn driver.Conn
}

// OpenWarehouse connects using a DSN such as
// clickhouse://user:pass@host:9000/tarpit.
func OpenWarehouse(ctx context.Context, dsn string) (*Warehouse, error) {
	conn, err := chconn.Open(ctx, dsn, 8)
	if err != nil {
		return nil, err
	}
	return &Warehouse{conn: conn}, nil
}

// Close releases the connection.
func (w *Warehouse) Close() error { return w.conn.Close() }

// Ping checks the connection.
func (w *Warehouse) Ping(ctx context.Context) error { return w.conn.Ping(ctx) }

// SchemaConfig controls Migrate.
type SchemaConfig struct {
	// RetentionDays is how long raw request events are kept.
	RetentionDays int

	// KafkaBrokers, as ClickHouse itself reaches them. When set, ClickHouse
	// reads the event topic directly through its Kafka engine, so no extra
	// ingest service is needed. Leave empty to load events some other way.
	KafkaBrokers []string
	KafkaTopic   string
	KafkaGroup   string
	// KafkaTLS makes ClickHouse connect to the brokers over TLS.
	KafkaTLS bool

	// Cluster names a ClickHouse cluster from the server's remote_servers
	// setting. When set, every table is created on each of its replicas
	// with ReplicatedMergeTree, so losing one server loses no data and
	// queries can go to any replica. Each server needs the shard and
	// replica macros and a ClickHouse Keeper. Leave it empty for a single
	// server or for ClickHouse Cloud, which replicates on its own.
	Cluster string
}

// onCluster is the ON CLUSTER clause for DDL, or nothing.
func (c SchemaConfig) onCluster() string {
	if c.Cluster == "" {
		return ""
	}
	return " ON CLUSTER " + quote(c.Cluster)
}

// engine is the table engine for stored data.
func (c SchemaConfig) engine() string {
	if c.Cluster == "" {
		return "MergeTree"
	}
	// With no arguments the Keeper path comes from the server's
	// default_replica_path, which includes the table's UUID, so tables
	// made ON CLUSTER find each other.
	return "ReplicatedMergeTree"
}

// requestColumns are the columns of a request event, in the order the
// proxies write them. They carry no defaults, so the Kafka queue can use
// them as they are.
const requestColumns = `
	ts              DateTime64(3, 'UTC'),
	proxy_id        LowCardinality(String),
	tenant_id       LowCardinality(String),
	client_id       String,
	ip              String,
	method          LowCardinality(String),
	path            String,
	user_agent      String,
	tls_hash        LowCardinality(String),
	header_shape    LowCardinality(String),
	client_flags    UInt16,
	has_referer     Bool,
	action          LowCardinality(String),
	rule            LowCardinality(String),
	monitored_rule  LowCardinality(String),
	policy_version  Int64,
	rate_per_minute Float32,
	risk_score      Float32,
	status          UInt16,
	bytes_out       UInt64,
	duration_ms     Float32
`

// Migrate creates the tables if they do not exist. It is safe to run on
// every start.
func (w *Warehouse) Migrate(ctx context.Context, cfg SchemaConfig) error {
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = 30
	}
	on, engine := cfg.onCluster(), cfg.engine()
	stmts := []string{
		// Raw events. Sorted by tenant, client and time, because almost
		// every query asks "what has this client been doing lately".
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS requests%s (%s) ENGINE = %s
		PARTITION BY toDate(ts)
		ORDER BY (tenant_id, client_id, ts)
		TTL toDateTime(ts) + INTERVAL %d DAY`, on, requestColumns, engine, cfg.RetentionDays),

		// Every score the scorer produces, with its reasons. The dashboard
		// reads this to explain why a client was treated the way it was.
		`CREATE TABLE IF NOT EXISTS client_scores` + on + ` (
			ts        DateTime64(3, 'UTC'),
			tenant_id LowCardinality(String),
			client_id String,
			score     Float32,
			anomaly   Float32,
			model     Float32,
			reasons   Array(String),
			features  Array(Float32),
			chain_id   String DEFAULT '',
			chain_size UInt32 DEFAULT 0
		) ENGINE = ` + engine + `
		PARTITION BY toDate(ts)
		ORDER BY (tenant_id, client_id, ts)
		TTL toDateTime(ts) + INTERVAL 14 DAY`,
	}

	// Columns added after the first release. New installs already have
	// them from CREATE TABLE above.
	stmts = append(stmts,
		`ALTER TABLE requests`+on+` ADD COLUMN IF NOT EXISTS client_flags UInt16 DEFAULT 0 AFTER header_shape`,
		`ALTER TABLE requests`+on+` ADD COLUMN IF NOT EXISTS monitored_rule LowCardinality(String) AFTER rule`,
		`ALTER TABLE client_scores`+on+` ADD COLUMN IF NOT EXISTS chain_id String DEFAULT ''`,
		`ALTER TABLE client_scores`+on+` ADD COLUMN IF NOT EXISTS chain_size UInt32 DEFAULT 0`,
	)

	if err := w.exec(ctx, stmts); err != nil {
		return err
	}
	if err := w.keepRetention(ctx, on, cfg.RetentionDays); err != nil {
		return err
	}
	if len(cfg.KafkaBrokers) == 0 {
		return nil
	}

	if cfg.KafkaGroup == "" {
		cfg.KafkaGroup = "tarpit-clickhouse"
	}
	protocol := "plaintext"
	if cfg.KafkaTLS {
		protocol = "ssl"
	}
	// A Kafka engine table cannot be altered. If the queue was made before
	// a column was added to requests, drop it and its view so they are
	// made again with every column. Read positions live in the consumer
	// group, so nothing is lost or read twice.
	var queue []string
	stale, err := w.queueIsStale(ctx)
	if err != nil {
		return err
	}
	if stale {
		queue = append(queue, `DROP VIEW IF EXISTS requests_ingest`+on, `DROP TABLE IF EXISTS requests_queue`+on)
	}
	queue = append(queue,
		// The queue lists its columns rather than copying them from
		// requests, because a Kafka table refuses the DEFAULT that older
		// installs have on columns added later.
		// On a cluster every replica runs a consumer in the same group, so
		// Kafka splits the partitions between them and each event is read
		// once.
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS requests_queue%s (%s)
		ENGINE = Kafka
		SETTINGS kafka_broker_list = %s,
		         kafka_topic_list = %s,
		         kafka_group_name = %s,
		         kafka_format = 'JSONEachRow',
		         kafka_security_protocol = %s,
		         kafka_skip_broken_messages = 1000,
		         input_format_skip_unknown_fields = 1,
		         kafka_num_consumers = 1`,
			on, requestColumns, quote(strings.Join(cfg.KafkaBrokers, ",")), quote(cfg.KafkaTopic), quote(cfg.KafkaGroup), quote(protocol)),
		`CREATE MATERIALIZED VIEW IF NOT EXISTS requests_ingest`+on+` TO requests AS SELECT * FROM requests_queue`,
	)
	return w.exec(ctx, queue)
}

func (w *Warehouse) exec(ctx context.Context, stmts []string) error {
	for _, s := range stmts {
		if err := w.conn.Exec(ctx, s); err != nil {
			return fmt.Errorf("clickhouse migrate: %w", err)
		}
	}
	return nil
}

// queueIsStale reports whether the Kafka queue table exists but lacks a
// column that requests has.
// retentionTTL finds the days in the requests table's TTL as ClickHouse
// reports it, such as "TTL toDateTime(ts) + toIntervalDay(30)".
var retentionTTL = regexp.MustCompile(`TTL toDateTime\(ts\) \+ toIntervalDay\((\d+)\)`)

// keepRetention brings the requests table's TTL in line with the retention
// asked for. CREATE TABLE only sets it on a new install, so without this a
// changed setting was silently ignored. ClickHouse applies the new TTL to
// stored data in the background.
func (w *Warehouse) keepRetention(ctx context.Context, on string, days int) error {
	var engine string
	err := w.conn.QueryRow(ctx, `SELECT engine_full FROM system.tables
		WHERE database = currentDatabase() AND name = 'requests'`).Scan(&engine)
	if err != nil {
		return fmt.Errorf("clickhouse migrate: %w", err)
	}
	if m := retentionTTL.FindStringSubmatch(engine); m != nil && m[1] == strconv.Itoa(days) {
		return nil
	}
	return w.exec(ctx, []string{fmt.Sprintf(`ALTER TABLE requests%s MODIFY TTL toDateTime(ts) + INTERVAL %d DAY`, on, days)})
}

func (w *Warehouse) queueIsStale(ctx context.Context) (bool, error) {
	var missing uint64
	err := w.conn.QueryRow(ctx, `SELECT count() FROM system.columns
		WHERE database = currentDatabase() AND table = 'requests'
		AND name NOT IN (SELECT name FROM system.columns WHERE database = currentDatabase() AND table = 'requests_queue')
		AND (SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'requests_queue') > 0`).Scan(&missing)
	if err != nil {
		return false, fmt.Errorf("clickhouse migrate: %w", err)
	}
	return missing > 0, nil
}

// browserFamily groups user agents by browser engine, so a TLS handshake
// can be compared with what other clients claiming the same browser send.
const browserFamily = `multiIf(
	position(%[1]s, 'Edg/') > 0, 'edge',
	position(%[1]s, 'Chrome/') > 0, 'chrome',
	position(%[1]s, 'Firefox/') > 0, 'firefox',
	position(%[1]s, 'Safari/') > 0, 'safari',
	'other')`

// featureQuery computes every feature for every active client in one pass.
// The heavy lifting stays inside ClickHouse; only one row per client comes
// back over the network.
var featureQuery = `
WITH
recent AS (
	SELECT tenant_id, client_id, ts, path, status, has_referer, header_shape, client_flags, tls_hash, user_agent, action, rule, risk_score
	FROM requests
	WHERE ts >= now64(3) - toIntervalSecond({window:UInt32})
),
total AS (SELECT tenant_id, greatest(uniqExact(client_id), 1) AS clients FROM recent GROUP BY tenant_id),
shapes AS (
	SELECT tenant_id, header_shape, uniqExact(client_id) AS clients FROM recent GROUP BY tenant_id, header_shape
),
tls AS (
	SELECT tenant_id, family, tls_hash,
		uniqExact(client_id) / sum(uniqExact(client_id)) OVER (PARTITION BY tenant_id, family) AS share
	FROM (SELECT tenant_id, ` + fmt.Sprintf(browserFamily, "user_agent") + ` AS family, tls_hash, client_id FROM recent WHERE tls_hash != '')
	GROUP BY tenant_id, family, tls_hash
),
per_client AS (
	SELECT
		tenant_id,
		client_id,
		count() AS requests,
		count() / ({window:UInt32} / 60) AS rpm,
		uniqExact(path) / count() AS distinct_paths,
		countIf(status >= 400) / count() AS error_ratio,
		avg(has_referer) AS referer_ratio,
		avg(client_flags != 0) AS flagged_ratio,
		arraySort(x -> x.1, groupArray(2000)((toUnixTimestamp64Milli(ts), path))) AS ordered,
		arrayPopFront(arrayDifference(arrayMap(x -> x.1, ordered))) AS gaps,
		if(length(gaps) >= 2 AND arrayAvg(gaps) > 0,
			sqrt(arrayAvg(arrayMap(g -> pow(g - arrayAvg(gaps), 2), gaps))) / arrayAvg(gaps),
			0) AS gap_cv,
		arrayMap(x -> toInt64OrZero(extract(x.2, '/(\\d+)/?$')), ordered) AS ids,
		-- Runs of ids asked for in order: a run starts wherever the id is
		-- not the one right after the previous id.
		arrayFilter(x -> x.2 > 0, arrayZip(arrayMap(x -> x.1, ordered), ids)) AS id_reqs,
		arrayFilter(i -> i = 1 OR id_reqs[i].2 != id_reqs[i - 1].2 + 1, arrayEnumerate(id_reqs)) AS run_starts,
		arrayMap(k -> if(k < length(run_starts), toUInt64(run_starts[k + 1] - 1), length(id_reqs)), arrayEnumerate(run_starts)) AS run_ends,
		arraySlice(arrayFilter(r -> r.2 - r.1 + 1 >= {min_run:UInt32}, arrayZip(run_starts, run_ends)), 1, {max_runs:UInt32}) AS runs,
		arrayMap(r -> id_reqs[r.1].2, runs) AS run_start_ids,
		arrayMap(r -> id_reqs[r.1].1, runs) AS run_start_ms,
		arrayMap(r -> id_reqs[r.2].2, runs) AS run_end_ids,
		arrayMap(r -> id_reqs[r.2].1, runs) AS run_end_ms,
		if(length(ids) >= 2,
			countEqual(arrayPopFront(arrayDifference(ids)), 1) / (length(ids) - 1),
			0) AS sequential,
		any(header_shape) AS shape,
		any(tls_hash) AS tls_hash,
		any(` + fmt.Sprintf(browserFamily, "user_agent") + `) AS family,
		countIf(action IN ('block', 'deceive', 'tarpit') AND rule != '' AND risk_score < 50) AS rule_hits,
		countIf(action != 'allow' OR status >= 400) = 0 AS quiet
	FROM recent
	GROUP BY tenant_id, client_id
	HAVING requests >= {min_requests:UInt32}
)
SELECT
	p.tenant_id, p.client_id, p.requests, p.rpm, p.distinct_paths, p.error_ratio, p.referer_ratio,
	p.gap_cv, p.sequential, p.flagged_ratio,
	s.clients / t.clients AS header_share,
	if(p.tls_hash = '', -1, tls.share) AS tls_share,
	p.rule_hits, p.quiet,
	p.run_start_ids, p.run_end_ids, p.run_start_ms, p.run_end_ms
FROM per_client AS p
JOIN total AS t ON t.tenant_id = p.tenant_id
LEFT JOIN shapes AS s ON s.tenant_id = p.tenant_id AND s.header_shape = p.shape
LEFT JOIN tls ON tls.tenant_id = p.tenant_id AND tls.tls_hash = p.tls_hash AND tls.family = p.family
LIMIT {max_clients:UInt32}`

// RecentClients returns every client with at least minRequests requests in
// the window, up to maxClients of them.
func (w *Warehouse) RecentClients(ctx context.Context, window time.Duration, minRequests, maxClients int) ([]Client, error) {
	ctx = clickhouse.Context(ctx, clickhouse.WithParameters(clickhouse.Parameters{
		"window":       fmt.Sprint(int(window.Seconds())),
		"min_requests": fmt.Sprint(minRequests),
		"max_clients":  fmt.Sprint(maxClients),
		"min_run":      fmt.Sprint(minRunLength),
		"max_runs":     fmt.Sprint(maxRuns),
	}))
	rows, err := w.conn.Query(ctx, featureQuery)
	if err != nil {
		return nil, fmt.Errorf("feature query: %w", err)
	}
	defer rows.Close()

	var out []Client
	for rows.Next() {
		var (
			c                    Client
			startIDs, endIDs     []int64
			startTimes, endTimes []int64
		)
		if err := rows.Scan(
			&c.TenantID, &c.ID, &c.Requests, &c.RatePerMinute, &c.DistinctPaths, &c.ErrorRatio, &c.RefererRatio,
			&c.GapCV, &c.SequentialRatio, &c.FlaggedRatio, &c.HeaderShare, &c.TLSShare, &c.RuleHits, &c.QuietAllows,
			&startIDs, &endIDs, &startTimes, &endTimes,
		); err != nil {
			return nil, fmt.Errorf("feature row: %w", err)
		}
		for i := range startIDs {
			c.Runs = append(c.Runs, Run{StartID: startIDs[i], EndID: endIDs[i], StartMS: startTimes[i], EndMS: endTimes[i]})
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveScores appends a batch of results to client_scores.
func (w *Warehouse) SaveScores(ctx context.Context, at time.Time, results []Result) error {
	if len(results) == 0 {
		return nil
	}
	batch, err := w.conn.PrepareBatch(ctx, "INSERT INTO client_scores (ts, tenant_id, client_id, score, anomaly, model, reasons, features, chain_id, chain_size)")
	if err != nil {
		return fmt.Errorf("prepare scores: %w", err)
	}
	for _, r := range results {
		feats := make([]float32, numFeatures)
		for i, f := range r.Features {
			feats[i] = float32(f)
		}
		reasons := r.Reasons
		if reasons == nil {
			reasons = []string{}
		}
		var chainSize uint32
		if r.Chain.ID != "" {
			chainSize = uint32(r.Chain.Size) //nolint:gosec // a chain is never larger than the batch
		}
		if err := batch.Append(at, r.TenantID, r.ClientID, float32(r.Score), float32(r.Anomaly), float32(r.Model), reasons, feats,
			r.Chain.ID, chainSize); err != nil {
			_ = batch.Abort()
			return fmt.Errorf("append score: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("send scores: %w", err)
	}
	return nil
}

// quote makes a ClickHouse string literal.
func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}
