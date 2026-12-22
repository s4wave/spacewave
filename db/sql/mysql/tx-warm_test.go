package mysql

import (
	"maps"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestWarmReadsWhatCommitRewrites warms scattered writes to a table with an
// index and discards them. The same writes then commit without a stored read
// that the warm transaction did not make, and the warm one leaves no trace.
func TestWarmReadsWhatCommitRewrites(t *testing.T) {
	store := &readSetStore{StoreOps: block_mock.NewMockStore(0), reads: make(map[string]int), hidden: make(map[string]bool)}
	database := NewMysql(&indexTestRoot{store: store}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, t.Context(), database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64), KEY by_k (k))", insertScattered(0, 5000))
	before := rootRef(t, database)
	write := func(finish func(*Tx) error) map[string]int {
		// Change rows across the table and finish the transaction.
		clear(store.reads)
		tx, err := database.NewMysqlTransaction(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if _, err := tx.OpenDatabase(t.Context(), "probe", false); err != nil {
			t.Fatal(err)
		}
		conn, err := NewSqlConn(t.Context(), tx, "/probe")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), "UPDATE a SET k = k + 7, v = 'warm' WHERE k IN (3, 1500, 4000)", nil); err != nil {
			t.Fatal(err)
		}
		if err := finish(tx); err != nil {
			t.Fatal(err)
		}
		return maps.Clone(store.reads)
	}

	// Warm the writes and discard them.
	warmed := write(func(tx *Tx) error { return tx.Warm(t.Context()) })
	if after := rootRef(t, database); !after.EqualsRef(before) {
		t.Fatal("warming changed the root")
	}

	// Commit them.
	committed := write(func(tx *Tx) error { return tx.Commit(t.Context()) })
	for name := range committed {
		if warmed[name] == 0 {
			t.Errorf("the commit read block %s, which warming did not", name)
		}
	}
	if after := rootRef(t, database); after.EqualsRef(before) {
		t.Fatal("the commit kept the root")
	}
}

// TestTableRefNamesContents follows a table's reference through writes to it
// and to its neighbour.
func TestTableRefNamesContents(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
		read := func(name, table string) *block.BlockRef {
			tx, err := database.NewMysqlTransaction(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Discard()
			ref, err := tx.TableRef(t.Context(), name, table)
			if err != nil {
				t.Fatal(err)
			}
			return ref
		}

		// Name nothing for a missing database or table.
		if ref := read("probe", "a"); ref != nil {
			t.Fatalf("a missing database has a table at %v", ref)
		}
		runMysqlTx(t, t.Context(), database, true,
			"CREATE TABLE a (id BIGINT PRIMARY KEY)", "CREATE TABLE b (id BIGINT PRIMARY KEY)")
		if ref := read("probe", "c"); ref != nil {
			t.Fatalf("a missing table is at %v", ref)
		}

		// Keep the reference while only the other table changes.
		empty := read("probe", "a")
		runMysqlTx(t, t.Context(), database, true, "INSERT INTO b VALUES (1)")
		if ref := read("probe", "a"); empty.GetEmpty() || !ref.EqualsRef(empty) {
			t.Fatalf("another table's write moved %v to %v", empty, ref)
		}

		// Move it with a row.
		runMysqlTx(t, t.Context(), database, true, "INSERT INTO a VALUES (1)")
		if ref := read("probe", "a"); ref.EqualsRef(empty) {
			t.Fatal("a new row kept the reference")
		}
	})
}
