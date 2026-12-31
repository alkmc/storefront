//go:build integration

package bus

import (
	"testing"
	"time"

	"github.com/alkmc/storefront/internal/bus/kafkatest"
	"github.com/alkmc/storefront/internal/event"
	"github.com/google/go-cmp/cmp"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	// receiveTimeout fails a test instead of blocking until the binary times out.
	receiveTimeout = 15 * time.Second
	// recoveryTimeout fails a recovery that never comes instead of blocking until the binary times out.
	recoveryTimeout = 30 * time.Second
	// publishTimeout matches the OUTBOX_PUBLISH_TIMEOUT default.
	publishTimeout = 2 * time.Second
	// publishOverrun is how far past its deadline an attempt may return before the relay's tx is at risk.
	publishOverrun = time.Second
	// recoveryPollInterval paces retries while the broker recovers.
	recoveryPollInterval = 100 * time.Millisecond
)

// TestPublisher shares one broker, so its scenarios run in order and the topic reader goes first.
func TestPublisher(t *testing.T) {
	t.Parallel()
	b := kafkatest.Run(t)

	t.Run("writes payload and headers", func(t *testing.T) {
		pub := connectPublisher(t, b)
		want := testRecord(event.TypePurchased)
		if err := publishOne(t.Context(), pub, want); err != nil {
			t.Fatalf("publish: %v", err)
		}

		rec := b.First(t, Topic, receiveTimeout)
		if rec == nil {
			t.Fatal("no record in the topic")
		}
		if got := string(rec.Value); got != string(want.Payload) {
			t.Errorf("payload = %s, want %s", got, want.Payload)
		}
		wantHeaders := []kgo.RecordHeader{
			{Key: "message-id", Value: []byte(want.MessageID.String())},
			{Key: "event-type", Value: []byte(want.Type)},
		}
		if diff := cmp.Diff(wantHeaders, rec.Headers); diff != "" {
			t.Errorf("headers mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("recreates a lost topic", func(t *testing.T) {
		pub := connectPublisher(t, b)
		waitPublishSucceeds(t, pub)
		b.DeleteTopic(t, Topic)
		waitPublishSucceeds(t, pub)
	})
}

// connectPublisher returns a connected Publisher that is closed on cleanup.
func connectPublisher(t *testing.T, b *kafkatest.Broker) *Publisher {
	t.Helper()
	pub := NewPublisher([]string{b.Addr})
	t.Cleanup(pub.Close)
	if err := pub.Connect(t.Context()); err != nil {
		t.Fatalf("connect publisher: %v", err)
	}
	return pub
}

// waitPublishSucceeds runs the relay's connect and publish until the broker stores a record.
func waitPublishSucceeds(t *testing.T, pub *Publisher) {
	t.Helper()
	deadline := time.Now().Add(recoveryTimeout)
	for {
		start := time.Now()
		err := connectAndPublish(t.Context(), pub, testRecord(event.TypeCreated), publishTimeout)
		if took := time.Since(start); took > publishTimeout+publishOverrun {
			t.Fatalf("attempt took %v, want at most %v: %v", took, publishTimeout+publishOverrun, err)
		}
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("publish still failing after %v: %v", recoveryTimeout, err)
		}
		time.Sleep(recoveryPollInterval)
	}
}
