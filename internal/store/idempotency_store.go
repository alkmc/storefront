package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"strconv"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/store/db"
	"github.com/jackc/pgx/v5"
)

// PurgeIdempotencyKeys deletes rows past their TTL and returns the count.
func (pg *Postgres) PurgeIdempotencyKeys(ctx context.Context) (int64, error) {
	n, err := pg.queries.PurgeIdempotencyKeys(ctx)
	if err != nil {
		return 0, mapDBError(err)
	}
	return n, nil
}

// createOrderIdempotent claims the key before the decrement so a duplicate replays instead of buying twice.
func (pg *Postgres) createOrderIdempotent(
	ctx context.Context, o domain.Order, idem domain.IdempotencyKey,
) (domain.Order, bool, error) {
	var replayed bool
	err := pg.withTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		claimed, err := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{
			UserID:           o.UserID,
			Key:              idem,
			RequestHash:      hashOrderRequest(o),
			ExpiresInSeconds: pg.idempotencyTTL.Seconds(),
		})
		if err != nil {
			return err
		}
		if claimed == 0 {
			o, replayed, err = replayIdempotent(ctx, q, o, idem)
			return err
		}

		if o, err = purchaseTx(ctx, tx, q, o); err != nil {
			return err
		}
		return q.LinkIdempotencyKey(ctx, db.LinkIdempotencyKeyParams{
			OrderID: &o.ID, UserID: o.UserID, Key: idem,
		})
	})
	if err != nil {
		return domain.Order{}, false, err
	}
	return o, replayed, nil
}

// replayIdempotent loads the committed order for a conflicting key and rejects a different payload.
func replayIdempotent(
	ctx context.Context, q *db.Queries, o domain.Order, idem domain.IdempotencyKey,
) (domain.Order, bool, error) {
	row, err := q.GetIdempotentOrder(ctx, db.GetIdempotentOrderParams{UserID: o.UserID, Key: idem})
	if err != nil {
		return domain.Order{}, false, err
	}
	if !bytes.Equal(row.RequestHash, hashOrderRequest(o)) {
		return domain.Order{}, false, domain.ErrIdempotencyMismatch
	}
	return toOrder(row.Order), true, nil
}

// hashOrderRequest fingerprints the payload to catch a reused key with a different body.
func hashOrderRequest(o domain.Order) []byte {
	sum := sha256.Sum256([]byte(o.ProductID.String() + "|" + strconv.FormatInt(o.Quantity, 10)))
	return sum[:]
}
