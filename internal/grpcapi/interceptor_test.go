package grpcapi

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
	"uuid"

	catalogv1 "github.com/alkmc/storefront/api/gen/catalog/v1"
	orderv1 "github.com/alkmc/storefront/api/gen/order/v1"
	"github.com/alkmc/storefront/internal/auth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestLoggingRecordsMethodAndCode(t *testing.T) {
	const method = "/catalog.v1.ProductService/GetProduct"

	var buf bytes.Buffer
	interceptor := logging(slog.New(slog.NewJSONHandler(&buf, nil)))
	_, err := interceptor(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: method},
		func(context.Context, any) (any, error) {
			return nil, status.Error(codes.NotFound, "nope")
		})

	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
	for _, want := range []string{method, "NotFound"} {
		if got := buf.String(); !strings.Contains(got, want) {
			t.Errorf("log missing %q: %s", want, got)
		}
	}
}

func TestRequireAuth(t *testing.T) {
	sub := uuid.NewV7()
	valid := "Bearer " + newToken(t, sub, time.Now().Add(time.Hour))
	admin := "Bearer " + newToken(t, sub, time.Now().Add(time.Hour), auth.RoleAdmin)

	tests := []struct {
		name     string
		method   string
		md       metadata.MD
		wantCode codes.Code
		wantUser bool
	}{
		{
			name:     "protected without metadata",
			method:   orderv1.OrderService_CreateOrder_FullMethodName,
			md:       nil,
			wantCode: codes.Unauthenticated,
			wantUser: false,
		},
		{
			name:     "protected with garbage token",
			method:   orderv1.OrderService_GetOrder_FullMethodName,
			md:       metadata.Pairs("authorization", "Bearer garbage"),
			wantCode: codes.Unauthenticated,
			wantUser: false,
		},
		{
			name:     "protected with valid token",
			method:   orderv1.OrderService_ListOrders_FullMethodName,
			md:       metadata.Pairs("authorization", valid),
			wantCode: codes.OK,
			wantUser: true,
		},
		{
			name:     "user method with admin token",
			method:   orderv1.OrderService_CreateOrder_FullMethodName,
			md:       metadata.Pairs("authorization", admin),
			wantCode: codes.OK,
			wantUser: true,
		},
		{
			name:     "public without token",
			method:   catalogv1.ProductService_GetProduct_FullMethodName,
			md:       nil,
			wantCode: codes.OK,
			wantUser: false,
		},
		{
			name:     "unlisted method denied by default",
			method:   "/future.v1.FutureService/New",
			md:       nil,
			wantCode: codes.Unauthenticated,
			wantUser: false,
		},
		{
			name:     "unlisted method with user token",
			method:   "/future.v1.FutureService/New",
			md:       metadata.Pairs("authorization", valid),
			wantCode: codes.PermissionDenied,
			wantUser: false,
		},
		{
			name:     "admin method with admin token",
			method:   catalogv1.ProductService_DeleteProduct_FullMethodName,
			md:       metadata.Pairs("authorization", admin),
			wantCode: codes.OK,
			wantUser: true,
		},
		{
			name:     "infrastructure without token",
			method:   "/grpc.health.v1.Health/Check",
			md:       nil,
			wantCode: codes.OK,
			wantUser: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			interceptor := requireAuth(auth.NewVerifier(testJWTSecret), slog.New(slog.DiscardHandler))
			ctx := t.Context()
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}
			var (
				gotUser uuid.UUID
				gotOK   bool
				called  bool
			)
			_, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{FullMethod: tt.method},
				func(ctx context.Context, _ any) (any, error) {
					called = true
					gotUser, gotOK = auth.UserID(ctx)
					return "ok", nil
				})

			if status.Code(err) != tt.wantCode {
				t.Fatalf("got code %v, want %v", status.Code(err), tt.wantCode)
			}
			wantCalled := tt.wantCode == codes.OK
			if called != wantCalled {
				t.Errorf("handler called: %t, want %t", called, wantCalled)
			}
			if gotOK != tt.wantUser {
				t.Errorf("caller id in context: %t, want %t", gotOK, tt.wantUser)
			}
			if tt.wantUser && gotUser != sub {
				t.Errorf("got user %v, want %v", gotUser, sub)
			}
		})
	}
}
