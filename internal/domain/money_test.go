package domain

import "testing"

func TestMoney_Validate(t *testing.T) {
	tests := []struct {
		name    string
		money   Money
		wantErr bool
	}{
		{
			name:  "valid",
			money: Money{MinorAmount: 100, Currency: CurrencyPLN},
		},
		{
			name:    "zero amount",
			money:   Money{MinorAmount: 0, Currency: CurrencyPLN},
			wantErr: true,
		},
		{
			name:    "negative amount",
			money:   Money{MinorAmount: -1, Currency: CurrencyPLN},
			wantErr: true,
		},
		{
			name:    "invalid currency",
			money:   Money{MinorAmount: 100, Currency: Currency("XXX")},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.money.Validate()
			if tt.wantErr && err == nil {
				t.Fatalf("expected error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
