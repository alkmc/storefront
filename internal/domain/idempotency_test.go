package domain

import (
	"strings"
	"testing"
)

func TestIdempotencyKey_Validate(t *testing.T) {
	tests := []struct {
		name    string
		key     IdempotencyKey
		wantErr bool
	}{
		{
			name:    "first and last printable",
			key:     " ~",
			wantErr: false,
		},
		{
			name:    "longest",
			key:     IdempotencyKey(strings.Repeat("k", MaxIdempotencyKeyLen)),
			wantErr: false,
		},
		{
			name:    "empty",
			key:     "",
			wantErr: true,
		},
		{
			name:    "over-long",
			key:     IdempotencyKey(strings.Repeat("k", MaxIdempotencyKeyLen+1)),
			wantErr: true,
		},
		{
			name:    "tab",
			key:     "\t",
			wantErr: true,
		},
		{
			name:    "DEL",
			key:     "\x7f",
			wantErr: true,
		},
		{
			name:    "non-ASCII letter",
			key:     "ż",
			wantErr: true,
		},
		{
			name:    "invalid UTF-8",
			key:     "\xff",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.key.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("got error %v, want error: %t", err, tt.wantErr)
			}
		})
	}
}
