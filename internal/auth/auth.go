// Package auth signs and verifies bearer tokens and carries the caller identity in context.
package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

// ErrInvalidToken covers every verification failure and maps to a bare 401.
var ErrInvalidToken = errors.New("invalid token")

// RoleAdmin lets its holder manage products.
const RoleAdmin = "admin"

// Identity is the caller a token was issued to.
type Identity struct {
	UserID uuid.UUID
	Admin  bool
}

type claims struct {
	jwt.RegisteredClaims
	Roles []string `json:"roles,omitempty"`
}

// NewToken signs an HS256 JWT with the claims struct Verify reads, so the two cannot drift apart.
func NewToken(secret string, sub uuid.UUID, exp time.Time, roles ...string) (string, error) {
	c := claims{Subject: sub.String(), ExpiresAt: jwt.NewNumericDate(exp), Roles: roles}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString([]byte(secret))
}

// Verifier checks HS256 JWTs signed with a shared secret.
type Verifier struct {
	secret []byte
	parser *jwt.Parser
}

// NewVerifier builds a Verifier around the shared secret.
func NewVerifier(secret string) *Verifier {
	return new(Verifier{
		secret: []byte(secret),
		// the allowlist keeps alg "none" and RS256 key confusion away from the signature check
		parser: jwt.NewParser(
			jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
			jwt.WithExpirationRequired(),
		),
	})
}

// Verify validates a compact HS256 JWT and returns the caller.
func (v *Verifier) Verify(token string) (Identity, error) {
	var c claims
	if _, err := v.parser.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) {
		return v.secret, nil
	}); err != nil {
		return Identity{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	sub, err := uuid.Parse(c.Subject)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: sub is not a uuid: %w", ErrInvalidToken, err)
	}
	return Identity{UserID: sub, Admin: slices.Contains(c.Roles, RoleAdmin)}, nil
}

// BearerToken extracts the token from an RFC 6750 Authorization value, ignoring scheme case.
func BearerToken(header string) (string, bool) {
	const scheme = "Bearer "
	if len(header) < len(scheme) || !strings.EqualFold(header[:len(scheme)], scheme) {
		return "", false
	}
	return header[len(scheme):], true
}

// ctxKey is unexported so only this package can set the identity.
type ctxKey struct{}

// WithIdentity returns a context carrying the authenticated caller.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext returns the authenticated caller, ok is false when the context has none.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}

// UserID returns the authenticated caller id, ok is false when the context has none.
func UserID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := FromContext(ctx)
	return id.UserID, ok
}
