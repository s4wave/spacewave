package common

import (
	"strings"

	"github.com/s4wave/spacewave/db/kvtx"
)

// queries are the statements a transaction runs on one table, built once per
// store.
type queries struct {
	// get reads one key's value.
	get string
	// size counts the keys.
	size string
	// set writes one key's value.
	set string
	// scan reads keys and values in key order.
	scan scanQueries
	// scanKeys reads only the keys in key order, without loading values.
	scanKeys scanQueries
	// delete removes one key.
	delete string
	// exists checks one key.
	exists string
	// valueLen reads the length of one key's value.
	valueLen string
	// table is the table the statements read and write.
	table string
}

// scanQueries are the statements that read one set of columns in key order.
type scanQueries struct {
	// all reads every row.
	all string
	// prefix reads the rows between a prefix and its successor.
	prefix string
	// prefixUnbounded reads the rows from a prefix with no successor.
	prefixUnbounded string
}

// newScanQueries builds the statements that scan columns of table.
func newScanQueries(columns, table string) scanQueries {
	from := "SELECT " + columns + " FROM " + table
	return scanQueries{
		all:             from + " ORDER BY key",
		prefix:          from + " WHERE key >= ? AND key < ? ORDER BY key",
		prefixUnbounded: from + " WHERE key >= ? ORDER BY key",
	}
}

// selectPrefix returns the statement and arguments that read the rows whose
// keys have prefix.
func (s *scanQueries) selectPrefix(prefix []byte) (string, []any) {
	if len(prefix) == 0 {
		return s.all, nil
	}
	if upperBound, ok := kvtx.PrefixSuccessor(prefix); ok {
		return s.prefix, []any{prefix, upperBound}
	}
	return s.prefixUnbounded, []any{prefix}
}

// newQueries builds the statements for table.
func newQueries(table string) *queries {
	q := func(parts ...string) string { return strings.Join(parts, " ") }
	return &queries{
		get:      q("SELECT value FROM", table, "WHERE key = ?"),
		size:     q("SELECT COUNT(*) FROM", table),
		set:      q("INSERT OR REPLACE INTO", table, "(key, value) VALUES (?, ?)"),
		scan:     newScanQueries("key, value", table),
		scanKeys: newScanQueries("key", table),
		delete:   q("DELETE FROM", table, "WHERE key = ?"),
		exists:   q("SELECT 1 FROM", table, "WHERE key = ? LIMIT 1"),
		valueLen: q("SELECT length(value) FROM", table, "WHERE key = ?"),
		table:    table,
	}
}
