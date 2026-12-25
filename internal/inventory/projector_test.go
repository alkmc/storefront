package inventory

import (
	"context"
	"errors"
	"testing"

	"github.com/alkmc/storefront/internal/event"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestApplyErr(t *testing.T) {
	tests := []struct {
		name          string
		err           error
		wantPermanent bool
	}{
		{
			name:          "success",
			err:           nil,
			wantPermanent: false,
		},
		{
			name:          "numeric overflow",
			err:           &pgconn.PgError{Code: "22003"},
			wantPermanent: true,
		},
		{
			name:          "check violation",
			err:           &pgconn.PgError{Code: "23514"},
			wantPermanent: true,
		},
		{
			name:          "server shutdown",
			err:           &pgconn.PgError{Code: "57P01"},
			wantPermanent: false,
		},
		{
			name:          "timeout",
			err:           context.DeadlineExceeded,
			wantPermanent: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := applyErr(tt.err)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
			if got := errors.Is(err, event.ErrUnprocessable); got != tt.wantPermanent {
				t.Errorf("err = %v, want unprocessable %t", err, tt.wantPermanent)
			}
		})
	}
}
