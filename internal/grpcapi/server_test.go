package grpcapi

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
	"uuid"

	catalogv1 "github.com/alkmc/storefront/api/gen/catalog/v1"
	orderv1 "github.com/alkmc/storefront/api/gen/order/v1"
	"github.com/alkmc/storefront/internal/auth"
	"github.com/alkmc/storefront/internal/domain"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	reflectionService = "grpc.reflection.v1.ServerReflection"
	// Serve and GracefulStop race roughly evenly, so one run proves nothing.
	cancelRaceRuns = 200
)

var noLog = slog.New(slog.DiscardHandler)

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
				noLog,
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
	if _, err := NewServer(ServerCfg{}, stubProcessor{}, nil, noLog); err == nil {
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

	for range cancelRaceRuns {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		srv, err := NewServer(cfg, stubProcessor{}, auth.NewVerifier(testJWTSecret), noLog)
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

// TestServer_MethodAccess pins who may call every registered RPC, so a new one cannot ship undecided.
func TestServer_MethodAccess(t *testing.T) {
	want := map[string]string{
		catalogv1.ProductService_GetProduct_FullMethodName:     "anyone",
		catalogv1.ProductService_ListProducts_FullMethodName:   "anyone",
		catalogv1.ProductService_CreateProduct_FullMethodName:  "admin",
		catalogv1.ProductService_UpdateProduct_FullMethodName:  "admin",
		catalogv1.ProductService_DeleteProduct_FullMethodName:  "admin",
		catalogv1.ProductService_RestockProduct_FullMethodName: "admin",
		orderv1.OrderService_CreateOrder_FullMethodName:        "user",
		orderv1.OrderService_GetOrder_FullMethodName:           "user",
		orderv1.OrderService_ListOrders_FullMethodName:         "user",
	}

	conn, srv := newTestConn(t, stubProcessor{})
	got := make(map[string]string)
	for service, info := range srv.GetServiceInfo() {
		if strings.HasPrefix(service, "grpc.") {
			continue
		}
		for _, m := range info.Methods {
			method := "/" + service + "/" + m.Name
			got[method] = whoMayCall(t, conn, method)
		}
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("method access (-want +got):\n%s", diff)
	}
}

// whoMayCall looks only at auth errors, since the empty request fails in the handlers anyway.
func whoMayCall(t *testing.T, conn *grpc.ClientConn, method string) string {
	t.Helper()
	err := conn.Invoke(t.Context(), method, &emptypb.Empty{}, &emptypb.Empty{})
	if status.Code(err) != codes.Unauthenticated {
		return "anyone"
	}
	err = conn.Invoke(authCtx(t, uuid.NewV7()), method, &emptypb.Empty{}, &emptypb.Empty{})
	if status.Code(err) != codes.PermissionDenied {
		return "user"
	}
	return "admin"
}
