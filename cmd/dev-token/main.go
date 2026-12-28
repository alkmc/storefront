// Command dev-token prints a signed dev bearer token for api.rest and manual calls.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/auth"
	"github.com/alkmc/storefront/internal/config"
)

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	sub := flag.String("sub", "", "user id claim, a fresh UUID when empty")
	ttl := flag.Duration("ttl", time.Hour, "token lifetime")
	admin := flag.Bool("admin", false, "grant the admin role")
	flag.Parse()

	cfg, err := config.LoadAuth()
	if err != nil {
		return fmt.Errorf("load auth: %w", err)
	}

	id, err := subID(*sub)
	if err != nil {
		return fmt.Errorf("sub: %w", err)
	}

	token, err := signToken(cfg.JWTSecret.Reveal(), id, *ttl, *admin)
	if err != nil {
		return fmt.Errorf("sign token: %w", err)
	}
	_, _ = fmt.Fprintf(os.Stderr, "token for %s, admin: %t, valid for %s\n", id, *admin, *ttl)
	_, _ = fmt.Fprintln(os.Stdout, token)
	return nil
}

func signToken(secret string, id uuid.UUID, ttl time.Duration, admin bool) (string, error) {
	var roles []string
	if admin {
		roles = []string{auth.RoleAdmin}
	}
	return auth.NewToken(secret, id, time.Now().Add(ttl), roles...)
}

func subID(sub string) (uuid.UUID, error) {
	if sub == "" {
		return uuid.NewV7(), nil
	}
	return uuid.Parse(sub)
}
