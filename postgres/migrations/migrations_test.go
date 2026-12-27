//go:build integration

package migrations_test

import (
	"strings"
	"testing"

	"github.com/alkmc/storefront/internal/pg/pgtest"
	"github.com/alkmc/storefront/postgres/migrations"
)

// versionTableMissing selects true while goose's version table does not exist.
const versionTableMissing = "SELECT to_regclass('goose_db_version') IS NULL"

// TestVerify_EmptyDatabase proves Verify reports an outdated schema without creating goose's version table.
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

func TestVerify_MigratedDatabase(t *testing.T) {
	pool := pgtest.MigratedPool(t)

	if err := migrations.Verify(t.Context(), pool.Config().ConnString()); err != nil {
		t.Fatalf("Verify() error = %v, want nil", err)
	}
}
