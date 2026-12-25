// Package inventory projects product events into the consumer's own view of stock and sales.
package inventory

import (
	"context"
	"errors"
	"fmt"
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

// Apply records the event id and updates the projection in one statement, so both commit or neither does.
func (p *Projector) Apply(ctx context.Context, e event.Event) error {
	return applyErr(p.queries.ApplyEvent(ctx,
		db.ApplyEventParams{
			EventID:   e.EventID,
			ProductID: e.ProductID,
			Version:   e.Version,
			Stock:     e.Stock,
			Quantity:  e.Quantity,
			Deleted:   e.Type == event.TypeDeleted,
		}))
}

// applyErr marks failures caused by the event's own data as unprocessable and leaves the rest retryable.
func applyErr(err error) error {
	if err == nil {
		return nil
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && isDataError(pgErr.Code) {
		return fmt.Errorf("%w: apply event: %w", event.ErrUnprocessable, err)
	}
	return fmt.Errorf("apply event: %w", err)
}

func isDataError(code string) bool {
	return strings.HasPrefix(code, classDataException) || strings.HasPrefix(code, classIntegrityConstraint)
}
