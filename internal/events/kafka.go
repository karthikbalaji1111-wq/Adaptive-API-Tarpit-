package events

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// KafkaConfig configures the Kafka producer. Redpanda speaks the same
// protocol, so this works with either.
type KafkaConfig struct {
	Brokers []string
	Topic   string
	// TLS, when set, encrypts connections to the brokers.
	TLS *tls.Config

	// Buffer is how many events may wait to be sent. When it is full new
	// events are dropped.
	Buffer int

	// Linger is how long to wait to fill a batch before sending it.
	Linger time.Duration

	Logger   *slog.Logger
	Registry prometheus.Registerer
}

// Kafka sends events to a Kafka topic.
type Kafka struct {
	client  *kgo.Client
	topic   string
	log     *slog.Logger
	sent    prometheus.Counter
	dropped *prometheus.CounterVec
}

// NewKafka connects a producer. It does not wait for the brokers to be
// reachable, so a proxy can start while Kafka is still coming up.
func NewKafka(cfg KafkaConfig) (*Kafka, error) {
	if len(cfg.Brokers) == 0 || cfg.Topic == "" {
		return nil, errors.New("events: brokers and topic are required")
	}
	if cfg.Buffer <= 0 {
		cfg.Buffer = 100_000
	}
	if cfg.Linger <= 0 {
		cfg.Linger = 50 * time.Millisecond
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	opts := []kgo.Opt{
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.DefaultProduceTopic(cfg.Topic),
		kgo.ProducerLinger(cfg.Linger),
		kgo.MaxBufferedRecords(cfg.Buffer),
		kgo.ProducerBatchCompression(kgo.ZstdCompression(), kgo.Lz4Compression(), kgo.NoCompression()),
		// Losing a few analytics events is fine. Waiting for every
		// replica would only slow the pipeline down.
		kgo.RequiredAcks(kgo.LeaderAck()),
		kgo.DisableIdempotentWrite(),
		kgo.RecordDeliveryTimeout(30 * time.Second),
	}
	if cfg.TLS != nil {
		opts = append(opts, kgo.DialTLSConfig(cfg.TLS))
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}

	k := &Kafka{
		client: client,
		topic:  cfg.Topic,
		log:    cfg.Logger,
		sent: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "tarpit", Name: "events_sent_total",
			Help: "Request events delivered to Kafka.",
		}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "tarpit", Name: "events_dropped_total",
			Help: "Request events that were not delivered, by reason.",
		}, []string{"reason"}),
	}
	if cfg.Registry != nil {
		cfg.Registry.MustRegister(k.sent, k.dropped)
	}
	return k, nil
}

// Emit queues an event. It returns at once whether or not there was room.
func (k *Kafka) Emit(e Event) {
	value, err := json.Marshal(e)
	if err != nil {
		k.dropped.WithLabelValues("encode").Inc()
		return
	}
	// Keying by client keeps each client's events in order on one
	// partition, which the scorer relies on for timing features.
	rec := &kgo.Record{Key: []byte(e.ClientID), Value: value}
	k.client.TryProduce(context.Background(), rec, k.delivered)
}

func (k *Kafka) delivered(_ *kgo.Record, err error) {
	switch {
	case err == nil:
		k.sent.Inc()
	case errors.Is(err, kgo.ErrMaxBuffered):
		k.dropped.WithLabelValues("buffer_full").Inc()
	default:
		k.dropped.WithLabelValues("delivery").Inc()
		k.log.Debug("event delivery failed", "err", err)
	}
}

// Run waits for ctx to end, then flushes what is buffered and closes.
func (k *Kafka) Run(ctx context.Context) error {
	<-ctx.Done()
	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := k.client.Flush(flushCtx); err != nil {
		k.log.Warn("could not flush all events before shutdown", "err", err)
	}
	k.client.Close()
	return nil
}

// EnsureTopic creates the event topic if it does not exist yet. Consumers
// such as ClickHouse may only look for new topics every few minutes, so
// creating it up front means events flow from the very first request.
func EnsureTopic(ctx context.Context, brokers []string, tlsCfg *tls.Config, topic string, partitions int32, replicas int16) error {
	opts := []kgo.Opt{kgo.SeedBrokers(brokers...)}
	if tlsCfg != nil {
		opts = append(opts, kgo.DialTLSConfig(tlsCfg))
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return fmt.Errorf("events: %w", err)
	}
	defer client.Close()

	_, err = kadm.NewClient(client).CreateTopic(ctx, partitions, replicas, nil, topic)
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create topic %s: %w", topic, err)
	}
	return nil
}
