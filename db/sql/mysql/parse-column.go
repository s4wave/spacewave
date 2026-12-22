package mysql

import (
	"context"
	"slices"
	"strings"

	"github.com/dolthub/vitess/go/vt/sqlparser"
	"github.com/pkg/errors"
)

// ParseColumnType parses a column type string to a sqlparser.ColumnType.
func ParseColumnType(typeStr string) (*sqlparser.ColumnType, error) {
	// Require a column type before constructing its parser input.
	if len(typeStr) == 0 {
		return nil, errors.New("column_type: empty string")
	}

	// Read the plain forms directly: a table parses its types each time it loads.
	if plain := plainColumnType(typeStr); plain != nil {
		return plain, nil
	}

	return grammarColumnType(typeStr)
}

// grammarColumnType parses a column type with the SQL grammar.
func grammarColumnType(typeStr string) (*sqlparser.ColumnType, error) {
	// Embed the column type in a single-column CREATE TABLE statement.
	// TODO: is there a "correct" way to parse the column type?
	var toParse strings.Builder
	_, _ = toParse.WriteString("CREATE TABLE t (v ")
	_, _ = toParse.WriteString(typeStr)
	_, _ = toParse.WriteString(")")

	// Parse the synthetic table statement and require its single column definition.
	stmt, _, err := sqlparser.ParseOne(context.Background(), toParse.String())
	if err != nil {
		return nil, err
	}
	ddl, ok := stmt.(*sqlparser.DDL)
	if !ok {
		return nil, errors.New("unexpected non-ddl statement while parsing column type")
	}
	if ddl.TableSpec == nil || len(ddl.TableSpec.Columns) != 1 {
		return nil, errors.New("unexpected table spec while parsing column type")
	}

	// Return the parsed type from the synthetic column definition.
	colType := ddl.TableSpec.Columns[0].Type
	return &colType, nil
}

// plainColumnTypes are the type names that plainColumnType reads. The SQL grammar
// gives each the same type when it stands alone, with a length, or with a length
// and a scale.
var plainColumnTypes = []string{
	"tinyint", "smallint", "mediumint", "int", "bigint", "float", "double", "decimal",
	"char", "varchar", "binary", "varbinary",
	"tinytext", "text", "mediumtext", "longtext", "tinyblob", "blob", "mediumblob", "longblob",
	"date", "time", "datetime", "timestamp", "year", "json", "bit",
}

// plainColumnType reads a type in the form its String method gives when it has no
// character set: a lowercase name, an optional length and scale, and an optional
// unsigned. It returns nil for any other form, which the SQL grammar reads.
func plainColumnType(typeStr string) *sqlparser.ColumnType {
	// Split off the sign and the length.
	name, unsigned := strings.CutSuffix(typeStr, " unsigned")
	name, size, sized := strings.Cut(name, "(")
	if !slices.Contains(plainColumnTypes, name) {
		return nil
	}
	typ := &sqlparser.ColumnType{Type: name, Unsigned: sqlparser.BoolVal(unsigned)}
	if !sized {
		return typ
	}

	// Read the length and the scale, which must be digits alone.
	size, closed := strings.CutSuffix(size, ")")
	length, scale, scaled := strings.Cut(size, ",")
	if !closed || !allDigits(length) || scaled && !allDigits(scale) {
		return nil
	}
	typ.Length = sqlparser.NewIntVal([]byte(length))
	if scaled {
		typ.Scale = sqlparser.NewIntVal([]byte(scale))
	}
	return typ
}

// allDigits reports whether text is a decimal number without a sign.
func allDigits(text string) bool {
	return text != "" && strings.Trim(text, "0123456789") == ""
}
