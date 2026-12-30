package service

import (
	"context"

	"github.com/alkmc/storefront/internal/cache"
	"github.com/alkmc/storefront/internal/domain"
)

type stubCache struct{}

func (stubCache) Set(_ context.Context, _ string, _ domain.Product, _ cache.Entry) error {
	return nil
}

func (stubCache) SetMissing(_ context.Context, _ string, _ cache.Entry) error {
	return nil
}

func (stubCache) Get(_ context.Context, _ string) (cache.Entry, error) {
	return cache.Entry{}, nil
}

func (stubCache) Invalidate(_ context.Context, _ string) error {
	return nil
}

type SpyCache struct {
	GetFn            func(context.Context, string) (cache.Entry, error)
	Gets             int
	Sets             int
	SetMissings      int
	FillPrevs        []cache.Entry
	InvalidateCtxErr error
	Invalidates      int
	InvalidatedKeys  []string
}

func (c *SpyCache) Set(_ context.Context, _ string, _ domain.Product, prev cache.Entry) error {
	c.Sets++
	c.FillPrevs = append(c.FillPrevs, prev)
	return nil
}

func (c *SpyCache) SetMissing(_ context.Context, _ string, prev cache.Entry) error {
	c.SetMissings++
	c.FillPrevs = append(c.FillPrevs, prev)
	return nil
}

func (c *SpyCache) Get(ctx context.Context, key string) (cache.Entry, error) {
	c.Gets++
	if c.GetFn != nil {
		return c.GetFn(ctx, key)
	}
	return cache.Entry{}, nil
}

func (c *SpyCache) Invalidate(ctx context.Context, key string) error {
	c.Invalidates++
	c.InvalidateCtxErr = ctx.Err()
	c.InvalidatedKeys = append(c.InvalidatedKeys, key)
	return nil
}

type SpyStore struct {
	SaveFn        func(context.Context, domain.Product) (domain.Product, error)
	FindByIDFn    func(context.Context, domain.ProductID) (domain.Product, error)
	FindAllFn     func(context.Context, domain.Cursor, int) (domain.ProductPage, error)
	UpdateFn      func(context.Context, domain.Product) (domain.Product, error)
	DeleteFn      func(context.Context, domain.ProductID) error
	RestockFn     func(context.Context, domain.RestockRequest) (domain.Product, bool, error)
	CreateOrderFn func(context.Context, domain.Order, domain.IdempotencyKey) (domain.Order, bool, error)

	FindOrderFn  func(context.Context, domain.UserID, domain.OrderID) (domain.Order, error)
	FindOrdersFn func(context.Context, domain.UserID, domain.Cursor, int) (domain.OrderPage, error)
}

func (s *SpyStore) Save(ctx context.Context, p domain.Product) (domain.Product, error) {
	return s.SaveFn(ctx, p)
}

func (s *SpyStore) FindByID(ctx context.Context, id domain.ProductID) (domain.Product, error) {
	return s.FindByIDFn(ctx, id)
}

func (s *SpyStore) FindAll(ctx context.Context, cursor domain.Cursor, limit int,
) (domain.ProductPage, error) {
	return s.FindAllFn(ctx, cursor, limit)
}

func (s *SpyStore) Update(ctx context.Context, p domain.Product) (domain.Product, error) {
	if s.UpdateFn != nil {
		return s.UpdateFn(ctx, p)
	}
	return domain.Product{}, nil
}

func (s *SpyStore) Delete(ctx context.Context, id domain.ProductID) error {
	if s.DeleteFn != nil {
		return s.DeleteFn(ctx, id)
	}
	return nil
}

func (s *SpyStore) Restock(
	ctx context.Context, req domain.RestockRequest,
) (domain.Product, bool, error) {
	if s.RestockFn != nil {
		return s.RestockFn(ctx, req)
	}
	return domain.Product{}, false, nil
}

func (s *SpyStore) CreateOrder(
	ctx context.Context, o domain.Order, idem domain.IdempotencyKey,
) (domain.Order, bool, error) {
	if s.CreateOrderFn != nil {
		return s.CreateOrderFn(ctx, o, idem)
	}
	return domain.Order{}, false, nil
}

func (s *SpyStore) FindOrder(
	ctx context.Context, userID domain.UserID, orderID domain.OrderID,
) (domain.Order, error) {
	if s.FindOrderFn != nil {
		return s.FindOrderFn(ctx, userID, orderID)
	}
	return domain.Order{}, nil
}

func (s *SpyStore) FindOrders(ctx context.Context, userID domain.UserID, cursor domain.Cursor, limit int,
) (domain.OrderPage, error) {
	if s.FindOrdersFn != nil {
		return s.FindOrdersFn(ctx, userID, cursor, limit)
	}
	return domain.OrderPage{}, nil
}
