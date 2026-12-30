package domain

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// ErrIdempotencyMismatch signals a reused idempotency key with a different payload.
var ErrIdempotencyMismatch = errors.New("domain: idempotency key reused with different payload")

// MaxIdempotencyKeyLen bounds the opaque key both transports accept.
const MaxIdempotencyKeyLen = 255

// IdempotencyKey is the caller-supplied opaque key that makes orders and restocks replay-safe.
type IdempotencyKey string

// Validate accepts only printable ASCII, since gRPC metadata allows nothing else.
func (k IdempotencyKey) Validate() error {
	if k == "" {
		return errors.New("the idempotency key is empty")
	}
	if len(k) > MaxIdempotencyKeyLen {
		return fmt.Errorf("the idempotency key must be at most %d bytes", MaxIdempotencyKeyLen)
	}
	if strings.ContainsFunc(string(k), notPrintableASCII) {
		return errors.New("the idempotency key must contain only printable ASCII characters")
	}
	return nil
}

func notPrintableASCII(r rune) bool {
	return r > unicode.MaxASCII || !unicode.IsPrint(r)
}
