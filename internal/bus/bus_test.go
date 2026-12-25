package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/event"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const (
	// hungTimeout bounds one publish attempt to a broker that never answers.
	hungTimeout = 200 * time.Millisecond
	// slack covers closing the dropped client, which takes up to a second against the fake broker.
	slack = 3 * time.Second
	// hungAttempts reaches the third use of a publisher, where a client kept after a timeout would stall.
	hungAttempts = 3
	// oversizedBytes exceeds the client's 1 MB batch limit, so the record never reaches a broker.
	oversizedBytes = 2 << 20
)

// TestPublisher_PublishBeforeConnectIsRetryable keeps rows pending while the broker has never been reached.
func TestPublisher_PublishBeforeConnectIsRetryable(t *testing.T) {
	err := NewPublisher([]string{"127.0.0.1:9092"}).Publish(t.Context(), event.Record{})
	if err == nil || errors.Is(err, event.ErrUndeliverable) {
		t.Fatalf("err = %v, want a transient error so the relay retries", err)
	}
}

// TestPublisher_ConnectKeepsLiveClient pins the relay's connect before every drain to a no-op.
func TestPublisher_ConnectKeepsLiveClient(t *testing.T) {
	t.Parallel()
	pub := fakePublisher(t, fakeBroker(t))
	if err := pub.Connect(t.Context()); err != nil {
		t.Fatalf("first connect: %v", err)
	}
	first := pub.client
	if err := pub.Connect(t.Context()); err != nil {
		t.Fatalf("second connect: %v", err)
	}
	if pub.client != first {
		t.Fatal("second connect replaced a live client")
	}
}

// TestPublisher_OversizedRecordIsPoison pins that the client outlives a record it refuses to send.
func TestPublisher_OversizedRecordIsPoison(t *testing.T) {
	t.Parallel()
	pub := fakePublisher(t, fakeBroker(t))
	oversized := testRecord(event.TypeCreated)
	oversized.Payload = make([]byte, oversizedBytes)

	err := connectAndPublish(t.Context(), pub, oversized, slack)
	if !errors.Is(err, event.ErrUndeliverable) {
		t.Fatalf("publish oversized = %v, want ErrUndeliverable", err)
	}
	if err := pub.Publish(t.Context(), testRecord(event.TypeCreated)); err != nil {
		t.Fatalf("publish after poison: %v", err)
	}
}

// TestPublisher_HungBrokerIsBounded pins that attempts end in time, because the relay's tx waits on them.
func TestPublisher_HungBrokerIsBounded(t *testing.T) {
	t.Parallel()
	broker := fakeBroker(t)
	pub := fakePublisher(t, broker)
	if err := attempt(t, pub, slack); err != nil {
		t.Fatalf("publish before the hang: %v", err)
	}

	resume := hang(t, broker)
	for i := range hungAttempts {
		if err := attempt(t, pub, hungTimeout); err == nil || errors.Is(err, event.ErrUndeliverable) {
			t.Errorf("attempt %d on a hung broker = %v, want a retryable error", i, err)
		}
	}
	resume()
	if err := attempt(t, pub, slack); err != nil {
		t.Fatalf("publish after the hang: %v", err)
	}
}

// fakeBroker starts an in-memory broker that is closed on cleanup.
func fakeBroker(t *testing.T) *kfake.Cluster {
	t.Helper()
	broker, err := kfake.NewCluster(kfake.NumBrokers(1))
	if err != nil {
		t.Fatalf("start fake broker: %v", err)
	}
	t.Cleanup(broker.Close)
	return broker
}

// fakePublisher returns a Publisher for broker that is closed on cleanup.
func fakePublisher(t *testing.T, broker *kfake.Cluster) *Publisher {
	t.Helper()
	pub := NewPublisher(broker.ListenAddrs())
	t.Cleanup(pub.Close)
	return pub
}

// hang keeps connections open without answering any request until resume is called or the test ends.
func hang(t *testing.T, broker *kfake.Cluster) (resume func()) {
	t.Helper()
	resumed := make(chan struct{})
	resume = sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(resume)
	broker.Control(func(req kmsg.Request) (kmsg.Response, error, bool) {
		<-resumed
		return req.ResponseKind(), nil, false
	})
	return resume
}

// attempt fails the test once a connect and publish outlasts timeout plus slack, even if it never returns.
func attempt(t *testing.T, pub *Publisher, timeout time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- connectAndPublish(t.Context(), pub, testRecord(event.TypeCreated), timeout) }()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout + slack):
		t.Fatalf("attempt still running after %v", timeout+slack)
		return nil
	}
}

// connectAndPublish makes one attempt under a single deadline, like the relay does.
func connectAndPublish(ctx context.Context, pub *Publisher, rec event.Record, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := pub.Connect(ctx); err != nil {
		return err
	}
	return pub.Publish(ctx, rec)
}

func testRecord(eventType string) event.Record {
	return event.Record{
		MessageID: uuid.NewV7(),
		Type:      eventType,
		Payload:   []byte(`{"quantity":2}`),
	}
}
