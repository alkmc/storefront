//go:build integration

package inventory

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"math"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/bus"
	"github.com/alkmc/storefront/internal/bus/kafkatest"
	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/event"
	"github.com/alkmc/storefront/internal/pg/pgtest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	testGroup       = "storefront.inventory"
	deadLetterTopic = "dlq." + testGroup

	// settleTimeout outlasts the 35s or so the client takes to report a recreated topic.
	settleTimeout = 90 * time.Second
	// publishTimeout matches the OUTBOX_PUBLISH_TIMEOUT default.
	publishTimeout = 2 * time.Second
	pollInterval   = 100 * time.Millisecond
	// recordLock is the lock kafkatest configures, the shortest a broker allows by default.
	recordLock = 15 * time.Second
	// outage outlasts recordLock, so only a renewal keeps the record.
	outage = recordLock + 6*time.Second
)

// row is one product's projection.
type row struct {
	Version int64
	Stock   int64
	Sold    int64
	Deleted bool
}

// env is a broker and a migrated database with one connected publisher.
type env struct {
	broker *kafkatest.Broker
	pool   *pgxpool.Pool
	pub    *bus.Publisher
}

func TestProjector_Apply(t *testing.T) {
	t.Parallel()
	pool := pgtest.MigratedPool(t, pgtest.EventConsumer)
	p := NewProjector(pool)
	id := domain.ProductID(uuid.NewV7())
	purchase := func(version, stock, qty int64) event.Event {
		return event.NewPurchased(domain.Product{ID: id, Version: version, Stock: stock}, qty)
	}
	first, late := purchase(2, 8, 2), purchase(3, 7, 1)

	steps := []struct {
		name  string
		event event.Event
		want  row
	}{
		{
			name:  "created",
			event: event.New(event.TypeCreated, domain.Product{ID: id, Version: 1, Stock: 10}),
			want:  row{Version: 1, Stock: 10},
		},
		{name: "purchase", event: first, want: row{Version: 2, Stock: 8, Sold: 2}},
		{name: "duplicate purchase", event: first, want: row{Version: 2, Stock: 8, Sold: 2}},
		{name: "newer purchase", event: purchase(4, 4, 3), want: row{Version: 4, Stock: 4, Sold: 5}},
		{name: "late purchase only adds to sold", event: late, want: row{Version: 4, Stock: 4, Sold: 6}},
		{
			name:  "deleted leaves a tombstone",
			event: event.New(event.TypeDeleted, domain.Product{ID: id, Version: 6}),
			want:  row{Version: 6, Sold: 6, Deleted: true},
		},
		{
			name:  "late update does not revive it",
			event: event.New(event.TypeUpdated, domain.Product{ID: id, Version: 5, Stock: 4}),
			want:  row{Version: 6, Sold: 6, Deleted: true},
		},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			if err := p.Apply(t.Context(), []event.Event{s.event}); err != nil {
				t.Fatalf("apply: %v", err)
			}
			if got := projection(t, pool, uuid.UUID(id)); got != s.want {
				t.Errorf("projection = %+v, want %+v", got, s.want)
			}
		})
	}

	t.Run("failed event stays unprocessed", func(t *testing.T) {
		e := purchase(7, 0, math.MaxInt64)
		if err := p.Apply(t.Context(), []event.Event{e}); !errors.Is(err, event.ErrUnprocessable) {
			t.Fatalf("err = %v, want ErrUnprocessable", err)
		}
		e.Quantity = 1
		if err := p.Apply(t.Context(), []event.Event{e}); err != nil {
			t.Fatalf("apply the corrected event: %v", err)
		}
		if got, want := projection(t, pool, e.ProductID), (row{Version: 7, Sold: 7}); got != want {
			t.Errorf("projection = %+v, want %+v", got, want)
		}
	})
}

func TestProjector_ApplyBatch(t *testing.T) {
	t.Parallel()
	pool := pgtest.MigratedPool(t, pgtest.EventConsumer)
	p := NewProjector(pool)
	id := domain.ProductID(uuid.NewV7())
	other := testPurchase()
	first := event.NewPurchased(domain.Product{ID: id, Version: 2, Stock: 8}, 2)
	second := event.NewPurchased(domain.Product{ID: id, Version: 3, Stock: 7}, 1)

	t.Run("one bad event applies none", func(t *testing.T) {
		bad := testPurchase()
		bad.Stock = -1
		err := p.Apply(t.Context(), []event.Event{first, bad, other})
		if !errors.Is(err, event.ErrUnprocessable) {
			t.Fatalf("err = %v, want ErrUnprocessable", err)
		}
		if got := projection(t, pool, first.ProductID); got != (row{}) {
			t.Errorf("projection = %+v, want none", got)
		}
	})

	t.Run("repeated event counts once", func(t *testing.T) {
		if err := p.Apply(t.Context(), []event.Event{second, first, other, first}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if got, want := projection(t, pool, first.ProductID), (row{Version: 3, Stock: 7, Sold: 3}); got != want {
			t.Errorf("projection = %+v, want %+v", got, want)
		}
		if got, want := projection(t, pool, other.ProductID), (row{Version: 1, Stock: 5, Sold: 2}); got != want {
			t.Errorf("other product = %+v, want %+v", got, want)
		}
	})
}

// TestConsumer_Flow starts with an unconfigured dead-letter topic and deletes the product topic last.
func TestConsumer_Flow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.broker.CreateTopic(t, deadLetterTopic)
	early := testPurchase()
	e.publish(t, record(t, early))
	applied := e.startConsumer(t)

	t.Run("event published before the group joined", func(t *testing.T) {
		e.wantApplied(t, applied, early)
	})

	t.Run("invalid event goes to the dead-letter topic", func(t *testing.T) {
		poison := event.Record{MessageID: uuid.NewV7(), Type: event.TypeCreated, Payload: []byte(`{"stock":-1}`)}
		e.publish(t, poison)
		dead := e.broker.First(t, deadLetterTopic, settleTimeout)
		if dead == nil {
			t.Fatal("no record in the dead-letter topic")
		}
		if got := string(dead.Value); got != string(poison.Payload) {
			t.Errorf("payload = %s, want %s", got, poison.Payload)
		}
	})

	t.Run("recreated topic", func(t *testing.T) {
		e.broker.DeleteTopic(t, bus.Topic)
		after := testPurchase()
		e.publish(t, record(t, after))
		e.wantApplied(t, applied, after)
	})
}

// TestConsumer_Redelivery covers the scenarios that rely on the record lock.
func TestConsumer_Redelivery(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	crashed := testPurchase()
	e.publish(t, record(t, crashed))
	e.crashAfterApply(t)
	applied := e.startConsumer(t)

	t.Run("crash between commit and ack", func(t *testing.T) {
		e.wantApplied(t, applied, crashed)
	})

	t.Run("database outage longer than the lock", func(t *testing.T) {
		unblock := blockProjection(t, e.pool)
		blocked, next := testPurchase(), testPurchase()
		e.publish(t, record(t, blocked))
		select {
		case <-applied:
			t.Fatal("an event was applied during the outage")
		case <-time.After(outage):
		}
		unblock()
		e.publish(t, record(t, next))
		e.wantApplied(t, applied, blocked)
		e.wantApplied(t, applied, next)
	})
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{broker: kafkatest.Run(t), pool: pgtest.MigratedPool(t, pgtest.EventConsumer)}
	e.pub = bus.NewPublisher([]string{e.broker.Addr})
	t.Cleanup(e.pub.Close)
	return e
}

func (e *env) consumer(handler bus.Handler) *bus.Consumer {
	return bus.NewConsumer([]string{e.broker.Addr}, testGroup, handler, slog.New(slog.DiscardHandler))
}

// crashAfterApply stops a consumer between its first commit and the ack.
func (e *env) crashAfterApply(t *testing.T) {
	t.Helper()
	ctx, crash := context.WithCancel(t.Context())
	defer crash()
	e.consumer(func(ctx context.Context, events []event.Event) error {
		if err := NewProjector(e.pool).Apply(ctx, events); err != nil {
			t.Errorf("apply before the crash: %v", err)
		}
		crash()
		return ctx.Err()
	}).Run(ctx)
}

// startConsumer runs a consumer until the test ends and reports the id of each event it applies.
func (e *env) startConsumer(t *testing.T) (applied <-chan uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ids, done := make(chan uuid.UUID), make(chan struct{})
	go func() {
		defer close(done)
		e.consumer(func(ctx context.Context, events []event.Event) error {
			if err := NewProjector(e.pool).Apply(ctx, events); err != nil {
				return err
			}
			for _, ev := range events {
				select {
				case ids <- ev.EventID:
				case <-ctx.Done():
				}
			}
			return nil
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return ids
}

// wantApplied checks that the next applied event is want and that it counted once.
func (e *env) wantApplied(t *testing.T, applied <-chan uuid.UUID, want event.Event) {
	t.Helper()
	select {
	case id := <-applied:
		if id != want.EventID {
			t.Fatalf("applied %s, want %s", id, want.EventID)
		}
	case <-time.After(settleTimeout):
		t.Fatalf("event not applied within %v", settleTimeout)
	}
	wantRow := row{Version: want.Version, Stock: want.Stock, Sold: want.Quantity}
	if got := projection(t, e.pool, want.ProductID); got != wantRow {
		t.Errorf("projection = %+v, want %+v", got, wantRow)
	}
}

// publish retries like the relay does, which also recreates a lost topic.
func (e *env) publish(t *testing.T, rec event.Record) {
	t.Helper()
	deadline := time.Now().Add(settleTimeout)
	for {
		err := e.connectAndPublish(t.Context(), rec)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("publish still failing after %v: %v", settleTimeout, err)
		}
		time.Sleep(pollInterval)
	}
}

// connectAndPublish makes one attempt under a single deadline.
func (e *env) connectAndPublish(ctx context.Context, rec event.Record) error {
	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	if err := e.pub.Connect(ctx); err != nil {
		return err
	}
	return e.pub.Publish(ctx, []event.Record{rec})[0]
}

// blockProjection holds a table lock, so writes hang the way they do on an unresponsive database.
func blockProjection(t *testing.T, pool *pgxpool.Pool) (unblock func()) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	release := func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }
	t.Cleanup(release)
	if _, err := tx.Exec(t.Context(),
		`LOCK TABLE inventory.products IN ACCESS EXCLUSIVE MODE`,
	); err != nil {
		t.Fatalf("lock projection: %v", err)
	}
	return release
}

// projection reads the product's row, which is zero until its first event.
func projection(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) row {
	t.Helper()
	var r row
	err := pool.QueryRow(t.Context(),
		`SELECT version, stock, sold, deleted FROM inventory.products WHERE product_id = $1`, id,
	).Scan(&r.Version, &r.Stock, &r.Sold, &r.Deleted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read projection: %v", err)
	}
	return r
}

// testPurchase is a first-version purchase of a new product.
func testPurchase() event.Event {
	return event.NewPurchased(domain.Product{ID: domain.ProductID(uuid.NewV7()), Version: 1, Stock: 5}, 2)
}

func record(t *testing.T, e event.Event) event.Record {
	t.Helper()
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return event.Record{MessageID: e.EventID, Type: e.Type, Payload: payload}
}
