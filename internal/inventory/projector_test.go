package inventory

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsDataError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "numeric overflow",
			err:  &pgconn.PgError{Code: "22003"},
			want: true,
		},
		{
			name: "check violation",
			err:  &pgconn.PgError{Code: "23514"},
			want: true,
		},
		{
			name: "server shutdown",
			err:  &pgconn.PgError{Code: "57P01"},
			want: false,
		},
		{
			name: "timeout",
			err:  context.DeadlineExceeded,
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isDataError(tt.err); got != tt.want {
				t.Errorf("isDataError(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}
