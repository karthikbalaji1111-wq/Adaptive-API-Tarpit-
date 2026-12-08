// Package analytics answers the dashboard's questions about traffic, using
// the request events and scores stored in ClickHouse.
//
// Every query is scoped to one tenant and filtered on the leading columns
// of the table's sort key, so ClickHouse only reads that tenant's data.
package analytics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
)

// MaxWindow is the longest time range a query may cover.
const MaxWindow = 7 * 24 * time.Hour

// Source is what the control plane needs. It is an interface so the API
// can be tested without ClickHouse.
type Source interface {
	Overview(ctx context.Context, tenantID string, window time.Duration) (*Overview, error)
	Clients(ctx context.Context, tenantID string, window time.Duration, limit int) ([]ClientSummary, error)
	Client(ctx context.Context, tenantID, clientID string, limit int) (*ClientDetail, error)
	Chains(ctx context.Context, tenantID string, window time.Duration, limit int) ([]ChainSummary, error)
	Cohorts(ctx context.Context, tenantID string, window time.Duration, limit int) ([]Cohort, error)
	CanaryHits(ctx context.Context, tenantID string, window time.Duration, limit int) ([]CanaryHit, error)
	Ping(ctx context.Context) error
}

// Overview is the headline view of a tenant's traffic.
type Overview struct {
	Window   string            `json:"window"`
	Step     string            `json:"step"`
	Requests uint64            `json:"requests"`
	Clients  uint64            `json:"clients"`
	ByAction map[string]uint64 `json:"by_action"`
	Series   []Point           `json:"series"`
	TopRules []RuleCount       `json:"top_rules"`
	// Monitored are rules in monitor mode and what they would have caught.
	Monitored []MonitoredRule `json:"monitored_rules"`
	// CanaryHits counts requests for a record that exists only in fake
	// data. Each one is a crawler working through what it took.
	CanaryHits uint64 `json:"canary_hits"`
	// Latency of allowed requests through the proxy, in milliseconds.
	LatencyP50 float64 `json:"latency_p50_ms"`
	LatencyP95 float64 `json:"latency_p95_ms"`
	LatencyP99 float64 `json:"latency_p99_ms"`
}

// Point is the number of requests with one action in one time bucket.
type Point struct {
	Time   time.Time `json:"time"`
	Action string    `json:"action"`
	Count  uint64    `json:"count"`
}

// RuleCount is how often a rule decided a request.
type RuleCount struct {
	Rule   string `json:"rule"`
	Action string `json:"action"`
	Count  uint64 `json:"count"`
}

// MonitoredRule is how often a monitor-mode rule matched, and how many
// clients it would have touched had it been live.
type MonitoredRule struct {
	Rule     string `json:"rule"`
	Requests uint64 `json:"requests"`
	Clients  uint64 `json:"clients"`
}

// Cohort is every client that shares one exact fingerprint: the same TLS
// handshake, header set and user agent. Real browsers of one version form
// large cohorts too, so a cohort is not a verdict. What stands out is a
// cohort spread over many addresses with only a few requests from each,
// the way a crawl rotating through a proxy pool looks.
type Cohort struct {
	TLSHash     string    `json:"tls_hash"`
	HeaderShape string    `json:"header_shape"`
	UserAgent   string    `json:"user_agent"`
	Clients     uint64    `json:"clients"`
	Addresses   uint64    `json:"addresses"`
	Requests    uint64    `json:"requests"`
	Paths       uint64    `json:"paths"`
	PeakRisk    float64   `json:"peak_risk"`
	ActedShare  float64   `json:"acted_share"` // share of requests not simply allowed
	LastSeen    time.Time `json:"last_seen"`
}

// CanaryHit is one request for a record that exists only in fake data.
type CanaryHit struct {
	Time      time.Time `json:"ts"`
	ClientID  string    `json:"client_id"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"user_agent"`
	Path      string    `json:"path"`
	Action    string    `json:"action"`
}

// ClientSummary is one client's recent activity.
type ClientSummary struct {
	ClientID  string            `json:"client_id"`
	IP        string            `json:"ip"`
	UserAgent string            `json:"user_agent"`
	Requests  uint64            `json:"requests"`
	FirstSeen time.Time         `json:"first_seen"`
	LastSeen  time.Time         `json:"last_seen"`
	ByAction  map[string]uint64 `json:"by_action"`
	RiskScore float64           `json:"risk_score"`
	PeakRisk  float64           `json:"peak_risk"`
	Reasons   []string          `json:"reasons"`
}

// ChainSummary is a group of clients the scorer found handing one crawl
// on from address to address, as a rotating botnet does.
type ChainSummary struct {
	ChainID  string        `json:"chain_id"`
	Clients  uint64        `json:"clients"`
	PeakRisk float64       `json:"peak_risk"`
	LastSeen time.Time     `json:"last_seen"`
	Members  []ChainMember `json:"members"`
}

// ChainMember is one client in a chain.
type ChainMember struct {
	ClientID  string  `json:"client_id"`
	IP        string  `json:"ip"`
	RiskScore float64 `json:"risk_score"`
}

// maxChainMembers caps how many members are listed per chain.
const maxChainMembers = 50

// Event is one request as stored.
type Event struct {
	Time       time.Time `json:"ts"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Action     string    `json:"action"`
	Rule       string    `json:"rule"`
	Monitored  string    `json:"monitored_rule,omitempty"`
	Status     uint16    `json:"status"`
	RiskScore  float64   `json:"risk_score"`
	RatePerMin float64   `json:"rate_per_minute"`
	DurationMS float64   `json:"duration_ms"`
	BytesOut   uint64    `json:"bytes_out"`
}

// ScorePoint is one score the scorer gave a client.
type ScorePoint struct {
	Time    time.Time `json:"ts"`
	Score   float64   `json:"score"`
	Reasons []string  `json:"reasons"`
}

// ClientDetail is everything we know about one client.
type ClientDetail struct {
	ClientSummary
	TLSHash     string `json:"tls_hash"`
	HeaderShape string `json:"header_shape"`
	// Contradictions names every way the client's requests disagreed with
	// the browser it claimed to be, such as headless or no_client_hints.
	Contradictions []string     `json:"contradictions"`
	Events         []Event      `json:"events"`
	Scores         []ScorePoint `json:"scores"`
}

// ErrNoData means there is nothing stored for what was asked.
var ErrNoData = errors.New("no data")

// ClickHouse runs the queries against a ClickHouse server.
type ClickHouse struct {
	conn driver.Conn
}

// New wraps an open connection.
func New(conn driver.Conn) *ClickHouse { return &ClickHouse{conn: conn} }

// Ping checks the connection.
func (c *ClickHouse) Ping(ctx context.Context) error { return c.conn.Ping(ctx) }

func params(ctx context.Context, p map[string]string) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithParameters(clickhouse.Parameters(p)))
}

func secs(d time.Duration) string { return strconv.FormatInt(int64(d.Seconds()), 10) }

// stepFor picks a bucket size that gives at most 100 points on a chart.
func stepFor(window time.Duration) time.Duration {
	for _, s := range []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour} {
		if window/s <= 100 {
			return s
		}
	}
	return 6 * time.Hour
}

// Overview summarises a tenant's traffic over the last window.
func (c *ClickHouse) Overview(ctx context.Context, tenantID string, window time.Duration) (*Overview, error) {
	step := stepFor(window)
	ctx = params(ctx, map[string]string{"tenant": tenantID, "window": secs(window), "step": secs(step),
		"canary": strconv.Itoa(int(fingerprint.FlagFollowsCanary))})
	const where = `tenant_id = {tenant:String} AND ts >= now64(3) - toIntervalSecond({window:UInt32})`

	o := &Overview{Window: window.String(), Step: step.String(), ByAction: map[string]uint64{}, Series: []Point{}, TopRules: []RuleCount{}, Monitored: []MonitoredRule{}}

	var qs []float64
	err := c.conn.QueryRow(ctx, `SELECT count(), uniqExact(client_id),
			countIf(bitAnd(client_flags, {canary:UInt16}) != 0),
			quantilesIf(0.5, 0.95, 0.99)(toFloat64(duration_ms), action = 'allow')
		FROM requests WHERE `+where).Scan(&o.Requests, &o.Clients, &o.CanaryHits, &qs)
	if err != nil {
		return nil, fmt.Errorf("overview totals: %w", err)
	}
	if len(qs) == 3 {
		o.LatencyP50, o.LatencyP95, o.LatencyP99 = finite(qs[0]), finite(qs[1]), finite(qs[2])
	}

	rows, err := c.conn.Query(ctx, `SELECT toStartOfInterval(ts, toIntervalSecond({step:UInt32})) AS t, action, count()
		FROM requests WHERE `+where+` GROUP BY t, action ORDER BY t, action`)
	if err != nil {
		return nil, fmt.Errorf("overview series: %w", err)
	}
	for rows.Next() {
		var p Point
		if err := rows.Scan(&p.Time, &p.Action, &p.Count); err != nil {
			rows.Close()
			return nil, fmt.Errorf("overview series: %w", err)
		}
		o.Series = append(o.Series, p)
		o.ByAction[p.Action] += p.Count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("overview series: %w", err)
	}

	rows, err = c.conn.Query(ctx, `SELECT rule, any(action), count() AS n FROM requests
		WHERE `+where+` AND rule != '' GROUP BY rule ORDER BY n DESC LIMIT 10`)
	if err != nil {
		return nil, fmt.Errorf("overview rules: %w", err)
	}
	for rows.Next() {
		var r RuleCount
		if err := rows.Scan(&r.Rule, &r.Action, &r.Count); err != nil {
			rows.Close()
			return nil, fmt.Errorf("overview rules: %w", err)
		}
		o.TopRules = append(o.TopRules, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("overview rules: %w", err)
	}

	rows, err = c.conn.Query(ctx, `SELECT monitored_rule, count() AS n, uniqExact(client_id) FROM requests
		WHERE `+where+` AND monitored_rule != '' GROUP BY monitored_rule ORDER BY n DESC LIMIT 20`)
	if err != nil {
		return nil, fmt.Errorf("overview monitored rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m MonitoredRule
		if err := rows.Scan(&m.Rule, &m.Requests, &m.Clients); err != nil {
			return nil, fmt.Errorf("overview monitored rules: %w", err)
		}
		o.Monitored = append(o.Monitored, m)
	}
	return o, rows.Err()
}

// Clients lists the riskiest and busiest clients over the last window.
func (c *ClickHouse) Clients(ctx context.Context, tenantID string, window time.Duration, limit int) ([]ClientSummary, error) {
	ctx = params(ctx, map[string]string{"tenant": tenantID, "window": secs(window)})
	// LIMIT takes a plain number; limit is an int, so formatting it in is safe.
	rows, err := c.conn.Query(ctx, `SELECT client_id, argMax(ip, ts), argMax(user_agent, ts), count(),
			min(ts), max(ts), sumMap(map(toString(action), toUInt64(1))), argMax(risk_score, ts), max(risk_score)
		FROM requests
		WHERE tenant_id = {tenant:String} AND ts >= now64(3) - toIntervalSecond({window:UInt32})
		GROUP BY client_id
		ORDER BY max(risk_score) DESC, count() DESC
		LIMIT `+strconv.Itoa(limit))
	if err != nil {
		return nil, fmt.Errorf("clients: %w", err)
	}
	defer rows.Close()

	out := []ClientSummary{}
	ids := []string{}
	for rows.Next() {
		var s ClientSummary
		var risk, peak float32
		if err := rows.Scan(&s.ClientID, &s.IP, &s.UserAgent, &s.Requests, &s.FirstSeen, &s.LastSeen, &s.ByAction, &risk, &peak); err != nil {
			return nil, fmt.Errorf("clients: %w", err)
		}
		s.RiskScore, s.PeakRisk, s.Reasons = float64(risk), float64(peak), []string{}
		out = append(out, s)
		ids = append(ids, s.ClientID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("clients: %w", err)
	}
	if len(ids) == 0 {
		return out, nil
	}

	// Add the newest score and reasons for each client, if it has been
	// scored. Scores are a separate table because not every client is.
	latest, err := c.latestScores(ctx, tenantID, ids, window)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if sp, ok := latest[out[i].ClientID]; ok {
			out[i].RiskScore, out[i].Reasons = sp.Score, sp.Reasons
		}
	}
	return out, nil
}

func (c *ClickHouse) latestScores(ctx context.Context, tenantID string, ids []string, window time.Duration) (map[string]ScorePoint, error) {
	ctx = params(ctx, map[string]string{"tenant": tenantID, "window": secs(window), "ids": arrayParam(ids)})
	rows, err := c.conn.Query(ctx, `SELECT client_id, max(ts), argMax(score, ts), argMax(reasons, ts) FROM client_scores
		WHERE tenant_id = {tenant:String} AND has({ids:Array(String)}, client_id) AND ts >= now64(3) - toIntervalSecond({window:UInt32})
		GROUP BY client_id`)
	if err != nil {
		return nil, fmt.Errorf("latest scores: %w", err)
	}
	defer rows.Close()
	out := map[string]ScorePoint{}
	for rows.Next() {
		var id string
		var sp ScorePoint
		var score float32
		if err := rows.Scan(&id, &sp.Time, &score, &sp.Reasons); err != nil {
			return nil, fmt.Errorf("latest scores: %w", err)
		}
		sp.Score = float64(score)
		out[id] = sp
	}
	return out, rows.Err()
}

// Client returns one client's summary over the last day, its latest
// requests and its score history.
func (c *ClickHouse) Client(ctx context.Context, tenantID, clientID string, limit int) (*ClientDetail, error) {
	const window = 24 * time.Hour
	ctx = params(ctx, map[string]string{"tenant": tenantID, "client": clientID, "window": secs(window)})
	const where = `tenant_id = {tenant:String} AND client_id = {client:String} AND ts >= now64(3) - toIntervalSecond({window:UInt32})`

	d := &ClientDetail{
		ClientSummary:  ClientSummary{ClientID: clientID, Reasons: []string{}},
		Contradictions: []string{},
		Events:         []Event{},
		Scores:         []ScorePoint{},
	}
	var risk, peak float32
	var flags uint16
	err := c.conn.QueryRow(ctx, `SELECT argMax(ip, ts), argMax(user_agent, ts), argMax(tls_hash, ts), argMax(header_shape, ts),
			groupBitOr(client_flags), count(), min(ts), max(ts), sumMap(map(toString(action), toUInt64(1))), argMax(risk_score, ts), max(risk_score)
		FROM requests WHERE `+where).
		Scan(&d.IP, &d.UserAgent, &d.TLSHash, &d.HeaderShape, &flags, &d.Requests, &d.FirstSeen, &d.LastSeen, &d.ByAction, &risk, &peak)
	if err != nil {
		return nil, fmt.Errorf("client summary: %w", err)
	}
	if d.Requests == 0 {
		return nil, ErrNoData
	}
	d.RiskScore, d.PeakRisk = float64(risk), float64(peak)
	if names := fingerprint.Flags(flags).Names(); names != nil {
		d.Contradictions = names
	}

	rows, err := c.conn.Query(ctx, `SELECT ts, method, path, action, rule, monitored_rule, status, risk_score, rate_per_minute, duration_ms, bytes_out
		FROM requests WHERE `+where+` ORDER BY ts DESC LIMIT `+strconv.Itoa(limit))
	if err != nil {
		return nil, fmt.Errorf("client events: %w", err)
	}
	for rows.Next() {
		var e Event
		var rs, rate, dur float32
		if err := rows.Scan(&e.Time, &e.Method, &e.Path, &e.Action, &e.Rule, &e.Monitored, &e.Status, &rs, &rate, &dur, &e.BytesOut); err != nil {
			rows.Close()
			return nil, fmt.Errorf("client events: %w", err)
		}
		e.RiskScore, e.RatePerMin, e.DurationMS = float64(rs), float64(rate), float64(dur)
		d.Events = append(d.Events, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("client events: %w", err)
	}

	rows, err = c.conn.Query(ctx, `SELECT ts, score, reasons FROM client_scores WHERE `+where+` ORDER BY ts DESC LIMIT 200`)
	if err != nil {
		return nil, fmt.Errorf("client scores: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sp ScorePoint
		var score float32
		if err := rows.Scan(&sp.Time, &score, &sp.Reasons); err != nil {
			return nil, fmt.Errorf("client scores: %w", err)
		}
		sp.Score = float64(score)
		d.Scores = append(d.Scores, sp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("client scores: %w", err)
	}
	// Oldest first reads more naturally on a chart.
	sort.Slice(d.Scores, func(i, j int) bool { return d.Scores[i].Time.Before(d.Scores[j].Time) })
	if len(d.Scores) > 0 {
		last := d.Scores[len(d.Scores)-1]
		d.RiskScore, d.Reasons = last.Score, last.Reasons
	}
	return d, nil
}

// arrayParam formats strings as a ClickHouse array for a query parameter.
func arrayParam(items []string) string {
	b := []byte{'['}
	for i, s := range items {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '\'')
		for _, r := range []byte(s) {
			if r == '\'' || r == '\\' {
				b = append(b, '\\')
			}
			b = append(b, r)
		}
		b = append(b, '\'')
	}
	return string(append(b, ']'))
}

// finite turns the NaN ClickHouse returns for an empty set into zero, so
// it can be encoded as JSON.
func finite(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// Chains lists the hand-off chains seen in the window, largest first. A
// client counts toward the chain its latest score put it in.
func (c *ClickHouse) Chains(ctx context.Context, tenantID string, window time.Duration, limit int) ([]ChainSummary, error) {
	ctx = params(ctx, map[string]string{"tenant": tenantID, "window": secs(window)})
	// LIMIT and the member cap are ints, so formatting them in is safe.
	rows, err := c.conn.Query(ctx, `
WITH latest AS (
	SELECT client_id, argMax(chain_id, ts) AS chain, argMax(score, ts) AS score, max(ts) AS last
	FROM client_scores
	WHERE tenant_id = {tenant:String} AND ts >= now64(3) - toIntervalSecond({window:UInt32})
	GROUP BY client_id
	HAVING chain != ''
),
addresses AS (
	SELECT client_id, argMax(ip, ts) AS ip
	FROM requests
	WHERE tenant_id = {tenant:String} AND ts >= now64(3) - toIntervalSecond({window:UInt32})
		AND client_id IN (SELECT client_id FROM latest)
	GROUP BY client_id
)
SELECT chain, clients, peak, last_seen,
	arrayMap(m -> m.1, members), arrayMap(m -> m.2, members), arrayMap(m -> m.3, members)
FROM (
	SELECT chain, count() AS clients, max(score) AS peak, max(last) AS last_seen,
		groupArray(`+strconv.Itoa(maxChainMembers)+`)((l.client_id, a.ip, score)) AS members
	FROM latest AS l
	LEFT JOIN addresses AS a ON a.client_id = l.client_id
	GROUP BY chain
)
ORDER BY clients DESC, last_seen DESC
LIMIT `+strconv.Itoa(limit))
	if err != nil {
		return nil, fmt.Errorf("chains: %w", err)
	}
	defer rows.Close()

	out := []ChainSummary{}
	for rows.Next() {
		var (
			s      ChainSummary
			peak   float32
			ids    []string
			ips    []string
			scores []float32
		)
		if err := rows.Scan(&s.ChainID, &s.Clients, &peak, &s.LastSeen, &ids, &ips, &scores); err != nil {
			return nil, fmt.Errorf("chains: %w", err)
		}
		s.PeakRisk = float64(peak)
		for i := range ids {
			s.Members = append(s.Members, ChainMember{ClientID: ids[i], IP: ips[i], RiskScore: float64(scores[i])})
		}
		sort.Slice(s.Members, func(i, j int) bool { return s.Members[i].RiskScore > s.Members[j].RiskScore })
		out = append(out, s)
	}
	return out, rows.Err()
}

// minCohortAddresses leaves out fingerprints seen from only one or two
// addresses, which say nothing about spread.
const minCohortAddresses = 3

// Cohorts lists the fingerprints shared by the most addresses.
func (c *ClickHouse) Cohorts(ctx context.Context, tenantID string, window time.Duration, limit int) ([]Cohort, error) {
	ctx = params(ctx, map[string]string{"tenant": tenantID, "window": secs(window)})
	rows, err := c.conn.Query(ctx, `SELECT tls_hash, header_shape, user_agent,
			uniqExact(client_id), uniqExact(ip) AS addresses, count(), uniqExact(path),
			max(risk_score), countIf(action != 'allow') / count(), max(ts)
		FROM requests
		WHERE tenant_id = {tenant:String} AND ts >= now64(3) - toIntervalSecond({window:UInt32})
		GROUP BY tls_hash, header_shape, user_agent
		HAVING addresses >= `+strconv.Itoa(minCohortAddresses)+`
		ORDER BY addresses DESC
		LIMIT `+strconv.Itoa(limit))
	if err != nil {
		return nil, fmt.Errorf("cohorts: %w", err)
	}
	defer rows.Close()
	out := []Cohort{}
	for rows.Next() {
		var co Cohort
		var peak float32
		if err := rows.Scan(&co.TLSHash, &co.HeaderShape, &co.UserAgent, &co.Clients, &co.Addresses, &co.Requests,
			&co.Paths, &peak, &co.ActedShare, &co.LastSeen); err != nil {
			return nil, fmt.Errorf("cohorts: %w", err)
		}
		co.PeakRisk = float64(peak)
		co.ActedShare = finite(co.ActedShare)
		out = append(out, co)
	}
	return out, rows.Err()
}

// CanaryHits lists the latest requests that asked for a canary record,
// newest first.
func (c *ClickHouse) CanaryHits(ctx context.Context, tenantID string, window time.Duration, limit int) ([]CanaryHit, error) {
	ctx = params(ctx, map[string]string{
		"tenant": tenantID, "window": secs(window),
		"flag": strconv.Itoa(int(fingerprint.FlagFollowsCanary)),
	})
	rows, err := c.conn.Query(ctx, `SELECT ts, client_id, ip, user_agent, path, action
		FROM requests
		WHERE tenant_id = {tenant:String} AND ts >= now64(3) - toIntervalSecond({window:UInt32})
			AND bitAnd(client_flags, {flag:UInt16}) != 0
		ORDER BY ts DESC
		LIMIT `+strconv.Itoa(limit))
	if err != nil {
		return nil, fmt.Errorf("canary hits: %w", err)
	}
	defer rows.Close()
	out := []CanaryHit{}
	for rows.Next() {
		var h CanaryHit
		if err := rows.Scan(&h.Time, &h.ClientID, &h.IP, &h.UserAgent, &h.Path, &h.Action); err != nil {
			return nil, fmt.Errorf("canary hits: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
