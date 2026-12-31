// Package outbox stores events in the caller's TX and relays them to the message broker.
package outbox

import (
	"context"
	"log/slog"
	"time"

	"github.com/alkmc/storefront/internal/event"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// minBackoff is the relay's wait after the first failed drain, doubled on each further failure.
	minBackoff = time.Second
	// maxBackoff caps that wait, so events leave soon after a long outage ends.
	maxBackoff = 10 * time.Second
)

type (
	// drainer claims, publishes, and settles a batch of pending rows, reporting whether the claim was full.
	drainer interface {
		DrainBatch(ctx context.Context,
			publish func(context.Context, []event.Record) []error,
		) (published int, morePending bool, err error)
	}
	// publisher connects to the broker and sends it a batch of outbox records, with one result for each.
	publisher interface {
		Connect(context.Context) error
		Publish(context.Context, []event.Record) []error
	}

	// Config tunes the relay's batching, waiting, and publish behavior.
	Config struct {
		BatchSize      int
		PollInterval   time.Duration
		PublishTimeout time.Duration
		MaxAttempts    int
	}
	// Relay polls the outbox and drains it to the publisher.
	Relay struct {
		store     drainer
		publisher publisher
		cfg       Config
		log       *slog.Logger
	}
)

// New returns a Relay that drains the pool's outbox per the given config.
func New(
	pool *pgxpool.Pool, pub publisher, cfg Config, log *slog.Logger,
) *Relay {
	return new(Relay{
		store:     newStore(pool, cfg, log),
		publisher: pub,
		cfg:       cfg,
		log:       log,
	})
}

// Run drains the outbox until ctx is canceled, backing off when draining fails.
func (r *Relay) Run(ctx context.Context) error {
	backoff := minBackoff
	for {
		published, morePending, err := r.drain(ctx)
		if ctx.Err() != nil {
			return nil
		}

		if err != nil {
			r.log.Error("outbox drain failed",
				slog.Int("published", published), slog.Any("error", err))
			pause(ctx, backoff)
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		backoff = minBackoff
		if !morePending {
			pause(ctx, r.cfg.PollInterval)
		}
	}
}

// drain connects first, so no claim tx waits on a dial.
func (r *Relay) drain(ctx context.Context) (published int, morePending bool, err error) {
	if err := r.connectWithTimeout(ctx); err != nil {
		return 0, false, err
	}
	return r.store.DrainBatch(ctx, r.publishWithTimeout)
}

// connectWithTimeout bounds a dial by PublishTimeout, so an unresponsive broker can't hang the relay.
func (r *Relay) connectWithTimeout(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.PublishTimeout)
	defer cancel()
	return r.publisher.Connect(ctx)
}

// publishWithTimeout keeps a hung broker from pinning the relay's claim tx.
func (r *Relay) publishWithTimeout(ctx context.Context, records []event.Record) []error {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.PublishTimeout)
	defer cancel()
	return r.publisher.Publish(ctx, records)
}

// pause sleeps for d and returns early when ctx is canceled.
func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
