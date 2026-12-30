package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/cache"
	"github.com/alkmc/storefront/internal/domain"
)

type (
	productStorer interface {
		Save(context.Context, domain.Product) (domain.Product, error)
		FindByID(context.Context, domain.ProductID) (domain.Product, error)
		FindAll(context.Context, domain.Cursor, int) (domain.ProductPage, error)
		Update(context.Context, domain.Product) (domain.Product, error)
		Delete(context.Context, domain.ProductID) error
		Restock(context.Context, domain.RestockRequest) (domain.Product, bool, error)
	}
	orderStorer interface {
		// CreateOrder also decrements the product stock in one tx.
		CreateOrder(context.Context, domain.Order, domain.IdempotencyKey) (domain.Order, bool, error)
		FindOrder(context.Context, domain.UserID, domain.OrderID) (domain.Order, error)
		FindOrders(context.Context, domain.UserID, domain.Cursor, int) (domain.OrderPage, error)
	}
	storer interface {
		productStorer
		orderStorer
	}
	cacher interface {
		Set(context.Context, string, domain.Product, cache.Entry) error
		SetMissing(context.Context, string, cache.Entry) error
		Get(context.Context, string) (cache.Entry, error)
		Invalidate(context.Context, string) error
	}
	Service struct {
		logger      *slog.Logger
		store       storer
		cache       cacher
		loads       callGroup[domain.Product]
		loadTimeout time.Duration
	}
)

// NewService caps detached cache and store calls at loadTimeout, since they outlive the client request.
func NewService(
	storage storer, c cacher, loadTimeout time.Duration, l *slog.Logger,
) *Service {
	return new(Service{
		logger:      l,
		store:       storage,
		cache:       c,
		loads:       callGroup[domain.Product]{timeout: loadTimeout},
		loadTimeout: loadTimeout,
	})
}

func (s *Service) Create(ctx context.Context, p domain.Product) (domain.Product, error) {
	p.ID = domain.ProductID(uuid.NewV7())

	return s.store.Save(ctx, p)
}

func (s *Service) FindByID(ctx context.Context, id domain.ProductID) (domain.Product, error) {
	key := id.String()
	entry, err := s.cache.Get(ctx, key)
	if err != nil {
		s.logger.Warn("cache get failed", slog.Any("error", err), slog.String("key", key))
		return s.loads.Do(ctx, key, func(ctx context.Context) (domain.Product, error) {
			return s.store.FindByID(ctx, id)
		})
	}
	if entry.Hit {
		return productFrom(entry)
	}
	return s.loadProduct(ctx, id)
}

// loadProduct coalesces concurrent misses for id into a single DB load.
func (s *Service) loadProduct(ctx context.Context, id domain.ProductID) (domain.Product, error) {
	key := id.String()
	return s.loads.Do(ctx, key, func(ctx context.Context) (domain.Product, error) {
		// re-read inside the flight, because the guard needs a token read from within it
		entry, cacheErr := s.cache.Get(ctx, key)
		if cacheErr != nil {
			s.logger.Warn("cache get failed", slog.Any("error", cacheErr), slog.String("key", key))
		}
		if entry.Hit {
			return productFrom(entry)
		}

		p, err := s.store.FindByID(ctx, id)
		// fill only after a clean Get, because an unread key leaves nothing to fence with
		if cacheErr == nil {
			if fillErr := s.fill(ctx, key, p, entry, err); fillErr != nil {
				s.logger.Warn("cache fill failed", slog.Any("error", fillErr), slog.String("key", key))
			}
		}
		if err != nil {
			return domain.Product{}, err
		}
		return p, nil
	})
}

func (s *Service) FindAll(ctx context.Context, cursor domain.Cursor, limit int,
) (domain.ProductPage, error) {
	return s.store.FindAll(ctx, cursor, limit)
}

func (s *Service) Update(ctx context.Context, p domain.Product) (domain.Product, error) {
	updated, err := s.store.Update(ctx, p)
	if err != nil {
		return domain.Product{}, err
	}
	s.invalidate(ctx, uuid.UUID(p.ID))
	return updated, nil
}

func (s *Service) Delete(ctx context.Context, id domain.ProductID) error {
	if err := s.store.Delete(ctx, id); err != nil {
		return err
	}
	s.invalidate(ctx, uuid.UUID(id))
	return nil
}

// Restock invalidates on a replay too, since the first call may have died before doing so.
func (s *Service) Restock(
	ctx context.Context, req domain.RestockRequest,
) (domain.Product, bool, error) {
	p, replayed, err := s.store.Restock(ctx, req)
	if err != nil {
		return domain.Product{}, false, err
	}
	s.invalidate(ctx, uuid.UUID(req.ProductID))
	return p, replayed, nil
}

// CreateOrder places an order. A replay leaves the stock unchanged, so it keeps the cached product.
func (s *Service) CreateOrder(
	ctx context.Context, req domain.OrderRequest,
) (domain.Order, bool, error) {
	o := domain.Order{
		ID:        domain.OrderID(uuid.NewV7()),
		UserID:    req.UserID,
		ProductID: req.ProductID,
		Quantity:  req.Quantity,
	}

	order, replayed, err := s.store.CreateOrder(ctx, o, req.IdempotencyKey)
	if err != nil {
		return domain.Order{}, false, err
	}
	if !replayed {
		s.invalidate(ctx, uuid.UUID(req.ProductID))
	}
	return order, replayed, nil
}

func (s *Service) fill(
	ctx context.Context, key string, p domain.Product, prev cache.Entry, loadErr error,
) error {
	if loadErr != nil {
		if errors.Is(loadErr, domain.ErrNotFound) {
			return s.cache.SetMissing(ctx, key, prev)
		}
		return nil
	}

	return s.cache.Set(ctx, key, p, prev)
}

func (s *Service) invalidate(ctx context.Context, id uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.loadTimeout)
	defer cancel()

	key := id.String()
	if err := s.cache.Invalidate(ctx, key); err != nil {
		s.logger.Warn("cache invalidate failed, entry stale until TTL",
			slog.Any("error", err), slog.String("key", key))
	}
}

// FindOrder returns the caller's own order, foreign ones stay hidden.
func (s *Service) FindOrder(
	ctx context.Context, userID domain.UserID, orderID domain.OrderID,
) (domain.Order, error) {
	return s.store.FindOrder(ctx, userID, orderID)
}

// FindOrders returns a keyset page of the caller's own orders, newest first, uncached.
func (s *Service) FindOrders(
	ctx context.Context, userID domain.UserID, cursor domain.Cursor, limit int,
) (domain.OrderPage, error) {
	return s.store.FindOrders(ctx, userID, cursor, limit)
}

func productFrom(e cache.Entry) (domain.Product, error) {
	if !e.Found {
		return domain.Product{}, fmt.Errorf("find product: %w", domain.ErrNotFound)
	}
	return e.Product, nil
}
