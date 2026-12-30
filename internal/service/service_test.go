package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/cache"
	"github.com/alkmc/storefront/internal/domain"
)

const testLoadTimeout = time.Second

var (
	testPrice  = domain.Money{MinorAmount: 100, Currency: domain.CurrencyPLN}
	testLogger = slog.New(slog.DiscardHandler)
)

func TestService_FindByID_CoalescesMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var storeCalls atomic.Int32
		release := make(chan struct{})
		svc := newTestService(&SpyStore{
			FindByIDFn: func(context.Context, domain.ProductID) (domain.Product, error) {
				storeCalls.Add(1)
				<-release
				return domain.Product{}, nil
			},
		})

		id := domain.ProductID(uuid.NewV7())
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				if _, err := svc.FindByID(t.Context(), id); err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()

		if got := storeCalls.Load(); got != 1 {
			t.Errorf("got %d store calls, want 1", got)
		}
	})
}

func TestService_CreateOrder(t *testing.T) {
	ctx := t.Context()
	id := uuid.NewV7()
	userID := domain.UserID(uuid.NewV7())

	spyStore := new(SpyStore{})
	spyStore.CreateOrderFn = func(
		_ context.Context, o domain.Order, idem domain.IdempotencyKey,
	) (domain.Order, bool, error) {
		if idem != "key" {
			t.Errorf("got key %q, want %q", idem, "key")
		}
		return o, false, nil
	}
	svc := newTestService(spyStore)

	o, replayed, err := svc.CreateOrder(ctx,
		domain.OrderRequest{
			UserID:         userID,
			ProductID:      domain.ProductID(id),
			Quantity:       2,
			IdempotencyKey: "key",
		})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if replayed {
		t.Error("fresh create should not be a replay")
	}
	if o.UserID != userID || o.ProductID != domain.ProductID(id) || o.Quantity != 2 {
		t.Errorf("order fields not propagated: got %+v", o)
	}
	if uuid.UUID(o.ID) == uuid.Nil() {
		t.Error("order id not generated")
	}
}

func TestService_WritersOnlyInvalidate(t *testing.T) {
	id := uuid.NewV7()

	tests := []struct {
		name string
		call func(*Service) error
	}{
		{
			name: "update",
			call: func(s *Service) error {
				_, err := s.Update(t.Context(), domain.Product{ID: domain.ProductID(id), Price: testPrice})
				return err
			},
		},
		{
			name: "delete",
			call: func(s *Service) error {
				return s.Delete(t.Context(), domain.ProductID(id))
			},
		},
		{
			name: "restock",
			call: func(s *Service) error {
				_, _, err := s.Restock(t.Context(),
					domain.RestockRequest{ProductID: domain.ProductID(id), Quantity: 1})
				return err
			},
		},
		{
			name: "create order",
			call: func(s *Service) error {
				_, _, err := s.CreateOrder(t.Context(),
					domain.OrderRequest{
						UserID:    domain.UserID(uuid.NewV7()),
						ProductID: domain.ProductID(id),
						Quantity:  1,
					})
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spyCache := &SpyCache{}
			svc := NewService(&SpyStore{}, spyCache, testLoadTimeout, testLogger)

			if err := tt.call(svc); err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
			if spyCache.Sets != 0 || spyCache.SetMissings != 0 {
				t.Errorf("wrote to cache (Set=%d SetMissing=%d), a writer must only invalidate",
					spyCache.Sets, spyCache.SetMissings)
			}
			if spyCache.Invalidates != 1 {
				t.Fatalf("Invalidates = %d, want 1", spyCache.Invalidates)
			}
			if got := spyCache.InvalidatedKeys[0]; got != id.String() {
				t.Errorf("invalidated %q, want %q", got, id.String())
			}
		})
	}
}

func TestService_Restock_Replay(t *testing.T) {
	want := domain.RestockRequest{
		UserID:         domain.UserID(uuid.NewV7()),
		ProductID:      domain.ProductID(uuid.NewV7()),
		Quantity:       2,
		IdempotencyKey: "key",
	}
	var got domain.RestockRequest
	spyStore := new(SpyStore{
		RestockFn: func(_ context.Context, req domain.RestockRequest) (domain.Product, bool, error) {
			got = req
			return domain.Product{ID: req.ProductID, Stock: 7}, true, nil
		},
	})
	spyCache := new(SpyCache{})
	svc := NewService(spyStore, spyCache, testLoadTimeout, testLogger)

	p, replayed, err := svc.Restock(t.Context(), want)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != want {
		t.Errorf("got request %+v, want %+v", got, want)
	}
	if !replayed {
		t.Error("the replay flag was lost")
	}
	if p.Stock != 7 {
		t.Errorf("got stock %d, want 7", p.Stock)
	}
	if spyCache.Invalidates != 1 {
		t.Errorf("Invalidates = %d, want 1 on a replay", spyCache.Invalidates)
	}
}

func TestService_Create(t *testing.T) {
	spyCache := &SpyCache{}
	spyStore := &SpyStore{
		SaveFn: func(_ context.Context, p domain.Product) (domain.Product, error) { return p, nil },
	}
	svc := NewService(spyStore, spyCache, testLoadTimeout, testLogger)

	created, err := svc.Create(t.Context(), domain.Product{Name: "New", Price: testPrice})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if uuid.UUID(created.ID) == uuid.Nil() {
		t.Error("product id not generated")
	}
	if spyCache.Sets+spyCache.SetMissings+spyCache.Invalidates != 0 {
		t.Errorf("Create touched the cache: Set=%d SetMissing=%d Invalidate=%d",
			spyCache.Sets, spyCache.SetMissings, spyCache.Invalidates)
	}
}

func TestService_FindByID(t *testing.T) {
	id := uuid.NewV7()
	found := domain.Product{ID: domain.ProductID(id), Name: "Cached", Price: testPrice}
	loaded := domain.Product{ID: domain.ProductID(id), Name: "Loaded", Price: testPrice}
	token := cache.Entry{Product: domain.Product{Name: "fence token"}}

	tests := []struct {
		name           string
		getFn          func(context.Context, string) (cache.Entry, error)
		findErr        error
		wantGets       int
		wantStoreCalls int32
		wantSets       int
		wantMissings   int
		wantErr        error
		wantProduct    domain.Product
	}{
		{
			name: "known present, store untouched",
			getFn: func(context.Context, string) (cache.Entry, error) {
				return cache.Entry{Product: found, Hit: true, Found: true}, nil
			},
			wantGets:    1,
			wantProduct: found,
		},
		{
			name: "known absent, store untouched",
			getFn: func(context.Context, string) (cache.Entry, error) {
				return cache.Entry{Hit: true}, nil
			},
			wantGets: 1,
			wantErr:  domain.ErrNotFound,
		},
		{
			name:           "miss populates",
			getFn:          func(context.Context, string) (cache.Entry, error) { return token, nil },
			wantGets:       2,
			wantStoreCalls: 1,
			wantSets:       1,
			wantProduct:    loaded,
		},
		{
			name:           "store says missing, the absence is cached",
			getFn:          func(context.Context, string) (cache.Entry, error) { return token, nil },
			findErr:        domain.ErrNotFound,
			wantGets:       2,
			wantStoreCalls: 1,
			wantMissings:   1,
			wantErr:        domain.ErrNotFound,
		},
		{
			name: "cache unreadable, nothing populated",
			getFn: func(context.Context, string) (cache.Entry, error) {
				return cache.Entry{}, errors.New("valkey down")
			},
			wantGets:       1,
			wantStoreCalls: 1,
			wantProduct:    loaded,
		},
		{
			name:           "store fails, nothing populated",
			getFn:          func(context.Context, string) (cache.Entry, error) { return cache.Entry{}, nil },
			findErr:        domain.ErrUnavailable,
			wantGets:       2,
			wantStoreCalls: 1,
			wantErr:        domain.ErrUnavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var storeCalls atomic.Int32
			spyCache := &SpyCache{GetFn: tt.getFn}
			spyStore := &SpyStore{
				FindByIDFn: func(context.Context, domain.ProductID) (domain.Product, error) {
					storeCalls.Add(1)
					if tt.findErr != nil {
						return domain.Product{}, tt.findErr
					}
					return loaded, nil
				},
			}
			svc := NewService(spyStore, spyCache, testLoadTimeout, testLogger)

			got, err := svc.FindByID(t.Context(), domain.ProductID(id))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("FindByID error = %v, want %v", err, tt.wantErr)
			}
			if got != tt.wantProduct {
				t.Errorf("FindByID = %+v, want %+v", got, tt.wantProduct)
			}
			if got := storeCalls.Load(); got != tt.wantStoreCalls {
				t.Errorf("store calls = %d, want %d", got, tt.wantStoreCalls)
			}
			if spyCache.Gets != tt.wantGets {
				t.Errorf("Gets = %d, want %d", spyCache.Gets, tt.wantGets)
			}
			if spyCache.Sets != tt.wantSets {
				t.Errorf("Sets = %d, want %d", spyCache.Sets, tt.wantSets)
			}
			if spyCache.SetMissings != tt.wantMissings {
				t.Errorf("SetMissings = %d, want %d", spyCache.SetMissings, tt.wantMissings)
			}
			for _, prev := range spyCache.FillPrevs {
				if prev.Product != token.Product {
					t.Errorf("fill fenced on %+v, want the entry Get returned", prev.Product)
				}
			}
		})
	}
}

func TestService_InvalidateSurvivesCanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	spyCache := &SpyCache{}
	svc := NewService(&SpyStore{}, spyCache, testLoadTimeout, testLogger)

	if err := svc.Delete(ctx, domain.ProductID(uuid.NewV7())); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if spyCache.Invalidates != 1 {
		t.Fatalf("Invalidates = %d, want 1 even though the caller went away", spyCache.Invalidates)
	}
	if spyCache.InvalidateCtxErr != nil {
		t.Errorf("invalidation ran on a dead context (%v), it must be detached",
			spyCache.InvalidateCtxErr)
	}
}

func TestService_FindByID_LoadHonorsCachedAbsence(t *testing.T) {
	var gets atomic.Int32
	spyCache := &SpyCache{
		GetFn: func(context.Context, string) (cache.Entry, error) {
			if gets.Add(1) == 1 {
				return cache.Entry{}, nil
			}
			return cache.Entry{Hit: true}, nil
		},
	}
	var storeCalls atomic.Int32
	spyStore := &SpyStore{
		FindByIDFn: func(_ context.Context, id domain.ProductID) (domain.Product, error) {
			storeCalls.Add(1)
			return domain.Product{ID: id}, nil
		},
	}
	svc := NewService(spyStore, spyCache, testLoadTimeout, testLogger)

	_, err := svc.FindByID(t.Context(), domain.ProductID(uuid.NewV7()))
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("FindByID error = %v, want %v", err, domain.ErrNotFound)
	}
	if got := storeCalls.Load(); got != 0 {
		t.Errorf("store called %d times, the cache already had the answer", got)
	}
}

// TestService_FindByID_LoadOutlivesCaller proves a load ignores the caller's cancel but not loadTimeout.
func TestService_FindByID_LoadOutlivesCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := newTestService(&SpyStore{
			FindByIDFn: func(ctx context.Context, _ domain.ProductID) (domain.Product, error) {
				<-ctx.Done()
				return domain.Product{}, ctx.Err()
			},
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		start := time.Now()
		_, err := svc.FindByID(ctx, domain.ProductID(uuid.NewV7()))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("FindByID error = %v, want %v", err, context.DeadlineExceeded)
		}
		if got := time.Since(start); got != testLoadTimeout {
			t.Errorf("load took %v, want %v", got, testLoadTimeout)
		}
	})
}

func newTestService(s storer) *Service {
	return NewService(s, stubCache{}, testLoadTimeout, testLogger)
}
