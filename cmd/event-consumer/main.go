package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alkmc/storefront/internal/bus"
	"github.com/alkmc/storefront/internal/config"
	"github.com/alkmc/storefront/internal/httpapi"
	"github.com/alkmc/storefront/internal/inventory"
	"github.com/alkmc/storefront/internal/pg"
	"github.com/alkmc/storefront/postgres/migrations"
	"golang.org/x/sync/errgroup"
)

// shareGroup names the Kafka group whose members split the product events between them.
const shareGroup = "storefront.inventory"

const (
	// internalAddr matches the probe port in k8s/event-consumer/deployment.yaml.
	internalAddr = ":8081"
	// probeTimeout bounds reading a probe request and closing the server.
	probeTimeout = 2 * time.Second
)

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

	probes := httpapi.NewInternalHandler(pool)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", probes.Healthz)
	mux.HandleFunc("GET /readyz", probes.Readyz)
	internalSrv := httpapi.NewInternalServer(
		mux,
		httpapi.ServerCfg{
			Addr:            internalAddr,
			ReadTimeout:     probeTimeout,
			ShutdownTimeout: probeTimeout,
		},
		logger,
	)

	eg, ctx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		return internalSrv.Run(ctx)
	})
	eg.Go(func() error {
		consumer.Run(ctx)
		return nil
	})
	if err := eg.Wait(); err != nil {
		return err
	}
	logger.Info("event consumer shutdown completed")
	return nil
}
