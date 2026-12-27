//go:build integration

package migrations_test

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/alkmc/storefront/internal/pg/pgtest"
	"github.com/alkmc/storefront/postgres/migrations"
	"github.com/google/go-cmp/cmp"
)

const versionTableMissing = "SELECT to_regclass('goose_db_version') IS NULL"

// grantedPrivileges excludes the table owner.
//
//go:embed testdata/granted_privileges.sql
var grantedPrivileges string

// TestVerify_EmptyDatabase also guards against goose creating its version table.
func TestVerify_EmptyDatabase(t *testing.T) {
	pool := pgtest.Pool(t)

	err := migrations.Verify(t.Context(), pool.Config().ConnString())
	if err == nil || !strings.Contains(err.Error(), "schema outdated") {
		t.Fatalf("Verify() error = %v, want schema outdated", err)
	}

	var missing bool
	if err := pool.QueryRow(t.Context(), versionTableMissing).Scan(&missing); err != nil {
		t.Fatalf("look up version table: %v", err)
	}
	if !missing {
		t.Fatal("Verify() created goose_db_version, want no version table")
	}
}

// TestVerify_MigratedDatabase covers both services, which check the schema at startup.
func TestVerify_MigratedDatabase(t *testing.T) {
	for _, role := range []string{pgtest.Storefront, pgtest.EventConsumer} {
		t.Run(role, func(t *testing.T) {
			pool := pgtest.MigratedPool(t, role)

			if err := migrations.Verify(t.Context(), pool.Config().ConnString()); err != nil {
				t.Fatalf("Verify() error = %v, want nil", err)
			}
		})
	}
}

// TestGrants catches both missing and excessive table privileges.
func TestGrants(t *testing.T) {
	pool := pgtest.MigratedPool(t, pgtest.Migrator)
	want := map[string]string{
		"storefront public.products":                "DELETE, INSERT, SELECT, UPDATE",
		"storefront public.orders":                  "INSERT, SELECT",
		"storefront public.idempotency_keys":        "DELETE, INSERT, SELECT, UPDATE",
		"storefront public.outbox":                  "DELETE, INSERT, SELECT, UPDATE",
		"storefront public.outbox_dead":             "INSERT",
		"storefront public.goose_db_version":        "SELECT",
		"event_consumer inventory.products":         "INSERT, SELECT, UPDATE",
		"event_consumer inventory.processed_events": "INSERT, SELECT",
		"event_consumer public.goose_db_version":    "SELECT",
	}

	var got map[string]string
	if err := pool.QueryRow(t.Context(), grantedPrivileges).Scan(&got); err != nil {
		t.Fatalf("read table privileges: %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("table privileges mismatch (-want +got):\n%s", diff)
	}
}
