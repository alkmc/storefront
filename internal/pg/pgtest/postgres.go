//go:build integration

// Package pgtest starts throwaway Postgres containers for integration tests.
package pgtest

import (
	"net/url"
	"strings"
	"testing"

	"github.com/alkmc/storefront/postgres"
	"github.com/alkmc/storefront/postgres/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	// keep in sync with compose.yaml.
	postgresImage = "postgres:19"

	dbName     = "testdb"
	dbPassword = "testpassword"
)

// Roles created by postgres/roles.sql.
const (
	Migrator      = "migrator"
	APIServer     = "api_server"
	EventConsumer = "event_consumer"
)

// Pool starts a Postgres container and returns a ready pool on an empty database.
func Pool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return open(t, run(t))
}

// MigratedPool starts a migrated Postgres container and returns a pool logged in as role.
func MigratedPool(t *testing.T, role string) *pgxpool.Pool {
	t.Helper()
	dsn := run(t)
	migrate(t, dsn)
	return open(t, loginAs(t, dsn, role))
}

// As returns another pool on the same database, logged in as role.
func As(t *testing.T, pool *pgxpool.Pool, role string) *pgxpool.Pool {
	t.Helper()
	return open(t, loginAs(t, pool.Config().ConnString(), role))
}

// run starts the container, terminates it on cleanup and returns the DSN of the migrator.
func run(t *testing.T) string {
	t.Helper()
	ctx := t.Context()

	container, err := tcpostgres.Run(
		ctx,
		postgresImage,
		tcpostgres.WithDatabase(dbName),
		tcpostgres.WithPassword(dbPassword),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(postgres.Roles),
			ContainerFilePath: "/docker-entrypoint-initdb.d/roles.sql",
			FileMode:          0o644,
		}),
		testcontainers.WithEnv(map[string]string{
			"PG_MIGRATOR_PASSWORD":       dbPassword,
			"PG_API_SERVER_PASSWORD":     dbPassword,
			"PG_EVENT_CONSUMER_PASSWORD": dbPassword,
		}),
		tcpostgres.BasicWaitStrategies(),
	)
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Logf("terminate pg container: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("run postgres container: %v", err)
	}

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("container connection string: %v", err)
	}

	return loginAs(t, dsn, Migrator)
}

// loginAs swaps the user in dsn, all test roles share one password.
func loginAs(t *testing.T, dsn, role string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(role, dbPassword)
	return u.String()
}

// migrate applies the full schema over a short-lived database/sql handle, goose needs one.
func migrate(t *testing.T, dsn string) {
	t.Helper()

	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse pg config: %v", err)
	}
	db := stdlib.OpenDB(*cfg)
	if _, err := migrations.Up(t.Context(), db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close migration db: %v", err)
	}
}

// open returns a pool that is closed on cleanup, before the container goes down.
func open(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()

	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatalf("create pg pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatalf("ping db: %v", err)
	}

	return pool
}
