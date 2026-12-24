package store

import (
	"context"
	"errors"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/store/db"
	"github.com/jackc/pgx/v5"
)

// FindOrder returns the order only when it belongs to userID, anything else is ErrNotFound.
func (pg *Postgres) FindOrder(
	ctx context.Context, userID domain.UserID, orderID domain.OrderID,
) (domain.Order, error) {
	row, err := pg.queries.GetOrder(ctx, db.GetOrderParams{ID: orderID, UserID: userID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Order{}, domain.ErrNotFound
		}
		return domain.Order{}, mapDBError(err)
	}

	return toOrder(row), nil
}

// FindOrders returns a keyset page of the user's own orders, newest first.
func (pg *Postgres) FindOrders(
	ctx context.Context, userID domain.UserID, cursor domain.Cursor, limit int,
) (domain.OrderPage, error) {
	rows, err := pg.listOrders(ctx, userID, cursor, int64(limit)+1)
	if err != nil {
		return domain.OrderPage{}, mapDBError(err)
	}

	orders := make([]domain.Order, 0, len(rows))
	for _, row := range rows {
		orders = append(orders, toOrder(row))
	}
	return orderPage(orders, limit), nil
}

// listOrders reads up to n of the user's orders, resuming after cursor when it is set.
func (pg *Postgres) listOrders(
	ctx context.Context, userID domain.UserID, cursor domain.Cursor, n int64,
) ([]db.Order, error) {
	if id, ok := cursor.After(); ok {
		return pg.queries.ListOrdersAfter(ctx, db.ListOrdersAfterParams{
			UserID: userID, ID: domain.OrderID(id), Limit: n,
		})
	}
	return pg.queries.ListOrders(ctx, db.ListOrdersParams{UserID: userID, Limit: n})
}

// toOrder converts an orders row to its domain form.
func toOrder(row db.Order) domain.Order {
	return domain.Order{
		ID:        row.ID,
		UserID:    row.UserID,
		ProductID: row.ProductID,
		Quantity:  row.Quantity,
		UnitPrice: domain.Money{MinorAmount: row.UnitPriceMinor, Currency: row.Currency},
		CreatedAt: row.CreatedAt,
	}
}

func orderPage(orders []domain.Order, limit int) domain.OrderPage {
	if len(orders) <= limit {
		return domain.OrderPage{Items: orders}
	}

	return domain.OrderPage{
		Items:   orders[:limit],
		HasMore: true,
	}
}
