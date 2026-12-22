//go:build !tinygo && !goscript

package mysql

import (
	"strings"

	mysql2 "github.com/go-sql-driver/mysql"
)

// parseDSN extracts the database name from a MySQL driver DSN.
func parseDSN(dsn string) (string, error) {
	// Return directly for an empty DSN or plain "/dbname" path without allocating
	// a full mysql.Config.
	if dsn == "" {
		return "", nil
	}
	if dsn[0] == '/' && !strings.ContainsAny(dsn[1:], "/?%") {
		return dsn[1:], nil
	}

	// Fall back to full MySQL DSN parsing for credentials, addresses, escapes,
	// and query parameters.
	cfg, err := mysql2.ParseDSN(dsn)
	if err != nil {
		return "", err
	}
	return cfg.DBName, nil
}
