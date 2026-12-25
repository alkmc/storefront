package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/alkmc/storefront/internal/event"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	// deadLetterPrefix is the broker's default errors.deadletterqueue.topic.name.prefix.
	deadLetterPrefix = "dlq."

	// setupTimeout bounds creating the topics and configuring the group.
	setupTimeout = 10 * time.Second
	// reconnectDelay separates sessions after a failure.
	reconnectDelay = 5 * time.Second
	// attemptTimeout and maxBackoff together stay well below the broker's 30s record lock.
	attemptTimeout = 5 * time.Second
	minBackoff     = time.Second
	maxBackoff     = 10 * time.Second
	// leaveTimeout keeps a hung broker from blocking shutdown.
	leaveTimeout = 5 * time.Second
)

type (
	// Handler applies one event, wrapping event.ErrUnprocessable when no retry can succeed.
	Handler func(context.Context, event.Event) error

	// Consumer feeds product events to a handler through a Kafka share group.
	Consumer struct {
		brokers []string
		group   string
		handler Handler
		log     *slog.Logger
	}
)

// NewConsumer returns a Consumer that joins the group on Run.
func NewConsumer(brokers []string, group string, handler Handler, log *slog.Logger) *Consumer {
	return new(Consumer{brokers: brokers, group: group, handler: handler, log: log})
}

// Run consumes until ctx is canceled, replacing a failed client because it never adopts a recreated topic.
func (c *Consumer) Run(ctx context.Context) {
	for {
		err := c.consume(ctx)
		if ctx.Err() != nil {
			return
		}
		c.log.Error("kafka session failed", slog.Duration("retry_in", reconnectDelay), slog.Any("error", err))
		if err := pause(ctx, reconnectDelay); err != nil {
			return
		}
	}
}

// consume joins the group and settles records one by one until an error or cancellation.
func (c *Consumer) consume(ctx context.Context) error {
	if err := c.setup(ctx); err != nil {
		return fmt.Errorf("set up share group: %w", err)
	}
	clientCtx, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()
	client, err := kgo.NewClient(
		kgo.WithContext(clientCtx),
		kgo.SeedBrokers(c.brokers...),
		kgo.ConsumeTopics(Topic),
		kgo.ShareGroup(c.group),
		kgo.ShareMaxRecords(1),
		kgo.ShareMaxRecordsStrict(),
		kgo.ShareAckCallback(c.logAckErrors),
	)
	if err != nil {
		return fmt.Errorf("join share group: %w", err)
	}
	defer c.leave(ctx, client, abort)
	c.log.Info("consuming events", slog.String("topic", Topic), slog.String("group", c.group))

	for {
		fetches := client.PollRecords(ctx, 1)
		if err := fetches.Err(); err != nil {
			return fmt.Errorf("poll: %w", err)
		}
		for rec := range fetches.RecordsAll() {
			if err := c.settle(ctx, rec); err != nil {
				return err
			}
		}
	}
}

// setup creates both topics before the group, as a rejected record is lost without its dead-letter topic.
func (c *Consumer) setup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, setupTimeout)
	defer cancel()
	client, err := kgo.NewClient(kgo.SeedBrokers(c.brokers...))
	if err != nil {
		return err
	}
	defer client.Close()

	if err := ensureTopic(ctx, client, Topic); err != nil {
		return err
	}
	deadLetterTopic := deadLetterPrefix + c.group
	if err := ensureDeadLetterTopic(ctx, client, deadLetterTopic); err != nil {
		return err
	}
	return configureGroup(ctx, client, c.group, deadLetterTopic)
}

// settle acks the record once its fate is known, while leaving the group releases an unsettled one.
func (c *Consumer) settle(ctx context.Context, rec *kgo.Record) error {
	if err := c.process(ctx, rec); err != nil {
		if !errors.Is(err, event.ErrUnprocessable) {
			return err
		}
		c.log.Error("event rejected to the dead-letter topic", recordAttrs(rec, err)...)
		rec.Ack(kgo.AckReject)
		return nil
	}

	rec.Ack(kgo.AckAccept)
	return nil
}

// process retries under a renewed lock, because a released record returns at once and uses up its deliveries.
func (c *Consumer) process(ctx context.Context, rec *kgo.Record) error {
	e, err := event.Decode(rec.Value)
	if err != nil {
		return err
	}
	for backoff := minBackoff; ; backoff = min(backoff*2, maxBackoff) {
		if err := c.attempt(ctx, e); err != nil {
			if errors.Is(err, event.ErrUnprocessable) || ctx.Err() != nil {
				return err
			}
			c.log.Error("event processing failed, retrying", recordAttrs(rec, err)...)
			if err := pause(ctx, backoff); err != nil {
				return err
			}
			rec.Ack(kgo.AckRenew)
			continue
		}

		return nil
	}
}

// attempt bounds the handler, so a hung dependency cannot outlast the record's lock.
func (c *Consumer) attempt(ctx context.Context, e event.Event) error {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	return c.handler(ctx, e)
}

// leave aborts requests a hung broker left unanswered, because Close waits for them even after the timeout.
func (c *Consumer) leave(ctx context.Context, client *kgo.Client, abort context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveTimeout)
	defer cancel()
	if err := client.LeaveGroupContext(ctx); err != nil {
		c.log.Warn("leave share group failed", slog.Any("error", err))
	}
	abort()
	client.Close()
}

// logAckErrors is the only place that sees a refused ack, after which the broker redelivers the record.
func (c *Consumer) logAckErrors(_ *kgo.Client, results kgo.ShareAckResults) {
	if err := results.Error(); err != nil {
		c.log.Error("share ack failed", slog.Any("error", err))
	}
}

// header returns the value of the first header with the key, or "" without one.
func header(rec *kgo.Record, key string) string {
	for _, h := range rec.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

func recordAttrs(rec *kgo.Record, err error) []any {
	return []any{
		slog.String("event_id", header(rec, headerMessageID)),
		slog.String("event_type", header(rec, headerEventType)),
		slog.Int64("offset", rec.Offset),
		slog.Any("error", err),
	}
}

// pause sleeps for the full d unless ctx is canceled.
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
