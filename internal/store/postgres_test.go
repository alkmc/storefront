//go:build integration

package store

import (
	"context"
	"testing"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/store/db"
	"github.com/jackc/pgx/v5"
)

func TestPostgres_CommitIgnoresCancellation(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	id := uuid.NewV7()

	err := storage.withTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		defer cancel()
		_, err := q.InsertProduct(ctx, db.InsertProductParams{
			ID: domain.ProductID(id), Name: "Widget", PriceMinor: 1000, Currency: domain.CurrencyPLN, Stock: 5,
		})
		return err
	})
	if err != nil {
		t.Fatalf("commit after cancellation: %v", err)
	}
	if s := productStock(t, storage, id); s != 5 {
		t.Errorf("stock %d, want 5", s)
	}
}
