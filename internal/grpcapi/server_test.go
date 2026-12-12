package grpcapi

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
	"uuid"

	catalogv1 "github.com/alkmc/storefront/api/gen/catalog/v1"
	"github.com/alkmc/storefront/internal/auth"
	"github.com/alkmc/storefront/internal/domain"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	reflectionService = "grpc.reflection.v1.ServerReflection"
	// Serve and GracefulStop race roughly evenly, so one run proves nothing.
	cancelRaceRuns = 200
)

func TestServer_Reflection(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
	}{
		{
			name:    "enabled registers reflection service",
			enabled: true,
		},
		{
			name:    "disabled omits reflection service",
			enabled: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(
				ServerCfg{RequestTimeout: testRequestTimeout, Reflection: tc.enabled},
				stubProcessor{},
				auth.NewVerifier(testJWTSecret),
				slog.New(slog.DiscardHandler),
			)
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			_, got := s.newServer().GetServiceInfo()[reflectionService]
			if got != tc.enabled {
				t.Errorf("reflection service registered = %v, want %v", got, tc.enabled)
			}
		})
	}
}

func TestNewServer_RequiresRequestTimeout(t *testing.T) {
	if _, err := NewServer(ServerCfg{}, stubProcessor{}, nil, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("NewServer without RequestTimeout succeeded, want an error")
	}
}

func TestServer_RunCanceledBeforeServe(t *testing.T) {
	cfg := ServerCfg{
		Addr:            "127.0.0.1:0",
		RequestTimeout:  time.Second,
		MaxRequestBytes: 1 << 20,
		ShutdownTimeout: time.Second,
	}
	log := slog.New(slog.DiscardHandler)

	for range cancelRaceRuns {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		srv, err := NewServer(cfg, stubProcessor{}, auth.NewVerifier(testJWTSecret), log)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		if err := srv.Run(ctx); err != nil {
			t.Fatalf("Run() = %v, want nil on shutdown", err)
		}
	}
}

// TestServer_RecoversHandlerPanic guards the wiring, since an unrecovered grpc-go panic kills the process.
func TestServer_RecoversHandlerPanic(t *testing.T) {
	client := newProductClient(t, stubProcessor{
		FindByIDFn: func(context.Context, domain.ProductID) (domain.Product, error) {
			panic("simulated handler panic")
		},
	})

	_, err := client.GetProduct(t.Context(), catalogv1.GetProductRequest_builder{
		Id: uuid.NewV7().String(),
	}.Build())
	if got := status.Code(err); got != codes.Internal {
		t.Fatalf("got code %v, want %v", got, codes.Internal)
	}
}

// TestServer_BoundsRequestTime proves the chain bounds a call that carries no client deadline.
func TestServer_BoundsRequestTime(t *testing.T) {
	var (
		left time.Duration
		ok   bool
	)
	client := newProductClient(t, stubProcessor{
		FindByIDFn: func(ctx context.Context, id domain.ProductID) (domain.Product, error) {
			var deadline time.Time
			deadline, ok = ctx.Deadline()
			left = time.Until(deadline)
			return domain.Product{ID: id}, nil
		},
	})

	if _, err := client.GetProduct(t.Context(), catalogv1.GetProductRequest_builder{
		Id: uuid.NewV7().String(),
	}.Build()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("handler ran without a deadline")
	}
	if left <= 0 || left > testRequestTimeout {
		t.Errorf("deadline %v away, want within (0, %v]", left, testRequestTimeout)
	}
}

// TestServer_AuthDeniesByDefault proves every registered unary RPC outside the public list needs a token,
// so a future method cannot ship open by omission.
func TestServer_AuthDeniesByDefault(t *testing.T) {
	conn, srv := newTestConn(t, stubProcessor{})

	var visited int
	for name, info := range srv.GetServiceInfo() {
		if strings.HasPrefix(name, "grpc.") {
			continue
		}
		for _, m := range info.Methods {
			full := "/" + name + "/" + m.Name
			if _, ok := publicMethods[full]; ok {
				continue
			}
			visited++
			err := conn.Invoke(t.Context(), full, &emptypb.Empty{}, &emptypb.Empty{})
			if status.Code(err) != codes.Unauthenticated {
				t.Errorf("%s: got %v, want Unauthenticated without a token", full, status.Code(err))
			}
		}
	}
	if visited == 0 {
		t.Fatal("no protected methods visited, the canary is vacuous")
	}
}
