// Package events ships a record of every request decision out of the proxy.
//
// The proxy never waits on this. Events go into a bounded buffer and are
// sent in batches by a background producer. If the pipeline falls behind,
// events are dropped and counted, because serving traffic matters more
// than recording it.
package events

import (
	"context"
	"encoding/json"
	"time"
)

// Event describes one request and what the proxy did with it.
type Event struct {
	Time          time.Time `json:"ts"`
	ProxyID       string    `json:"proxy_id"`
	TenantID      string    `json:"tenant_id"`
	ClientID      string    `json:"client_id"`
	IP            string    `json:"ip"`
	Method        string    `json:"method"`
	Path          string    `json:"path"`
	UserAgent     string    `json:"user_agent"`
	TLSHash       string    `json:"tls_hash"`
	HeaderShape   string    `json:"header_shape"`
	ClientFlags   uint16    `json:"client_flags"` // fingerprint.Flags: where the client contradicts its claimed browser
	Referer       bool      `json:"has_referer"`
	Action        string    `json:"action"`
	Rule          string    `json:"rule"`
	PolicyVersion int64     `json:"policy_version"`
	RatePerMinute float64   `json:"rate_per_minute"`
	RiskScore     float64   `json:"risk_score"`
	Status        int       `json:"status"`
	BytesOut      int64     `json:"bytes_out"`
	DurationMS    float64   `json:"duration_ms"`
}

// MarshalJSON writes the time in a form ClickHouse reads directly.
func (e Event) MarshalJSON() ([]byte, error) {
	type plain Event
	return json.Marshal(struct {
		plain
		Time string `json:"ts"`
	}{plain(e), e.Time.UTC().Format("2006-01-02 15:04:05.000")})
}

// Sink receives events. Emit must never block.
type Sink interface {
	Emit(e Event)
}

// Discard is a Sink that throws events away. It is used when no pipeline
// is configured.
type Discard struct{}

// Emit implements Sink.
func (Discard) Emit(Event) {}

// Runner is a Sink with a background loop that must be started.
type Runner interface {
	Sink
	Run(ctx context.Context) error
}
