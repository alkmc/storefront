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
	// waiter blocks until an outbox wakeup or the poll timeout.
	waiter interface {
		Await(ctx context.Context, timeout time.Duration) error
		Close()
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
	// Relay drains the outbox to the publisher, woken by NOTIFY with a poll fallback.
	Relay struct {
		store     drainer
		listener  waiter
		publisher publisher
		cfg       Config
		log       *slog.Logger
	}
)

// New returns a Relay that drains the pool's outbox per the given config.
func New(pool *pgxpool.Pool, listener waiter, pub publisher, cfg Config, log *slog.Logger,
) *Relay {
	return new(Relay{
		store:     newStore(pool, cfg, log),
		listener:  listener,
		publisher: pub,
		cfg:       cfg,
		log:       log,
	})
}

// Run drains the outbox until ctx is canceled, backing off when draining fails.
// It owns the listener and closes it on return.
func (r *Relay) Run(ctx context.Context) error {
	defer r.listener.Close()

	backoff := minBackoff
	for {
		published, full, err := r.drain(ctx)
		if ctx.Err() != nil {
			return nil
		}

		switch {
		case err != nil:
			r.log.Error("outbox drain failed",
				slog.Int("published", published), slog.Any("error", err))
			// Sleep through NOTIFYs while backing off, or steady writes would set the retry pace.
			if err := pause(ctx, backoff); err != nil {
				return nil
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		case !full:
			// A full claim usually means more rows are waiting.
			if err := r.wait(ctx); err != nil {
				return nil
			}
		}
		backoff = minBackoff
	}
}

// wait blocks on a NOTIFY wakeup, falling back to a plain sleep when waiting fails.
func (r *Relay) wait(ctx context.Context) error {
	if err := r.listener.Await(ctx, r.cfg.PollInterval); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.log.Error("outbox wakeup failed", slog.Any("error", err))
		return pause(ctx, r.cfg.PollInterval)
	}
	return ctx.Err()
}

// drain connects first, so no claim tx waits on a dial.
func (r *Relay) drain(ctx context.Context) (published int, morePending bool, err error) {
	if err := r.connectWithTimeout(ctx); err != nil {
		return 0, false, err
	}
	return r.store.DrainBatch(ctx, r.publishWithTimeout)
}

// connectWithTimeout bounds a dial by PublishTimeout, so an unresponsive broker cannot hang the relay.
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

// pause sleeps for the full d unless ctx is canceled.
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
