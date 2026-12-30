//go:build integration

package store

import (
	"errors"
	"testing"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/google/go-cmp/cmp"
)

func TestPostgres_Restock_SoldOutProductSellsAgain(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()

	productID := seedProduct(t, storage, 1)
	buyer := domain.UserID(uuid.NewV7())
	purchaseOrder(t, storage, buyer, productID)

	got, replayed, err := storage.Restock(ctx, testRestock(uuid.NewV7(), productID, 5))
	if err != nil {
		t.Fatalf("restock: %v", err)
	}
	if replayed {
		t.Error("first call must not be a replay")
	}
	want := domain.Product{
		ID: domain.ProductID(productID), Name: "Widget", Price: testMoney(1000), Stock: 5, Version: 3,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("restocked product mismatch (-want +got):\n%s", diff)
	}

	purchaseOrder(t, storage, buyer, productID)
	if s := productStock(t, storage, productID); s != 4 {
		t.Errorf("stock %d, want 4", s)
	}
}

func TestPostgres_Restock_ReplayReturnsCurrentProduct(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()

	productID := seedProduct(t, storage, 0)
	req := restockProduct(t, storage, uuid.NewV7(), productID, 5)
	purchaseOrder(t, storage, domain.UserID(uuid.NewV7()), productID)

	got, replayed, err := storage.Restock(ctx, req)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if !replayed {
		t.Error("second call with the same key must replay")
	}
	if got.Stock != 4 {
		t.Errorf("replayed stock %d, want 4 (current, not the original 5)", got.Stock)
	}
	if s := productStock(t, storage, productID); s != 4 {
		t.Errorf("stock %d, want 4 (single restock)", s)
	}
	if rows := outboxState(t, storage); len(rows) != 3 {
		t.Errorf("got %d outbox rows, want 3 (created, restocked, purchased)", len(rows))
	}
}

func TestPostgres_Restock_KeepsConcurrentSales(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()

	const calls = 10
	productID := seedProduct(t, storage, calls)

	inParallel(calls, func() {
		if _, _, err := storage.Restock(ctx, testRestock(uuid.NewV7(), productID, 3)); err != nil {
			t.Errorf("concurrent Restock: %v", err)
			return
		}
		if _, _, err := storage.CreateOrder(
			ctx, testOrder(uuid.NewV7(), productID, 1), freshIdem(),
		); err != nil {
			t.Errorf("concurrent CreateOrder: %v", err)
		}
	})

	if s := productStock(t, storage, productID); s != 30 {
		t.Errorf("stock %d, want 30 (10 + 10*3 - 10)", s)
	}
}

func TestPostgres_Restock_IdempotencyMismatch(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()

	productID := seedProduct(t, storage, 5)
	otherID := seedProduct(t, storage, 5)
	userID := uuid.NewV7()

	restockKey := restockProduct(t, storage, userID, productID, 2).IdempotencyKey
	orderKey := freshIdem()
	if _, _, err := storage.CreateOrder(ctx, testOrder(userID, productID, 1), orderKey); err != nil {
		t.Fatalf("order: %v", err)
	}

	tests := []struct {
		name      string
		key       domain.IdempotencyKey
		productID uuid.UUID
		quantity  int64
	}{
		{
			name:      "different quantity",
			key:       restockKey,
			productID: productID,
			quantity:  3,
		},
		{
			name:      "different product",
			key:       restockKey,
			productID: otherID,
			quantity:  2,
		},
		{
			name:      "key of an order",
			key:       orderKey,
			productID: productID,
			quantity:  1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := testRestock(userID, tt.productID, tt.quantity)
			req.IdempotencyKey = tt.key

			if _, _, err := storage.Restock(ctx, req); !errors.Is(err, domain.ErrIdempotencyMismatch) {
				t.Errorf("got %v, want domain.ErrIdempotencyMismatch", err)
			}
		})
	}

	if s := productStock(t, storage, productID); s != 6 {
		t.Errorf("stock %d, want 6 (5 + 2 - 1, mismatches change nothing)", s)
	}
	if s := productStock(t, storage, otherID); s != 5 {
		t.Errorf("other product stock %d, want 5", s)
	}
}

func TestPostgres_Restock_MissingProductLeavesKeyFree(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()

	req := testRestock(uuid.NewV7(), uuid.NewV7(), 2)
	if _, _, err := storage.Restock(ctx, req); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("got %v, want domain.ErrNotFound", err)
	}

	req.ProductID = domain.ProductID(seedProduct(t, storage, 0))
	if _, _, err := storage.Restock(ctx, req); err != nil {
		t.Fatalf("a failed restock kept its key: %v", err)
	}
}

func TestPostgres_Restock_ReplayAfterDelete(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()

	productID := seedProduct(t, storage, 0)
	req := restockProduct(t, storage, uuid.NewV7(), productID, 2)
	if err := storage.Delete(ctx, domain.ProductID(productID)); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, _, err := storage.Restock(ctx, req); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("got %v, want domain.ErrNotFound", err)
	}
}
