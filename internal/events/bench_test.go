package events

import (
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
)

func benchEvent() Event {
	return Event{
		Time: time.Now(), ProxyID: "proxy-a", TenantID: "default", ClientID: "3f9a1c0b7d2e4a6f8b1c3d5e",
		IP: "203.0.113.7", Method: "GET", Path: "/api/products/7",
		UserAgent:   "Mozilla/5.0 (X11; Linux x86_64) Chrome/131.0",
		HeaderShape: "a1b2c3d4e5f6", Action: "allow", PolicyVersion: 3,
		RatePerMinute: 12, Status: 200, BytesOut: 312, DurationMS: 0.42,
	}
}

// BenchmarkKafkaEmit is the cost a request pays to send its event when
// the brokers keep up.
func BenchmarkKafkaEmit(b *testing.B) {
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(8, "events"))
	if err != nil {
		b.Fatal(err)
	}
	defer cluster.Close()
	k, err := NewKafka(KafkaConfig{Brokers: cluster.ListenAddrs(), Topic: "events"})
	if err != nil {
		b.Fatal(err)
	}
	defer k.client.Close()

	ev := benchEvent()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			k.Emit(ev)
		}
	})
}

// BenchmarkKafkaEmitBrokersDown is the same cost while no broker answers
// and the buffer is full, so every event is dropped. It must stay cheap,
// because that is when the proxy is often under the most load.
func BenchmarkKafkaEmitBrokersDown(b *testing.B) {
	k, err := NewKafka(KafkaConfig{Brokers: []string{"127.0.0.1:1"}, Topic: "events", Buffer: 1000})
	if err != nil {
		b.Fatal(err)
	}
	defer k.client.Close()

	ev := benchEvent()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			k.Emit(ev)
		}
	})
}
