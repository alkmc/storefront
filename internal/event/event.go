// Package event defines the domain events published through the outbox.
package event

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
)

const (
	TypeCreated   = "product.created"
	TypeUpdated   = "product.updated"
	TypeDeleted   = "product.deleted"
	TypePurchased = "product.purchased"

	// schemaVersion is the payload contract this build writes and reads.
	schemaVersion = 1
	// unversionedSchema applies to payloads written before the schemaVersion field existed.
	unversionedSchema = 1
)

var (
	// ErrUndeliverable marks a permanent, non-retryable publish rejection (poison).
	ErrUndeliverable = errors.New("undeliverable")
	// ErrUnprocessable marks a consumed event that no retry can apply.
	ErrUnprocessable = errors.New("unprocessable")
)

type (
	// Event describes a product change, with a v7 EventID for consumer deduplication.
	Event struct {
		SchemaVersion int       `json:"schemaVersion"`
		EventID       uuid.UUID `json:"eventId"`
		Type          string    `json:"type"`
		ProductID     uuid.UUID `json:"productId"`
		Version       int64     `json:"version"`
		OccurredAt    time.Time `json:"occurredAt"`
		Quantity      int64     `json:"quantity,omitzero"`
		Stock         int64     `json:"stock"`
	}
	// Record is a stored outbox row ready to publish without re-parsing its payload.
	Record struct {
		MessageID uuid.UUID
		Type      string
		Payload   []byte
	}
)

// New builds an event with a generated v7 id and the current time.
func New(eventType string, p domain.Product) Event {
	return Event{
		SchemaVersion: schemaVersion,
		EventID:       uuid.NewV7(),
		Type:          eventType,
		ProductID:     uuid.UUID(p.ID),
		Version:       p.Version,
		OccurredAt:    time.Now(),
		Stock:         p.Stock,
	}
}

// NewPurchased builds a purchase event carrying the purchased quantity.
func NewPurchased(p domain.Product, qty int64) Event {
	e := New(TypePurchased, p)
	e.Quantity = qty
	return e
}

// Decode parses the payload and rejects one that breaks the contract with ErrUnprocessable.
func Decode(payload []byte) (Event, error) {
	var e Event
	if err := json.Unmarshal(payload, &e); err != nil {
		return Event{}, fmt.Errorf("%w: decode payload: %w", ErrUnprocessable, err)
	}
	if err := e.validate(); err != nil {
		return Event{}, fmt.Errorf("%w: %w", ErrUnprocessable, err)
	}
	return e, nil
}

func (e Event) validate() error {
	if v := cmp.Or(e.SchemaVersion, unversionedSchema); v != schemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d", v)
	}
	switch e.Type {
	case TypeCreated, TypeUpdated, TypeDeleted, TypePurchased:
	default:
		return fmt.Errorf("unknown type %q", e.Type)
	}
	if e.EventID == uuid.Nil() {
		return errors.New("missing eventId")
	}
	if e.ProductID == uuid.Nil() {
		return errors.New("missing productId")
	}
	if e.Version < 1 {
		return fmt.Errorf("version must be positive, got %d", e.Version)
	}
	if e.Stock < 0 {
		return fmt.Errorf("stock must not be negative, got %d", e.Stock)
	}
	if purchased := e.Type == TypePurchased; e.Quantity < 0 || purchased != (e.Quantity > 0) {
		return fmt.Errorf("quantity %d does not fit type %s", e.Quantity, e.Type)
	}
	return nil
}
