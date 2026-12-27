// Package postgres holds the script that creates the database accounts.
package postgres

import _ "embed"

// Roles is embedded so integration tests create the same accounts as compose.yaml.
//
//go:embed roles.sql
var Roles string
