package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	catalogv1 "github.com/alkmc/storefront/api/gen/catalog/v1"
	orderv1 "github.com/alkmc/storefront/api/gen/order/v1"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

type (
	// ServerCfg carries the gRPC server settings.
	ServerCfg struct {
		Addr            string
		RequestTimeout  time.Duration
		MaxRequestBytes int
		ShutdownTimeout time.Duration
		// Reflection enables server reflection for CLI tooling in dev, keep it off in prod.
		Reflection bool
	}
	// Server serves the gRPC API over the product service.
	Server struct {
		cfg ServerCfg
		svc processor
		log *slog.Logger
		ver verifier
	}
)

// NewServer configures a gRPC server for svc.
func NewServer(cfg ServerCfg, svc processor, v verifier, log *slog.Logger) (*Server, error) {
	if cfg.RequestTimeout <= 0 {
		return nil, fmt.Errorf("request timeout must be positive, got %v", cfg.RequestTimeout)
	}
	return new(Server{cfg: cfg, svc: svc, log: log, ver: v}), nil
}

// Run serves until ctx is canceled, then stops gracefully.
func (s *Server) Run(ctx context.Context) error {
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("grpc listen: %w", err)
	}

	srv := s.newServer()

	eg, ctx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		s.log.Info("starting grpc server", slog.String("address", s.cfg.Addr))
		if err := srv.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			return fmt.Errorf("grpc serve: %w", err)
		}
		return nil
	})
	eg.Go(func() error {
		<-ctx.Done()
		s.log.Info("shutting down grpc server", slog.String("address", s.cfg.Addr))
		force := time.AfterFunc(s.cfg.ShutdownTimeout, srv.Stop)
		defer force.Stop()
		srv.GracefulStop()
		return nil
	})

	return eg.Wait()
}

// newServer assembles the grpc.Server with interceptors and registered services.
func (s *Server) newServer() *grpc.Server {
	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			logging(s.log),
			recovery(s.log),
			timeout(s.cfg.RequestTimeout),
			requireAuth(s.ver, s.log),
		),
		grpc.MaxRecvMsgSize(s.cfg.MaxRequestBytes),
	)
	h := NewHandler(s.svc, s.log)
	catalogv1.RegisterProductServiceServer(srv, h)
	orderv1.RegisterOrderServiceServer(srv, h)
	healthgrpc.RegisterHealthServer(srv, health.NewServer())
	if s.cfg.Reflection {
		reflection.Register(srv)
		s.log.Info("grpc reflection enabled")
	}
	return srv
}
