package domain

import "testing"

func TestNormalizePageSize(t *testing.T) {
	tests := []struct {
		name string
		size int
		want int
	}{
		{
			name: "negative means default",
			size: -1,
			want: DefaultPageSize,
		},
		{
			name: "zero means default",
			size: 0,
			want: DefaultPageSize,
		},
		{
			name: "smallest page",
			size: 1,
			want: 1,
		},
		{
			name: "largest page",
			size: MaxPageSize,
			want: MaxPageSize,
		},
		{
			name: "above max is lowered",
			size: MaxPageSize + 1,
			want: MaxPageSize,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizePageSize(tt.size)
			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}
