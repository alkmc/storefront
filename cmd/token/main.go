// Command token prints a signed dev bearer token for api.rest and manual calls.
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
	sub := flag.String("sub", "", "user id claim, a fresh UUID when empty")
	ttl := flag.Duration("ttl", time.Hour, "token lifetime")
	flag.Parse()

	cfg, err := config.LoadAuth()
	if err != nil {
		fail("load auth: " + err.Error())
	}

	id, err := subID(*sub)
	if err != nil {
		fail("sub: " + err.Error())
	}

	token, err := auth.NewToken(cfg.JWTSecret.Reveal(), id, time.Now().Add(*ttl))
	if err != nil {
		fail("sign token: " + err.Error())
	}
	_, _ = fmt.Fprintln(os.Stdout, token)
}

func subID(sub string) (uuid.UUID, error) {
	if sub == "" {
		return uuid.NewV7(), nil
	}
	return uuid.Parse(sub)
}

func fail(msg string) {
	_, _ = fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}
