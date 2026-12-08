package events

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestEventJSON(t *testing.T) {
	e := Event{Time: time.Date(2026, 3, 4, 5, 6, 7, 890_000_000, time.UTC), ClientID: "c", Status: 200}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `"ts":"2026-03-04 05:06:07.890"`) || strings.Count(s, `"ts"`) != 1 {
		t.Fatalf("bad time encoding: %s", s)
	}
	if !strings.Contains(s, `"client_id":"c"`) || !strings.Contains(s, `"status":200`) {
		t.Fatalf("fields missing: %s", s)
	}
}

func TestKafkaDeliversEvents(t *testing.T) {
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "events"))
	if err != nil {
		t.Fatal(err)
	}
	defer cluster.Close()

	reg := prometheus.NewRegistry()
	k, err := NewKafka(KafkaConfig{Brokers: cluster.ListenAddrs(), Topic: "events", Linger: time.Millisecond, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = k.Run(ctx); close(done) }()

	for i := 0; i < 20; i++ {
		k.Emit(Event{Time: time.Now(), ClientID: "client-1", Path: "/p", Status: 200})
	}
	cancel()
	<-done

	if n := testutil.ToFloat64(k.sent); n != 20 {
		t.Fatalf("sent = %v", n)
	}

	consumer, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...), kgo.ConsumeTopics("events"))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	readCtx, readCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer readCancel()

	got := 0
	for got < 20 {
		fetches := consumer.PollFetches(readCtx)
		if readCtx.Err() != nil {
			t.Fatalf("only read %d events", got)
		}
		fetches.EachRecord(func(r *kgo.Record) {
			if string(r.Key) != "client-1" {
				t.Errorf("record key = %q", r.Key)
			}
			got++
		})
	}
}

func TestKafkaDropsWhenBufferFull(t *testing.T) {
	// Point at a broker that does not exist, so nothing ever leaves.
	k, err := NewKafka(KafkaConfig{Brokers: []string{"127.0.0.1:1"}, Topic: "events", Buffer: 5})
	if err != nil {
		t.Fatal(err)
	}
	defer k.client.Close()

	start := time.Now()
	for i := 0; i < 50; i++ {
		k.Emit(Event{ClientID: "c"})
	}
	if time.Since(start) > time.Second {
		t.Fatal("Emit must not block when the buffer is full")
	}
	// Drops are reported through callbacks, so give them a moment to land.
	// Nearly all of the 45 events beyond the buffer should be dropped.
	deadline := time.Now().Add(2 * time.Second)
	for testutil.ToFloat64(k.dropped.WithLabelValues("buffer_full")) < 40 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := testutil.ToFloat64(k.dropped.WithLabelValues("buffer_full")); n < 40 {
		t.Fatalf("dropped = %v, want at least 40", n)
	}
}

func TestNewKafkaValidates(t *testing.T) {
	if _, err := NewKafka(KafkaConfig{}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestEnsureTopic(t *testing.T) {
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1))
	if err != nil {
		t.Fatal(err)
	}
	defer cluster.Close()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := EnsureTopic(ctx, cluster.ListenAddrs(), nil, "events", 3, 1); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
}

// The hand written encoding must match what encoding/json would write.
func TestAppendJSONMatchesEncodingJSON(t *testing.T) {
	type plain Event
	reference := func(e Event) []byte {
		b, err := json.Marshal(struct {
			plain
			Time string `json:"ts"`
		}{plain(e), e.Time.UTC().Format(timeLayout)})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, e := range []Event{
		{},
		{
			Time: time.Date(2026, 3, 4, 5, 6, 7, 890_000_000, time.FixedZone("x", 3600)), ProxyID: "p", TenantID: "t",
			ClientID: "c", IP: "2001:db8::1", Method: "GET", Path: "/a?b=<c>&d=\"e\"\\",
			UserAgent: "bad \xff utf8 \u2028 \u00e9 \t\n\r\x01 ok", TLSHash: "h", HeaderShape: "s", ClientFlags: 0x1234, Referer: true,
			Action: "deceive", Rule: "r", MonitoredRule: "m\"x", PolicyVersion: -3, RatePerMinute: 1e-7, RiskScore: 1e21,
			Status: 499, BytesOut: 1 << 40, DurationMS: 0.125,
		},
		{RatePerMinute: 123456.789, RiskScore: -0.000001, DurationMS: 12},
	} {
		var got, want map[string]any
		if err := json.Unmarshal(e.AppendJSON(nil), &got); err != nil {
			t.Fatalf("invalid JSON %s: %v", e.AppendJSON(nil), err)
		}
		if err := json.Unmarshal(reference(e), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %s\nwant %s", e.AppendJSON(nil), reference(e))
		}
	}
}

func TestAppendStringAndFloatMatchEncodingJSON(t *testing.T) {
	for _, s := range []string{"", "plain", "<a&b>", "q\"\\", "\x00\x1f\x7f", "bad \xff\xfe", "\u2028\u2029", "\u00e9漢字🙂", "\t\n\r\b\f"} {
		want, _ := json.Marshal(s)
		if got := appendString(nil, s); string(got) != string(want) {
			t.Errorf("%q: got %s want %s", s, got, want)
		}
	}
	for _, f := range []float64{0, 1, -1, 0.1, 1e-6, 1e-7, 123456789.125, 1e20, 1e21, 1.5e300, -2.5e-9} {
		want, _ := json.Marshal(f)
		if got := appendFloat(nil, f); string(got) != string(want) {
			t.Errorf("%v: got %s want %s", f, got, want)
		}
	}
}
