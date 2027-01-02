package store

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/event"
	"github.com/alkmc/storefront/internal/store/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Save inserts the product and its created event in one tx.
func (pg *Postgres) Save(
	ctx context.Context, p domain.Product,
) (domain.Product, error) {
	err := pg.withTx(ctx, func(q *db.Queries) error {
		version, err := q.InsertProduct(ctx, db.InsertProductParams{
			ID:         p.ID,
			Name:       p.Name,
			PriceMinor: p.Price.MinorAmount,
			Currency:   p.Price.Currency,
			Stock:      p.Stock,
		})
		if err != nil {
			return err
		}
		p.Version = version
		return insertOutbox(ctx, q, event.New(event.TypeCreated, p))
	})
	if err != nil {
		return domain.Product{}, err
	}
	return p, nil
}

func (pg *Postgres) FindByID(
	ctx context.Context, id domain.ProductID,
) (domain.Product, error) {
	row, err := pg.queries.GetProduct(ctx, id)
	if err != nil {
		return domain.Product{}, mapDBError(mapNoRows(err))
	}

	return toProduct(row), nil
}

func (pg *Postgres) FindAll(
	ctx context.Context, cursor domain.Cursor, limit int,
) (domain.ProductPage, error) {
	rows, err := pg.listProducts(ctx, cursor, int64(limit)+1)
	if err != nil {
		return domain.ProductPage{}, mapDBError(err)
	}

	products := make([]domain.Product, 0, len(rows))
	for _, row := range rows {
		products = append(products, toProduct(row))
	}
	return productPage(products, limit), nil
}

// listProducts reads up to n products, resuming after cursor when it is set.
func (pg *Postgres) listProducts(ctx context.Context, cursor domain.Cursor, n int64) ([]db.Product, error) {
	if id, ok := cursor.After(); ok {
		return pg.queries.ListProductsAfter(ctx, db.ListProductsAfterParams{ID: domain.ProductID(id), Limit: n})
	}
	return pg.queries.ListProducts(ctx, n)
}

// Update rewrites the product and stores its updated event in one tx.
func (pg *Postgres) Update(
	ctx context.Context, p domain.Product,
) (domain.Product, error) {
	var updated domain.Product
	err := pg.withTx(ctx, func(q *db.Queries) error {
		row, err := q.UpdateProduct(ctx, db.UpdateProductParams{
			ID:         p.ID,
			Name:       p.Name,
			PriceMinor: p.Price.MinorAmount,
			Currency:   p.Price.Currency,
		})
		if err != nil {
			return mapNoRows(err)
		}
		updated = toProduct(row)
		return insertOutbox(ctx, q, event.New(event.TypeUpdated, updated))
	})
	if err != nil {
		return domain.Product{}, err
	}
	return updated, nil
}

// Restock adds units and stores the updated event in one tx, a known key only returns the current product.
func (pg *Postgres) Restock(
	ctx context.Context, req domain.RestockRequest,
) (domain.Product, bool, error) {
	var (
		p        domain.Product
		replayed bool
	)
	err := pg.withTx(ctx, func(q *db.Queries) error {
		claimed, err := pg.claimKey(ctx, q, req.UserID, req.IdempotencyKey, hashRestockRequest(req))
		if err != nil {
			return err
		}
		if !claimed {
			replayed = true
			row, err := q.GetProduct(ctx, req.ProductID)
			if err != nil {
				return mapNoRows(err)
			}
			p = toProduct(row)
			return nil
		}
		p, err = restockTx(ctx, q, req)
		return err
	})
	if err != nil {
		return domain.Product{}, false, err
	}
	return p, replayed, nil
}

// Delete removes the product and stores its deleted event in one tx.
func (pg *Postgres) Delete(ctx context.Context, id domain.ProductID) error {
	return pg.withTx(ctx, func(q *db.Queries) error {
		version, err := q.DeleteProduct(ctx, id)
		if err != nil {
			if isProductInUse(err) {
				return domain.ErrProductInUse
			}
			return mapNoRows(err)
		}
		deleted := domain.Product{ID: id, Version: version}
		return insertOutbox(ctx, q, event.New(event.TypeDeleted, deleted))
	})
}

// CreateOrder claims the key first, so a retry replays the order instead of buying twice.
func (pg *Postgres) CreateOrder(
	ctx context.Context, o domain.Order, idem domain.IdempotencyKey,
) (domain.Order, bool, error) {
	var (
		order    domain.Order
		replayed bool
	)

	if err := pg.withTx(ctx, func(q *db.Queries) error {
		claimed, err := pg.claimKey(ctx, q, o.UserID, idem, hashOrderRequest(o))
		if err != nil {
			return err
		}
		if !claimed {
			replayed = true
			order, err = replayOrder(ctx, q, o.UserID, idem)
			return err
		}

		order, err = purchaseTx(ctx, q, o, idem)
		return err
	}); err != nil {
		return domain.Order{}, false, err
	}

	return order, replayed, nil
}

// restockTx does the Restock writes within the caller's tx.
func restockTx(
	ctx context.Context, q *db.Queries, req domain.RestockRequest,
) (domain.Product, error) {
	row, err := q.AddStock(ctx, db.AddStockParams{ID: req.ProductID, Quantity: req.Quantity})
	if err != nil {
		return domain.Product{}, mapNoRows(err)
	}

	p := toProduct(row)
	if err := insertOutbox(ctx, q, event.New(event.TypeUpdated, p)); err != nil {
		return domain.Product{}, err
	}
	return p, nil
}

// purchaseTx does the CreateOrder writes within the caller's tx.
func purchaseTx(
	ctx context.Context, q *db.Queries, o domain.Order, idem domain.IdempotencyKey,
) (domain.Order, error) {
	row, err := q.PurchaseProduct(ctx, db.PurchaseProductParams{ID: o.ProductID, Quantity: o.Quantity})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Order{}, purchaseNoRowError(ctx, q, o.ProductID)
		}
		return domain.Order{}, err
	}

	p := toProduct(row)
	// the order snapshots the unit price returned by the decrement
	o.UnitPrice = p.Price
	o.CreatedAt, err = placeOrder(ctx, q, o, idem, event.NewPurchased(p, o.Quantity))
	if err != nil {
		return domain.Order{}, err
	}
	return o, nil
}

// placeOrder writes the order, its key link and its event in one statement to save round trips.
func placeOrder(
	ctx context.Context, q *db.Queries, o domain.Order, idem domain.IdempotencyKey, e event.Event,
) (time.Time, error) {
	payload, err := json.Marshal(&e)
	if err != nil {
		return time.Time{}, fmt.Errorf("marshal event: %w", err)
	}
	return q.PlaceOrder(ctx, db.PlaceOrderParams{
		ID:             o.ID,
		UserID:         o.UserID,
		ProductID:      o.ProductID,
		Quantity:       o.Quantity,
		UnitPriceMinor: o.UnitPrice.MinorAmount,
		Currency:       o.UnitPrice.Currency,
		Key:            idem,
		MessageID:      e.EventID,
		EventType:      e.Type,
		Payload:        payload,
	})
}

// insertOutbox needs the caller's tx, so the event commits with the change.
func insertOutbox(ctx context.Context, q *db.Queries, e event.Event) error {
	payload, err := json.Marshal(&e)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}
	if err := q.InsertOutbox(ctx, db.InsertOutboxParams{
		MessageID: e.EventID, EventType: e.Type, Payload: payload,
	}); err != nil {
		return fmt.Errorf("insert outbox: %w", err)
	}
	return nil
}

// purchaseNoRowError tells a missing product apart from insufficient stock.
func purchaseNoRowError(ctx context.Context, q *db.Queries, id domain.ProductID) error {
	exists, err := q.ProductExists(ctx, id)
	if err != nil {
		return err
	}
	if !exists {
		return domain.ErrNotFound
	}

	return domain.ErrInsufficientStock
}

// isProductInUse reports whether a delete was refused because an order still references the product.
func isProductInUse(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && (pgErr.Code == codeRestrictViolation || pgErr.Code == codeForeignKeyViolation)
}

// toProduct converts a products row to its domain form.
func toProduct(row db.Product) domain.Product {
	return domain.Product{
		ID:      row.ID,
		Name:    row.Name,
		Price:   domain.Money{MinorAmount: row.PriceMinor, Currency: row.Currency},
		Stock:   row.Stock,
		Version: row.Version,
	}
}

func productPage(products []domain.Product, limit int) domain.ProductPage {
	if len(products) <= limit {
		return domain.ProductPage{Items: products}
	}

	return domain.ProductPage{
		Items:   products[:limit],
		HasMore: true,
	}
}
