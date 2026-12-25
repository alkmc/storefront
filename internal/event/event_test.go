package event

import (
	"encoding/json/v2"
	"errors"
	"testing"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/google/go-cmp/cmp"
)

func TestDecode_RoundTrip(t *testing.T) {
	product := domain.Product{ID: domain.ProductID(uuid.NewV7()), Version: 3, Stock: 5}
	tests := []struct {
		name  string
		event Event
	}{
		{name: "created", event: New(TypeCreated, product)},
		{name: "updated", event: New(TypeUpdated, product)},
		{name: "deleted", event: New(TypeDeleted, domain.Product{ID: product.ID, Version: 4})},
		{name: "purchased", event: NewPurchased(product, 2)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Decode(encode(t, tt.event))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if diff := cmp.Diff(tt.event, got); diff != "" {
				t.Errorf("event mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestDecode_Unversioned accepts events published before the schemaVersion field existed.
func TestDecode_Unversioned(t *testing.T) {
	payload := `{"eventId":"` + uuid.NewV7().String() + `","type":"product.purchased","productId":"` +
		uuid.NewV7().String() + `","version":2,"occurredAt":"2026-12-24T10:00:00Z","quantity":1,"stock":4}`

	got, err := Decode([]byte(payload))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Quantity != 1 || got.Stock != 4 {
		t.Errorf("quantity/stock = %d/%d, want 1/4", got.Quantity, got.Stock)
	}
}

func TestDecode_Rejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Event)
	}{
		{name: "unknown schema version", mutate: func(e *Event) { e.SchemaVersion = 2 }},
		{name: "unknown type", mutate: func(e *Event) { e.Type = "product.renamed" }},
		{name: "missing event id", mutate: func(e *Event) { e.EventID = uuid.Nil() }},
		{name: "missing product id", mutate: func(e *Event) { e.ProductID = uuid.Nil() }},
		{name: "zero version", mutate: func(e *Event) { e.Version = 0 }},
		{name: "negative stock", mutate: func(e *Event) { e.Stock = -1 }},
		{name: "purchase without quantity", mutate: func(e *Event) { e.Quantity = 0 }},
		{name: "quantity without purchase", mutate: func(e *Event) { e.Type = TypeUpdated }},
		{name: "negative quantity", mutate: func(e *Event) { e.Type, e.Quantity = TypeUpdated, -1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := NewPurchased(domain.Product{ID: domain.ProductID(uuid.NewV7()), Version: 1}, 1)
			tt.mutate(&e)
			if _, err := Decode(encode(t, e)); !errors.Is(err, ErrUnprocessable) {
				t.Errorf("err = %v, want ErrUnprocessable", err)
			}
		})
	}

	t.Run("malformed payload", func(t *testing.T) {
		if _, err := Decode([]byte("{")); !errors.Is(err, ErrUnprocessable) {
			t.Errorf("err = %v, want ErrUnprocessable", err)
		}
	})
}

// encode marshals the event the way the outbox does.
func encode(t *testing.T, e Event) []byte {
	t.Helper()
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return payload
}
