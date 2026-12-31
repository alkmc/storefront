// Package bus carries product events over Kafka.
package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// Publish sends all records at once. The error at index i is for records[i], nil if it was stored.
func (p *Publisher) Publish(ctx context.Context, records []event.Record) []error {
	messages := make([]*kgo.Record, len(records))
	for i, r := range records {
		messages[i] = toMessage(r)
	}
	errs := make([]error, len(messages))
	for _, res := range p.client.ProduceSync(ctx, messages...) {
		errs[slices.Index(messages, res.Record)] = publishError(res.Err)
	}
	if slices.ContainsFunc(errs, needsReconnect) {
		p.Close()
	}
	return errs
}

// Close drops the client, so the next Connect redials.
func (p *Publisher) Close() {
	if p.client == nil {
		return
	}
	p.client.Close()
	p.client = nil
}

// publishError marks an oversized record as poison, which no retry can deliver.
func publishError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, kerr.MessageTooLarge) {
		return fmt.Errorf("%w: bus publish: %w", event.ErrUndeliverable, err)
	}
	return fmt.Errorf("bus publish: %w", err)
}

// needsReconnect reports an error that a new Connect may fix, as it also recreates a lost topic.
func needsReconnect(err error) bool {
	return err != nil && !errors.Is(err, event.ErrUndeliverable)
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
