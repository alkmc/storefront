//go:build integration

// Package kafkatest starts throwaway Kafka brokers for integration tests.
package kafkatest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/kafka"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// kafkaImage is Confluent 8.4, which ships the Kafka 4.4 that compose.yaml runs.
const kafkaImage = "confluentinc/confluent-local:8.4.1"

// Broker is a single-node cluster reachable at Addr.
type Broker struct {
	Addr string
}

// Run starts a broker and kills it on cleanup, because the module's start script ignores the stop signal.
func Run(t *testing.T) *Broker {
	t.Helper()
	container, err := kafka.Run(t.Context(), kafkaImage)
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container, testcontainers.StopTimeout(0)); err != nil {
			t.Logf("terminate kafka container: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("run kafka container: %v", err)
	}
	addrs, err := container.Brokers(t.Context())
	if err != nil {
		t.Fatalf("kafka address: %v", err)
	}
	return &Broker{Addr: addrs[0]}
}

// Client returns a client that is closed on cleanup.
func (b *Broker) Client(t *testing.T, opts ...kgo.Opt) *kgo.Client {
	t.Helper()
	c, err := kgo.NewClient(append(opts, kgo.SeedBrokers(b.Addr))...)
	if err != nil {
		t.Fatalf("create kafka client: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

// First returns the topic's first record, or nil when none arrives in time.
func (b *Broker) First(t *testing.T, topic string, timeout time.Duration) *kgo.Record {
	t.Helper()
	c := b.Client(t, kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	fetches := c.PollRecords(ctx, 1)
	if errors.Is(fetches.Err(), context.DeadlineExceeded) {
		return nil
	}
	if err := fetches.Err(); err != nil {
		t.Fatalf("consume from %s: %v", topic, err)
	}
	return fetches.Records()[0]
}

// DeleteTopic removes the topic with all its records.
func (b *Broker) DeleteTopic(t *testing.T, topic string) {
	t.Helper()
	if _, err := kadm.NewClient(b.Client(t)).DeleteTopic(t.Context(), topic); err != nil {
		t.Fatalf("delete topic %s: %v", topic, err)
	}
}
