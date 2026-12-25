package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/alkmc/storefront/internal/bus"
	"github.com/alkmc/storefront/internal/config"
	"github.com/alkmc/storefront/internal/inventory"
	"github.com/alkmc/storefront/internal/pg"
	"github.com/alkmc/storefront/migrations"
)

// shareGroup names the Kafka group whose members split the product events between them.
const shareGroup = "storefront.inventory"

func main() {
	if err := run(); err != nil {
		slog.Error("event consumer failed", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	slog.SetDefault(config.Log{}.NewLogger(os.Stdout))

	cfg, err := config.LoadEventConsumer()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := cfg.Log.NewLogger(os.Stdout)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := migrations.Verify(ctx, cfg.Postgres.DSN()); err != nil {
		return err
	}
	pool, err := pg.Open(ctx,
		pg.Config{
			DSN:             cfg.Postgres.DSN(),
			MaxConns:        cfg.Postgres.MaxOpenConns,
			MinConns:        cfg.Postgres.MaxIdleConns,
			MaxConnLifetime: cfg.Postgres.ConnMaxLifetime,
		})
	if err != nil {
		return err
	}
	defer pool.Close()

	projector := inventory.NewProjector(pool)
	consumer := bus.NewConsumer(cfg.Kafka.Brokers, shareGroup, projector.Apply, logger)
	consumer.Run(ctx)
	logger.Info("event consumer shutdown completed")
	return nil
}
