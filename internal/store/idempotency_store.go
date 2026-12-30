package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"strconv"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/store/db"
)

// PurgeIdempotencyKeys deletes rows past their TTL and returns the count.
func (pg *Postgres) PurgeIdempotencyKeys(ctx context.Context) (int64, error) {
	n, err := pg.queries.PurgeIdempotencyKeys(ctx)
	if err != nil {
		return 0, mapDBError(err)
	}
	return n, nil
}

// claimKey reports false if the same payload already holds the key and fails if another one does.
func (pg *Postgres) claimKey(
	ctx context.Context, q *db.Queries, userID domain.UserID, idem domain.IdempotencyKey, hash []byte,
) (bool, error) {
	claimed, err := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{
		UserID:           userID,
		Key:              idem,
		RequestHash:      hash,
		ExpiresInSeconds: pg.idempotencyTTL.Seconds(),
	})
	if err != nil {
		return false, err
	}
	if claimed > 0 {
		return true, nil
	}

	stored, err := q.GetIdempotencyHash(ctx, db.GetIdempotencyHashParams{UserID: userID, Key: idem})
	if err != nil {
		return false, err
	}
	if !bytes.Equal(stored, hash) {
		return false, domain.ErrIdempotencyMismatch
	}
	return false, nil
}

// replayOrder loads the order that the key already created.
func replayOrder(
	ctx context.Context, q *db.Queries, userID domain.UserID, idem domain.IdempotencyKey,
) (domain.Order, error) {
	row, err := q.GetIdempotentOrder(ctx, db.GetIdempotentOrderParams{UserID: userID, Key: idem})
	if err != nil {
		return domain.Order{}, err
	}
	return toOrder(row), nil
}

// hashOrderRequest fingerprints the payload to catch a reused key with a different body.
func hashOrderRequest(o domain.Order) []byte {
	sum := sha256.Sum256([]byte(o.ProductID.String() + "|" + strconv.FormatInt(o.Quantity, 10)))
	return sum[:]
}
