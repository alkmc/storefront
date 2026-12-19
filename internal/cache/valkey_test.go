//go:build integration

package cache

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/testcontainers/testcontainers-go"
	tcvalkey "github.com/testcontainers/testcontainers-go/modules/valkey"
	"github.com/valkey-io/valkey-go"
)

const (
	// keep in sync with compose.yaml, IFEQ needs Valkey 8.1 or later.
	valkeyImage = "valkey/valkey:9.2"

	testTTL     = time.Minute
	testNegTTL  = 10 * time.Second
	testTimeout = 5 * time.Second
)

func TestValkey_GuardRejectsStaleSet(t *testing.T) {
	t.Parallel()
	v := setupTestContainerValkey(t)
	ctx := t.Context()

	fresh := testProduct("fresh")
	stale := testProduct("stale")
	key := fresh.ID.String()

	cold, err := v.Get(ctx, key)
	if err != nil || cold.Hit {
		t.Fatalf("cold Get: hit=%v err=%v", cold.Hit, err)
	}
	if err := v.Set(ctx, key, fresh, cold); err != nil {
		t.Fatalf("cold Set: %v", err)
	}

	if err := v.Invalidate(ctx, key); err != nil {
		t.Fatalf("invalidate: %v", err)
	}

	if err := v.Set(ctx, key, stale, cold); err != nil {
		t.Fatalf("unaware Set: %v", err)
	}
	if got, _ := v.Get(ctx, key); got.Hit {
		t.Fatalf("a reader holding no token resurrected the product: %+v", got.Product)
	}

	stalePrev, err := v.Get(ctx, key)
	if err != nil || stalePrev.Hit {
		t.Fatalf("post-invalidate Get: hit=%v err=%v", stalePrev.Hit, err)
	}

	if err := v.Invalidate(ctx, key); err != nil {
		t.Fatalf("second invalidate: %v", err)
	}

	if err := v.Set(ctx, key, stale, stalePrev); err != nil {
		t.Fatalf("stale Set: %v", err)
	}
	if got, _ := v.Get(ctx, key); got.Hit {
		t.Fatalf("stale Set populated the cache with %+v", got.Product)
	}

	entry, err := v.Get(ctx, key)
	if err != nil {
		t.Fatalf("fresh Get: %v", err)
	}
	if err := v.Set(ctx, key, fresh, entry); err != nil {
		t.Fatalf("fresh Set: %v", err)
	}
	got, err := v.Get(ctx, key)
	if err != nil {
		t.Fatalf("final Get: %v", err)
	}
	if !got.Hit || got.Product != fresh {
		t.Errorf("final Get = %+v (hit=%v), want %+v", got.Product, got.Hit, fresh)
	}
}

// TestValkey_HungServerTimesOut pins Timeout, without it a hung Valkey stalls reads for the whole request.
func TestValkey_HungServerTimesOut(t *testing.T) {
	t.Parallel()
	v := setupTestContainerValkey(t)
	v.cfg.Timeout = 200 * time.Millisecond
	ctx := t.Context()

	pause := v.client.B().ClientPause().Timeout(time.Second.Milliseconds()).All().Build()
	if err := v.client.Do(ctx, pause).Error(); err != nil {
		t.Fatalf("pause clients: %v", err)
	}

	start := time.Now()
	_, err := v.Get(ctx, "hung")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Get on a hung server = %v, want %v", err, context.DeadlineExceeded)
	}
	if elapsed := time.Since(start); elapsed > 2*v.cfg.Timeout {
		t.Errorf("Get took %v, want it cut at Timeout %v", elapsed, v.cfg.Timeout)
	}
}

func TestValkey_SetReplacesEmptyValue(t *testing.T) {
	t.Parallel()
	v := setupTestContainerValkey(t)

	tests := []struct {
		name string
		prev func(t *testing.T, key string) Entry
	}{
		{
			name: "token read back",
			prev: func(t *testing.T, key string) Entry {
				t.Helper()
				entry, err := v.Get(t.Context(), key)
				if err != nil || entry.Hit {
					t.Fatalf("Get over empty value: hit=%v err=%v", entry.Hit, err)
				}
				return entry
			},
		},
		{
			// the client may hand an empty value back as a nil slice
			name: "token read back as nil",
			prev: func(*testing.T, string) Entry { return Entry{exists: true} },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			p := testProduct(tc.name)
			key := p.ID.String()

			// no TTL, so a misread empty value would block the fill for good
			if err := v.client.Do(ctx, v.client.B().Set().Key(key).Value("").Build()).Error(); err != nil {
				t.Fatalf("seed empty value: %v", err)
			}
			if err := v.Set(ctx, key, p, tc.prev(t, key)); err != nil {
				t.Fatalf("Set: %v", err)
			}
			got, err := v.Get(ctx, key)
			if err != nil {
				t.Fatalf("final Get: %v", err)
			}
			if !got.Hit || got.Product != p {
				t.Errorf("final Get = %+v (hit=%v), want %+v", got.Product, got.Hit, p)
			}
		})
	}
}

func setupTestContainerValkey(t *testing.T) *Valkey {
	t.Helper()
	ctx := t.Context()

	container, err := tcvalkey.Run(ctx, valkeyImage)
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Logf("terminate valkey container: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("run valkey container: %v", err)
	}

	endpoint, err := container.Endpoint(ctx, "")
	if err != nil {
		t.Fatalf("valkey endpoint: %v", err)
	}
	client, err := valkey.NewClient(valkey.ClientOption{
		InitAddress:  []string{endpoint},
		DisableCache: true,
	})
	if err != nil {
		t.Fatalf("valkey client: %v", err)
	}
	t.Cleanup(client.Close)

	return New(client, Config{TTL: testTTL, NegTTL: testNegTTL, Timeout: testTimeout})
}

func testProduct(name string) domain.Product {
	return domain.Product{
		ID:    domain.ProductID(uuid.NewV7()),
		Name:  name,
		Stock: 5,
		Price: domain.Money{MinorAmount: 100, Currency: domain.CurrencyPLN},
	}
}
