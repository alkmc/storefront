// Package bus carries product events over Kafka.
package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alkmc/storefront/internal/event"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// metadataMinAge lets a failed publish time out promptly, because the client's default holds it for up to 5s.
const metadataMinAge = 100 * time.Millisecond

// Publisher emits outbox records to the product topic.
type Publisher struct {
	brokers []string
	client  *kgo.Client
}

// NewPublisher returns a Publisher that dials on Connect, so startup does not wait for the broker.
func NewPublisher(brokers []string) *Publisher {
	return new(Publisher{brokers: brokers})
}

// Connect opens a client and ensures the topic exists, unless a previous client is still in use.
func (p *Publisher) Connect(ctx context.Context) error {
	if p.client != nil {
		return nil
	}
	client, err := newProducer(p.brokers)
	if err != nil {
		return fmt.Errorf("bus connect: %w", err)
	}
	if err := ensureTopic(ctx, client, Topic); err != nil {
		client.Close()
		return fmt.Errorf("bus connect: %w", err)
	}
	p.client = client

	return nil
}

// Publish fails an oversized record as poison and drops the client on anything else, so Connect starts anew.
func (p *Publisher) Publish(ctx context.Context, r event.Record) error {
	if p.client == nil {
		return errors.New("bus publish: not connected")
	}
	err := p.client.ProduceSync(ctx, toMessage(r)).FirstErr()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, kerr.MessageTooLarge):
		return fmt.Errorf("%w: bus publish: %w", event.ErrUndeliverable, err)
	}
	p.Close()

	return fmt.Errorf("bus publish: %w", err)
}

// Close drops the client, so the next Connect redials.
func (p *Publisher) Close() {
	if p.client == nil {
		return
	}
	p.client.Close()
	p.client = nil
}

// newProducer allows cancellation, which bounds a publish to a hung broker but can duplicate the record.
func newProducer(brokers []string) (*kgo.Client, error) {
	return kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.DefaultProduceTopic(Topic),
		kgo.MetadataMinAge(metadataMinAge),
		kgo.AllowIdempotentProduceCancellation(),
	)
}

func toMessage(r event.Record) *kgo.Record {
	return &kgo.Record{
		Value: r.Payload,
		Headers: []kgo.RecordHeader{
			{Key: headerMessageID, Value: []byte(r.MessageID.String())},
			{Key: headerEventType, Value: []byte(r.Type)},
		},
	}
}
