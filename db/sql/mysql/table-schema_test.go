package mysql

import (
	"testing"

	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestStoredTablesValidate validates the committed roots of tables with a
// composite key, and of tables that lost their auto-increment column.
func TestStoredTablesValidate(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		for name, statements := range map[string][]string{
			"composite key": {"CREATE TABLE a (g INT, id INT, n INT, PRIMARY KEY (id, g))", "INSERT INTO a VALUES (1, 2, 3)"},
			"modified": {
				"CREATE TABLE a (id BIGINT PRIMARY KEY AUTO_INCREMENT, n INT)", "INSERT INTO a (n) VALUES (1), (2)",
				"ALTER TABLE a MODIFY COLUMN id BIGINT NOT NULL",
			},
			"dropped": {
				"CREATE TABLE a (id BIGINT AUTO_INCREMENT, n INT PRIMARY KEY, UNIQUE KEY by_id (id))", "INSERT INTO a (n) VALUES (1), (2)",
				"DROP INDEX by_id ON a", "ALTER TABLE a DROP COLUMN id",
			},
			"kept": {
				"CREATE TABLE a (id BIGINT PRIMARY KEY AUTO_INCREMENT, n INT)", "INSERT INTO a (n) VALUES (1), (2)",
				"ALTER TABLE a ADD COLUMN m INT",
			},
		} {
			t.Run(name, func(t *testing.T) {
				// Commit the table.
				database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
				runMysqlTx(t, t.Context(), database, true, statements...)

				// Load its root as a reader that validates does.
				ctx, _, tx := openProbe(t, database, false)
				table := probeTable(t, ctx, tx, "a")
				root, err := LoadTableRoot(ctx, table.bcs)
				if err != nil {
					t.Fatal(err)
				}
				if got, want := !root.GetAutoIncrVal().IsEmpty(), name == "kept"; got != want {
					t.Errorf("table has a counter: %v, want %v", got, want)
				}
				if name == "kept" && table.autoIncVal != 3 {
					t.Errorf("counter is %d, want 3", table.autoIncVal)
				}
			})
		}
	})
}
