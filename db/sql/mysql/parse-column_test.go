package mysql

import (
	"reflect"
	"testing"

	"github.com/dolthub/go-mysql-server/sql/types"
)

// TestPlainColumnTypesMatchGrammar reads every plain type directly and with the
// SQL grammar, and expects the same SQL type or refusal.
func TestPlainColumnTypesMatchGrammar(t *testing.T) {
	// Try each name alone and with sizes and signs, whether or not they suit it.
	for _, name := range plainColumnTypes {
		for _, suffix := range []string{"", "(1)", "(6)", "(20)", "(768)", "(10,2)", " unsigned", "(10) unsigned", "(10,2) unsigned"} {
			plain := plainColumnType(name + suffix)
			if plain == nil {
				t.Errorf("%s%s: not read directly", name, suffix)
				continue
			}

			// A form the grammar refuses never comes from a stored type.
			parsed, err := grammarColumnType(name + suffix)
			if err != nil {
				continue
			}
			want, wantErr := types.ColumnTypeToType(parsed)
			got, gotErr := types.ColumnTypeToType(plain)
			if (gotErr == nil) != (wantErr == nil) || !reflect.DeepEqual(got, want) {
				t.Errorf("%s%s: %v, %v, want %v, %v", name, suffix, got, gotErr, want, wantErr)
			}
		}
	}

	// Leave every other form to the grammar.
	for _, other := range []string{"BIGINT", "varchar(10) CHARACTER SET latin1", "enum('a')", "varchar(max)", "bigint(", "decimal(1,)", "decimal(1, 2)", "int zerofill"} {
		if plain := plainColumnType(other); plain != nil {
			t.Errorf("%s: read as %v", other, plain)
		}
	}
}
