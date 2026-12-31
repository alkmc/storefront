// Package inventory projects product events into the consumer's own view of stock and sales.
package inventory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alkmc/storefront/internal/event"
	"github.com/alkmc/storefront/internal/inventory/db"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// SQLSTATE classes that depend only on the event's data, so a retry fails the same way.
	classDataException       = "22"
	classIntegrityConstraint = "23"
)

// Projector is an idempotent consumer whose inbox of processed event ids makes a redelivery a no-op.
type Projector struct {
	queries *db.Queries
}

// NewProjector returns a Projector that writes through the pool.
func NewProjector(pool *pgxpool.Pool) *Projector {
	return new(Projector{queries: db.New(pool)})
}

// Apply records event ids and updates the projection in one transaction, so all events apply or none does.
func (p *Projector) Apply(ctx context.Context, events []event.Event) error {
	batch := p.queries.ApplyEvents(ctx, applyParams(events))
	if err := batch.Close(); err != nil {
		if isDataError(err) {
			return fmt.Errorf("%w: apply events: %w", event.ErrUnprocessable, err)
		}
		return fmt.Errorf("apply events: %w", err)
	}
	return nil
}

// applyParams orders events by product, so consumers that lock the same rows do not deadlock.
func applyParams(events []event.Event) []db.ApplyEventsParams {
	params := make([]db.ApplyEventsParams, len(events))
	for i, e := range events {
		params[i] = db.ApplyEventsParams{
			EventID:   e.EventID,
			ProductID: e.ProductID,
			Version:   e.Version,
			Stock:     e.Stock,
			Quantity:  e.Quantity,
			Deleted:   e.Type == event.TypeDeleted,
		}
	}
	slices.SortFunc(params, func(a, b db.ApplyEventsParams) int {
		return a.ProductID.Compare(b.ProductID)
	})
	return params
}

// isDataError reports a failure that no retry can fix.
func isDataError(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && (strings.HasPrefix(pgErr.Code, classDataException) ||
		strings.HasPrefix(pgErr.Code, classIntegrityConstraint))
}
