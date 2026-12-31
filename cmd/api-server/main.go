package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alkmc/storefront/internal/auth"
	"github.com/alkmc/storefront/internal/bus"
	"github.com/alkmc/storefront/internal/cache"
	"github.com/alkmc/storefront/internal/config"
	"github.com/alkmc/storefront/internal/grpcapi"
	"github.com/alkmc/storefront/internal/httpapi"
	"github.com/alkmc/storefront/internal/outbox"
	"github.com/alkmc/storefront/internal/pg"
	"github.com/alkmc/storefront/internal/service"
	"github.com/alkmc/storefront/internal/store"
	"github.com/alkmc/storefront/postgres/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valkey-io/valkey-go"
	"golang.org/x/sync/errgroup"
)

// httpIdleTimeout closes idle keep-alive connections so they don't hold server resources.
const httpIdleTimeout = 60 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("application failed", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	slog.SetDefault(config.Log{}.NewLogger(os.Stdout))

	cfg, err := config.Load()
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

	pool, err := pg.Open(ctx, pg.Config{
		DSN:             cfg.Postgres.DSN(),
		MaxConns:        cfg.Postgres.MaxOpenConns,
		MinConns:        cfg.Postgres.MaxIdleConns,
		MaxConnLifetime: cfg.Postgres.ConnMaxLifetime,
	})
	if err != nil {
		return err
	}
	logger.Info("successfully connected to db")
	defer func() {
		pool.Close()
		logger.Info("connection to db closed")
	}()

	relayPool, err := openRelayPool(ctx, cfg.Postgres)
	if err != nil {
		return err
	}
	defer relayPool.Close()

	client, err := openValkey(cfg.Valkey, logger)
	if err != nil {
		return err
	}
	defer func() {
		client.Close()
		logger.Info("connection to valkey closed")
	}()

	pub := bus.NewPublisher(cfg.Kafka.Brokers)
	defer pub.Close()

	storage := store.NewPostgres(pool, cfg.Idempotency.TTL)
	vCache := cache.New(client, cache.Config{
		TTL:     cfg.Valkey.TTL,
		NegTTL:  cfg.Valkey.NegTTL,
		Timeout: cfg.Valkey.Timeout,
	})
	svc := service.NewService(storage, vCache, cfg.Service.LoadTimeout, logger)
	ih := httpapi.NewInternalHandler(storage)

	relay := outbox.New(relayPool, pub, outbox.Config{
		BatchSize:      cfg.Outbox.BatchSize,
		PollInterval:   cfg.Outbox.PollInterval,
		PublishTimeout: cfg.Outbox.PublishTimeout,
		MaxAttempts:    cfg.Outbox.MaxAttempts,
	}, logger)
	janitor := store.NewJanitor(storage, cfg.Idempotency.PurgeInterval, logger)

	if err := serve(ctx, cfg, svc, ih, relay, janitor, logger); err != nil {
		return err
	}
	logger.Info("server shutdown completed")
	return nil
}

// serve runs the servers, the outbox relay and the janitor until the first failure or shutdown signal.
func serve(
	ctx context.Context,
	cfg config.Config,
	svc *service.Service,
	ih *httpapi.InternalHandler,
	relay *outbox.Relay,
	janitor *store.Janitor,
	logger *slog.Logger,
) error {
	verifier := auth.NewVerifier(cfg.Auth.JWTSecret.Reveal())

	apiSrv, err := newAPIServer(cfg, svc, verifier, logger)
	if err != nil {
		return err
	}

	internalSrv := httpapi.NewInternalServer(
		httpapi.NewInternalMux(ih),
		httpapi.ServerCfg{
			Addr:            cfg.HTTP.InternalAddress(),
			ReadTimeout:     cfg.RequestTimeout,
			ShutdownTimeout: cfg.ShutdownTimeout,
		},
		logger,
	)

	grpcSrv, err := grpcapi.NewServer(
		grpcapi.ServerCfg{
			Addr:            cfg.GRPC.Address(),
			RequestTimeout:  cfg.RequestTimeout,
			MaxRequestBytes: int(cfg.GRPC.MaxRequestBytes),
			ShutdownTimeout: cfg.ShutdownTimeout,
			Reflection:      cfg.GRPC.Reflection,
		},
		svc, verifier, logger,
	)
	if err != nil {
		return fmt.Errorf("create grpc server: %w", err)
	}

	eg, ctx := errgroup.WithContext(ctx)
	eg.Go(func() error { return apiSrv.Run(ctx) })
	eg.Go(func() error { return internalSrv.Run(ctx) })
	eg.Go(func() error { return grpcSrv.Run(ctx) })
	eg.Go(func() error { return relay.Run(ctx) })
	eg.Go(func() error { return janitor.Run(ctx) })
	return eg.Wait()
}

func newAPIServer(
	cfg config.Config, svc *service.Service, v *auth.Verifier, l *slog.Logger,
) (*httpapi.Server, error) {
	mw, err := httpapi.NewMiddleware(httpapi.MiddlewareCfg{
		MaxBodyBytes:       cfg.HTTP.MaxBodyBytes,
		CompressMinBytes:   cfg.HTTP.CompressMinBytes,
		CORSAllowedOrigins: cfg.HTTP.CORSAllowedOrigins,
		CORSMaxAge:         cfg.HTTP.CORSMaxAge,
		HSTSEnabled:        cfg.HTTP.HSTSEnabled,
		HSTSMaxAge:         cfg.HTTP.HSTSMaxAge,
		RequestTimeout:     cfg.RequestTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("create http middleware: %w", err)
	}

	h := httpapi.NewHandler(svc, l)
	return httpapi.NewPublicServer(
		mw(httpapi.NewMux(h, httpapi.Auth(v))),
		httpapi.ServerCfg{
			Addr:            cfg.HTTP.Address(),
			ReadTimeout:     cfg.RequestTimeout,
			WriteTimeout:    cfg.RequestTimeout + config.ResponseMargin,
			IdleTimeout:     httpIdleTimeout,
			ShutdownTimeout: cfg.ShutdownTimeout,
		},
		l,
	), nil
}

// openRelayPool gives the relay a connection of its own, so busy request handlers can't starve it.
func openRelayPool(ctx context.Context, cfg config.Postgres) (*pgxpool.Pool, error) {
	return pg.Open(ctx, pg.Config{
		DSN:             cfg.DSN(),
		MaxConns:        1,
		MaxConnLifetime: cfg.ConnMaxLifetime,
	})
}

// openValkey keeps Valkey optional for startup and reads.
func openValkey(cfg config.Valkey, l *slog.Logger) (valkey.Client, error) {
	client, err := valkey.NewClient(valkey.ClientOption{
		InitAddress:       []string{cfg.Address()},
		Password:          cfg.Password.Reveal(),
		SelectDB:          cfg.DB,
		ForceSingleClient: true,
		DisableRetry:      true,
	})
	if client == nil {
		return nil, fmt.Errorf("create valkey client: %w", err)
	}
	if err != nil {
		l.Warn("valkey unavailable, product reads go to the database", slog.Any("error", err))
		return client, nil
	}
	l.Info("successfully connected to valkey")
	return client, nil
}
