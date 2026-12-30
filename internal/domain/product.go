package domain

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
	"uuid"
)

var (
	// ErrNotFound signals a missing aggregate at the domain boundary.
	ErrNotFound = errors.New("domain: not found")
	// ErrUnavailable signals that a backing dependency is temporarily unavailable.
	ErrUnavailable = errors.New("domain: dependency unavailable")
	// ErrInsufficientStock signals a purchase for more units than are in stock.
	ErrInsufficientStock = errors.New("domain: insufficient stock")
	// ErrProductInUse signals a delete of a product that has recorded orders.
	ErrProductInUse = errors.New("domain: product in use")
)

const (
	// MaxProductNameLen is the width of products.name, Postgres counts it in characters.
	MaxProductNameLen = 100

	// maxInitialStock keeps products.stock far below its BIGINT limit, which leaves room to add units later.
	maxInitialStock = 1_000_000_000

	minPurchaseQuantity = 1
	// maxPurchaseQuantity caps a request so absurd quantities fail as invalid input, not insufficient stock.
	maxPurchaseQuantity = 10000
)

type (
	// ProductID identifies a product.
	ProductID uuid.UUID
	// Product represents a purchasable item in the system.
	Product struct {
		ID      ProductID
		Name    string
		Price   Money
		Stock   int64
		Version int64
	}
	// ProductPage is a single keyset page.
	ProductPage struct {
		Items   []Product
		HasMore bool
	}
)

// String returns the canonical UUID text of the product id.
func (id ProductID) String() string {
	return uuid.UUID(id).String()
}

// Validate checks the product against basic business rules.
func (p Product) Validate() error {
	if p.Name == "" {
		return errors.New("the product name is empty")
	}
	if utf8.RuneCountInString(p.Name) > MaxProductNameLen {
		return fmt.Errorf("the product name must be at most %d characters", MaxProductNameLen)
	}
	if strings.ContainsRune(p.Name, 0) {
		return errors.New("the product name must not contain NUL characters")
	}
	if err := p.Price.Validate(); err != nil {
		return err
	}
	if p.Stock < 0 {
		return errors.New("the product stock must not be negative")
	}
	if p.Stock > maxInitialStock {
		return fmt.Errorf("the product stock must be at most %d", maxInitialStock)
	}
	return nil
}

// NextCursor returns the id to resume after, or "" when this is the last page.
func (p ProductPage) NextCursor() string {
	if !p.HasMore || len(p.Items) == 0 {
		return ""
	}
	return p.Items[len(p.Items)-1].ID.String()
}

// ValidatePurchaseQuantity checks qty against the range a single order may buy.
func ValidatePurchaseQuantity(qty int64) error {
	if qty < minPurchaseQuantity || qty > maxPurchaseQuantity {
		return fmt.Errorf("quantity must be between %d and %d", minPurchaseQuantity, maxPurchaseQuantity)
	}
	return nil
}
