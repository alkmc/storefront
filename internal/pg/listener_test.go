//go:build integration

package pg

import (
	"context"
	"testing"
	"time"

	"github.com/alkmc/storefront/internal/pg/pgtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// testChannel is a self-contained NOTIFY channel, the listener needs no schema.
const testChannel = "pg_test_channel"

// TestListener_BuffersNotifyBetweenWaits proves a NOTIFY sent between waits is kept on the held connection.
func TestListener_BuffersNotifyBetweenWaits(t *testing.T) {
	pool := pgtest.Pool(t)
	l := NewListener(pool, testChannel)
	defer l.Close()

	subscribe(t, l)
	assertNotified(t, pool, l)
}

func TestListener_RecoversLostConnection(t *testing.T) {
	pool := pgtest.Pool(t)
	l := NewListener(pool, testChannel)
	defer l.Close()

	subscribe(t, l)
	if _, err := pool.Exec(t.Context(), "SELECT pg_terminate_backend($1)", l.conn.PgConn().PID()); err != nil {
		t.Fatalf("terminate listen backend: %v", err)
	}
	if err := l.Await(t.Context(), 5*time.Second); err == nil {
		t.Fatal("await on a terminated connection returned nil, want an error")
	}

	subscribe(t, l)
	assertNotified(t, pool, l)
}

// subscribe lets one short wait time out, which leaves l holding a LISTEN connection.
func subscribe(t *testing.T, l *Listener) {
	t.Helper()
	if err := l.Await(t.Context(), 50*time.Millisecond); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
}

// assertNotified sends a NOTIFY and fails unless l receives it, a missed one ends in the ctx deadline.
func assertNotified(t *testing.T, pool *pgxpool.Pool, l *Listener) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "SELECT pg_notify($1, '')", testChannel); err != nil {
		t.Fatalf("notify: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := l.Await(ctx, time.Hour); err != nil {
		t.Fatalf("NOTIFY not received: %v", err)
	}
}
