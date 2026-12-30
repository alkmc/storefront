package httpapi

import (
	"context"

	"github.com/alkmc/storefront/internal/cache"
	"github.com/alkmc/storefront/internal/domain"
)

type nopCache struct{}

func (nopCache) Set(context.Context, string, domain.Product, cache.Entry) error { return nil }

func (nopCache) SetMissing(context.Context, string, cache.Entry) error { return nil }

func (nopCache) Get(context.Context, string) (cache.Entry, error) { return cache.Entry{}, nil }

func (nopCache) Invalidate(context.Context, string) error { return nil }

type stubProcessor struct {
	create      func(context.Context, domain.Product) (domain.Product, error)
	findByID    func(context.Context, domain.ProductID) (domain.Product, error)
	findAll     func(context.Context, domain.Cursor, int) (domain.ProductPage, error)
	update      func(context.Context, domain.Product) (domain.Product, error)
	delete      func(context.Context, domain.ProductID) error
	restock     func(context.Context, domain.RestockRequest) (domain.Product, bool, error)
	createOrder func(context.Context, domain.OrderRequest) (domain.Order, bool, error)

	findOrder  func(context.Context, domain.UserID, domain.OrderID) (domain.Order, error)
	findOrders func(context.Context, domain.UserID, domain.Cursor, int) (domain.OrderPage, error)
}

// failWith makes every call return err.
func (s *stubProcessor) failWith(err error) {
	s.create = func(context.Context, domain.Product) (domain.Product, error) { return domain.Product{}, err }
	s.findByID = func(context.Context, domain.ProductID) (domain.Product, error) { return domain.Product{}, err }
	s.findAll = func(context.Context, domain.Cursor, int) (domain.ProductPage, error) {
		return domain.ProductPage{}, err
	}
	s.update = func(context.Context, domain.Product) (domain.Product, error) { return domain.Product{}, err }
	s.delete = func(context.Context, domain.ProductID) error { return err }
	s.restock = func(context.Context, domain.RestockRequest) (domain.Product, bool, error) {
		return domain.Product{}, false, err
	}
	s.createOrder = func(context.Context, domain.OrderRequest) (domain.Order, bool, error) {
		return domain.Order{}, false, err
	}
	s.findOrder = func(context.Context, domain.UserID, domain.OrderID) (domain.Order, error) {
		return domain.Order{}, err
	}
	s.findOrders = func(context.Context, domain.UserID, domain.Cursor, int) (domain.OrderPage, error) {
		return domain.OrderPage{}, err
	}
}

func (s *stubProcessor) Create(
	ctx context.Context, p domain.Product,
) (domain.Product, error) {
	return s.create(ctx, p)
}

func (s *stubProcessor) FindByID(
	ctx context.Context, id domain.ProductID,
) (domain.Product, error) {
	if s.findByID == nil {
		return domain.Product{}, domain.ErrNotFound
	}
	return s.findByID(ctx, id)
}

func (s *stubProcessor) FindAll(
	ctx context.Context, cursor domain.Cursor, limit int,
) (domain.ProductPage, error) {
	return s.findAll(ctx, cursor, limit)
}

func (s *stubProcessor) Update(
	ctx context.Context, p domain.Product,
) (domain.Product, error) {
	return s.update(ctx, p)
}

func (s *stubProcessor) Delete(
	ctx context.Context, id domain.ProductID,
) error {
	return s.delete(ctx, id)
}

func (s *stubProcessor) Restock(
	ctx context.Context, req domain.RestockRequest,
) (domain.Product, bool, error) {
	return s.restock(ctx, req)
}

func (s *stubProcessor) CreateOrder(
	ctx context.Context, req domain.OrderRequest,
) (domain.Order, bool, error) {
	return s.createOrder(ctx, req)
}

func (s *stubProcessor) FindOrder(
	ctx context.Context, userID domain.UserID, orderID domain.OrderID,
) (domain.Order, error) {
	return s.findOrder(ctx, userID, orderID)
}

func (s *stubProcessor) FindOrders(
	ctx context.Context, userID domain.UserID, cursor domain.Cursor, limit int,
) (domain.OrderPage, error) {
	return s.findOrders(ctx, userID, cursor, limit)
}
