package mysql

import (
	"slices"
	"strings"
	"testing"
)

// TestModifyColumnKeepsTable changes column types and positions, and expects
// each row, the column order and the primary key to stay as the statement says.
func TestModifyColumnKeepsTable(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		for _, tc := range []struct {
			name, statement string
			// columns are the table's columns in order after the statement.
			columns string
			// row is the row of id 1 in that order.
			row string
		}{
			{"key", "MODIFY COLUMN id BIGINT", "g,id,n,m", "[7,1,3,4]"},
			{"in place", "MODIFY COLUMN n BIGINT", "g,id,n,m", "[7,1,3,4]"},
			{"first", "MODIFY COLUMN m BIGINT FIRST", "m,g,id,n", "[4,7,1,3]"},
			{"after a later column", "MODIFY COLUMN g BIGINT AFTER n", "id,n,g,m", "[1,3,7,4]"},
			{"after the last column", "MODIFY COLUMN g BIGINT AFTER m", "id,n,m,g", "[1,3,4,7]"},
			{"after an earlier column", "MODIFY COLUMN m BIGINT AFTER g", "g,m,id,n", "[7,4,1,3]"},
			{"renamed", "CHANGE COLUMN n k BIGINT", "g,id,k,m", "[7,1,3,4]"},
			{"added", "ADD COLUMN a INT DEFAULT 9 FIRST", "a,g,id,n,m", "[9,7,1,3,4]"},
			{"dropped", "DROP COLUMN n", "g,id,m", "[7,1,4]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Key the table by its columns in reverse.
				ctx, engine, _ := openEditorTestTable(t, format, "a",
					"CREATE TABLE a (g INT, id INT, n INT, m INT, PRIMARY KEY (id, g))",
					"INSERT INTO a VALUES (7, 1, 3, 4), (7, 2, 5, 6)")
				if _, err := queryIndexTest(ctx, engine, "ALTER TABLE a "+tc.statement); err != nil {
					t.Fatal(err)
				}

				// Read the row and the columns.
				if got := queryRowStrings(t, ctx, engine, "SELECT * FROM a WHERE id = 1"); !slices.Equal(got, []string{tc.row}) {
					t.Errorf("row is %v, want %s", got, tc.row)
				}
				database, err := engine.Analyzer.Catalog.Database(ctx, ctx.GetCurrentDatabase())
				if err != nil {
					t.Fatal(err)
				}
				found, _, err := database.GetTableInsensitive(ctx, "a")
				if err != nil {
					t.Fatal(err)
				}
				table := found.(*Table)
				var columns, key []string
				for _, column := range table.schema.Schema {
					columns = append(columns, column.Name)
				}
				for _, ord := range table.schema.PkOrdinals {
					key = append(key, table.schema.Schema[ord].Name)
				}
				if got := strings.Join(columns, ","); got != tc.columns {
					t.Errorf("columns are %s, want %s", got, tc.columns)
				}
				if got := strings.Join(key, ","); got != "id,g" {
					t.Errorf("the primary key is (%s), want (id,g)", got)
				}

				// The key still refuses a second row.
				if _, err := queryIndexTest(ctx, engine, "INSERT INTO a (g, id) VALUES (7, 1)"); err == nil {
					t.Error("the table took a second row with the same key")
				}
			})
		}
	})
}

// TestModifyColumnRefusesLoss refuses a type that cannot hold a stored value,
// and leaves the rows as they were.
func TestModifyColumnRefusesLoss(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		ctx, engine, _ := openEditorTestTable(t, format, "a",
			"CREATE TABLE a (id INT PRIMARY KEY, n INT)", "INSERT INTO a VALUES (1, 300), (2, -5), (3, NULL)")
		for _, typ := range []string{"TINYINT", "INT UNSIGNED", "INT NOT NULL"} {
			if _, err := queryIndexTest(ctx, engine, "ALTER TABLE a MODIFY COLUMN n "+typ); err == nil {
				t.Errorf("changed the column to %s", typ)
			}
			want := []string{"[1,300]", "[2,-5]", "[3,<nil>]"}
			if got := queryRowStrings(t, ctx, engine, "SELECT * FROM a"); !slices.Equal(got, want) {
				t.Fatalf("rows are %v after %s, want %v", got, typ, want)
			}
		}
	})
}
