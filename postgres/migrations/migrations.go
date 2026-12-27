package migrations

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"
)

//go:embed *.sql
var sqlFiles embed.FS

var errSchemaOutdated = errors.New("schema outdated: run migrations")

// Up applies pending migrations under a session lock, so concurrent deploys apply each one once.
func Up(ctx context.Context, db *sql.DB) ([]*goose.MigrationResult, error) {
	p, err := newLockingProvider(db)
	if err != nil {
		return nil, err
	}
	results, err := p.Up(ctx)
	if err != nil {
		return nil, fmt.Errorf("apply migrations: %w", err)
	}
	return results, nil
}

// Down rolls back only the latest migration and is meant for local development.
func Down(ctx context.Context, db *sql.DB) (*goose.MigrationResult, error) {
	p, err := newLockingProvider(db)
	if err != nil {
		return nil, err
	}
	result, err := p.Down(ctx)
	if err != nil {
		return nil, fmt.Errorf("roll back migration: %w", err)
	}
	return result, nil
}

// Status lists applied and pending migrations without a lock, so it never blocks behind a running one.
func Status(ctx context.Context, db *sql.DB) ([]*goose.MigrationStatus, error) {
	p, err := newProvider(db)
	if err != nil {
		return nil, err
	}
	status, err := p.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("migration status: %w", err)
	}
	return status, nil
}

// Verify rejects a schema with pending migrations, without letting goose create its version table.
func Verify(ctx context.Context, dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("parse pg config: %w", err)
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { _ = db.Close() }()

	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping db: %w", err)
	}
	return checkSchema(ctx, db)
}

func checkSchema(ctx context.Context, db *sql.DB) error {
	exists, err := versionTableExists(ctx, db)
	if err != nil {
		return err
	}
	if !exists {
		return errSchemaOutdated
	}

	p, err := newProvider(db)
	if err != nil {
		return err
	}
	pending, err := p.HasPending(ctx)
	if err != nil {
		return fmt.Errorf("check pending migrations: %w", err)
	}
	if pending {
		return errSchemaOutdated
	}
	return nil
}

// tableChecker avoids StoreExtender, which may grow and break the assertion.
type tableChecker interface {
	TableExists(context.Context, database.DBTxConn) (bool, error)
}

// versionTableExists guards HasPending, which creates the version table when it is missing.
func versionTableExists(ctx context.Context, db *sql.DB) (bool, error) {
	store, err := database.NewStore(database.DialectPostgres, goose.DefaultTablename)
	if err != nil {
		return false, fmt.Errorf("create goose store: %w", err)
	}
	checker, ok := store.(tableChecker)
	if !ok {
		return false, errors.New("goose store cannot check whether the version table exists")
	}
	exists, err := checker.TableExists(ctx, db)
	if err != nil {
		return false, fmt.Errorf("check version table: %w", err)
	}
	return exists, nil
}

func newProvider(db *sql.DB, opts ...goose.ProviderOption) (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectPostgres, db, sqlFiles, opts...)
}

func newLockingProvider(db *sql.DB) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, fmt.Errorf("create session locker: %w", err)
	}
	return newProvider(db, goose.WithSessionLocker(locker))
}
