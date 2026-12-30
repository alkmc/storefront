//go:build integration

package store

import (
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/pg/pgtest"
)

const testIdempotencyTTL = time.Hour

func setupTestContainerDB(t *testing.T) *Postgres {
	t.Helper()
	return NewPostgres(pgtest.MigratedPool(t, pgtest.APIServer), testIdempotencyTTL)
}

func testMoney(amount int64) domain.Money {
	return domain.Money{MinorAmount: amount, Currency: domain.CurrencyPLN}
}

func testOrder(userID, productID uuid.UUID, qty int64) domain.Order {
	return domain.Order{
		ID:        domain.OrderID(uuid.NewV7()),
		UserID:    domain.UserID(userID),
		ProductID: domain.ProductID(productID),
		Quantity:  qty,
	}
}

// testRestock builds a restock request with a unique idempotency key.
func testRestock(userID, productID uuid.UUID, qty int64) domain.RestockRequest {
	return domain.RestockRequest{
		UserID:         domain.UserID(userID),
		ProductID:      domain.ProductID(productID),
		Quantity:       qty,
		IdempotencyKey: freshIdem(),
	}
}

// freshIdem returns a unique idempotency key so independent requests never collide.
func freshIdem() domain.IdempotencyKey {
	return domain.IdempotencyKey(uuid.NewV7().String())
}

// seedProduct saves a product with the given stock and returns its id.
func seedProduct(t *testing.T, storage *Postgres, stock int64) uuid.UUID {
	t.Helper()
	id := uuid.NewV7()
	if _, err := storage.Save(
		t.Context(), domain.Product{ID: domain.ProductID(id), Name: "Widget", Price: testMoney(1000), Stock: stock},
	); err != nil {
		t.Fatalf("seed product: %v", err)
	}
	return id
}

// restockProduct adds units to the product and returns the request so a test can replay it.
func restockProduct(
	t *testing.T, storage *Postgres, userID, productID uuid.UUID, qty int64,
) domain.RestockRequest {
	t.Helper()
	req := testRestock(userID, productID, qty)
	if _, _, err := storage.Restock(t.Context(), req); err != nil {
		t.Fatalf("restock product: %v", err)
	}
	return req
}

// productStock reloads the product and returns its current stock.
func productStock(t *testing.T, storage *Postgres, id uuid.UUID) int64 {
	t.Helper()
	got, err := storage.FindByID(t.Context(), domain.ProductID(id))
	if err != nil {
		t.Fatalf("reload product: %v", err)
	}
	return got.Stock
}

// inParallel releases n calls of fn at once and waits for them.
func inParallel(n int, fn func()) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-start
			fn()
		})
	}
	close(start)
	wg.Wait()
}
