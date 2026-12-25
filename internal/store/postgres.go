package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/store/db"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// A SQLSTATE code is 5 characters and the first 2 identify the error class.
	sqlStateLen      = 5
	sqlStateClassLen = 2
	// SQLSTATE classes that signal the database is temporarily unavailable.
	classConnectionException   = "08"
	classInsufficientResources = "53"
	classOperatorIntervention  = "57"
	classSystemError           = "58"
	// SQLSTATEs of a blocked delete.
	codeRestrictViolation   = "23001"
	codeForeignKeyViolation = "23503"
)

type Postgres struct {
	pool           *pgxpool.Pool
	queries        *db.Queries
	idempotencyTTL time.Duration
	log            *slog.Logger
}

// NewPostgres wraps an open connection pool in a Postgres store.
// idempotencyTTL is how long a stored order-creation result stays replayable.
func NewPostgres(pool *pgxpool.Pool, idempotencyTTL time.Duration, log *slog.Logger) *Postgres {
	return new(Postgres{pool: pool, queries: db.New(pool), idempotencyTTL: idempotencyTTL, log: log})
}

func (pg *Postgres) Ping(ctx context.Context) error {
	return pg.pool.Ping(ctx)
}

// withTx runs fn in a transaction and maps its error so no raw DB error leaks.
func (pg *Postgres) withTx(ctx context.Context, fn func(*db.Queries) error) error {
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return mapDBError(err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if err := fn(pg.queries.WithTx(tx)); err != nil {
		return mapDBError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return mapDBError(err)
	}
	return nil
}

// mapDBError tags connection-class failures as domain.ErrUnavailable.
func mapDBError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		if code := pgErr.Code; len(code) == sqlStateLen {
			switch code[:sqlStateClassLen] {
			case classConnectionException, classInsufficientResources,
				classOperatorIntervention, classSystemError:
				return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
			}
		}
		return err
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
	}
	return err
}
