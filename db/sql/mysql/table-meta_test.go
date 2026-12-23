package mysql

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// durableStore serves blocks as a durable store does, which lets transactions
// share what they decode.
type durableStore struct {
	block.StoreOps
}

// BeginReadOperation returns the store itself.
func (s durableStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// GetBlock reads a block and marks it as durable.
func (s durableStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Take the generation before the read.
	generation := block.DurableReadGeneration()
	data, found, err := s.StoreOps.GetBlock(ctx, ref)
	if found && err == nil {
		block.MarkDurableRead(ctx, ref, generation)
	}
	return data, found, err
}

// cachedRoot is a root whose transactions share one decoded block cache.
type cachedRoot struct {
	indexTestRoot
	// cache holds the decoded blocks.
	cache *block.DecodedBlockCache
}

// BuildTransaction opens a block transaction that reads through the cache.
func (r *cachedRoot) BuildTransaction(opts *block.PutOpts) (*block.Transaction, *block.Cursor) {
	transaction, cursor := r.indexTestRoot.BuildTransaction(opts)
	transaction.SetDecodedBlockCache(r.cache)
	return transaction, cursor
}

// TestReadersShareRoots reads tables in many transactions while others change
// them. The readers share the decoded roots, which must stay as they were
// stored. Run it with the race detector.
func TestReadersShareRoots(t *testing.T) { inTableFormats(t, testReadersShareRoots) }

// testReadersShareRoots runs TestReadersShareRoots on tables stored in format.
func testReadersShareRoots(t *testing.T, format TableFormat) {
	// Commit through a handle for each transaction, since a handle admits no
	// reader beside its writer.
	store, cache := durableStore{block_mock.NewMockStore(0)}, block.NewDecodedBlockCache()
	defer cache.Close()
	var latest atomic.Pointer[block.BlockRef]
	latestRoot := func() *cachedRoot {
		return &cachedRoot{indexTestRoot: indexTestRoot{store: store, ref: latest.Load()}, cache: cache}
	}
	commit := func(statements ...string) {
		root := latestRoot()
		runMysqlTx(t, t.Context(), NewMysql(root, nil, WithTableFormat(format)), true, statements...)
		latest.Store(root.ref)
	}
	commit(
		"CREATE TABLE a (id BIGINT PRIMARY KEY AUTO_INCREMENT, k INT, v VARCHAR(20) DEFAULT 'x', KEY by_k (k))",
		"INSERT INTO a (k) VALUES (1), (2), (3)")
	open := func(write bool) (*Tx, *Table, error) {
		// Open the table in a transaction of its own.
		ctx := sql.NewContext(t.Context())
		database := NewMysql(latestRoot(), nil)
		transaction, err := database.NewMysqlTransaction(ctx, write)
		if err != nil {
			return nil, nil, err
		}
		table, err := transaction.openTable(ctx, "probe", "a")
		if err != nil {
			transaction.Discard()
		}
		return transaction, table, err
	}

	// Two readers take the same decoded roots, and a writer takes its own.
	first, table, err := open(false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Discard()
	stored := []block.Block{first.root.CloneVT(), first.openDbs["probe"].root.CloneVT(), table.root.CloneVT()}

	// Compare them with a second reader's.
	second, other, err := open(false)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Discard()
	if first.root != second.root || first.openDbs["probe"].root != second.openDbs["probe"].root || table.root != other.root {
		t.Error("two readers decoded the same roots twice")
	}
	if table.meta != other.meta || table.schema.Schema[0] == other.schema.Schema[0] ||
		table.schema.Schema[2].Default == other.schema.Schema[2].Default {
		t.Error("two handles must share their definition and own the columns that the engine changes")
	}

	// Compare them with a writer's.
	writer, changed, err := open(true)
	if err != nil {
		t.Fatal(err)
	}
	if changed.root == table.root || writer.root == first.root {
		t.Error("a write transaction took a root that readers share")
	}
	writer.Discard()

	// Read while a writer commits every kind of change.
	var wg sync.WaitGroup
	done := make(chan struct{})
	defer wg.Wait()
	stop := sync.OnceFunc(func() { close(done) })
	defer stop()
	for range 4 {
		wg.Go(func() {
			for {
				// Read the rows and the definition of the latest table.
				select {
				case <-done:
					return
				default:
				}
				transaction, table, err := open(false)
				if err != nil {
					t.Error(err)
					return
				}
				ctx := sql.NewContext(t.Context())
				if err := table.walkRows(ctx, func(sql.Row) error { return nil }); err != nil {
					t.Error(err)
				}
				if indexes, err := table.GetIndexes(ctx); err != nil || len(indexes) < 2 || len(indexes[1].Expressions()) == 0 {
					t.Errorf("%d indexes, %v", len(indexes), err)
				}
				transaction.Discard()
			}
		})
	}
	for n := range 6 {
		commit(
			"INSERT INTO a (k) VALUES (4), (5)", "UPDATE a SET k = k + 1", "DELETE FROM a WHERE id = 1",
			fmt.Sprintf("CREATE INDEX by_v%d ON a (v, k)", n), fmt.Sprintf("ALTER TABLE a RENAME INDEX by_v%d TO was_v%d", n, n),
			fmt.Sprintf("ALTER TABLE a ADD COLUMN c%d INT", n))
	}
	stop()
	wg.Wait()

	// The first reader still describes the table it opened.
	if !first.root.EqualVT(stored[0].(*Root)) || !first.openDbs["probe"].root.EqualVT(stored[1].(*DatabaseRoot)) ||
		!table.root.EqualVT(stored[2].(*TableRoot)) {
		t.Error("a writer changed a root that a reader holds")
	}
	if names := table.meta.definition.GetTableSchema().GetColumns(); len(names) != 3 || len(table.meta.secondary) != 1 {
		t.Errorf("the reader's definition has %d columns and %d indexes, want 3 and 1", len(names), len(table.meta.secondary))
	}
}

// TestTableMetaFollowsDefinition resolves definitions that differ in one part.
func TestTableMetaFollowsDefinition(t *testing.T) {
	// Store a table and resolve it again after a change to its rows alone.
	_, _, table := openEditorTestTable(t, TableFormat_TABLE_FORMAT_PAGES, "a",
		"CREATE TABLE a (Id BIGINT PRIMARY KEY, k INT, v VARCHAR(20), KEY by_k (k, v(3)))")
	resolve := func(change func(root *TableRoot)) *tableMeta {
		// Leave the table's own root alone.
		root := table.root.CloneVT()
		change(root)
		meta, err := tableMetas.resolve("a", root)
		if err != nil {
			t.Fatal(err)
		}
		return meta
	}
	base := resolve(func(*TableRoot) {})
	if again := resolve(func(root *TableRoot) { root.RowNonce = 9; root.TablePartitions = nil }); again != base {
		t.Error("another revision of the rows resolved the definition again")
	}

	// Tell every part of the definition apart.
	for name, change := range map[string]func(root *TableRoot){
		"format":        func(root *TableRoot) { root.Format = TableFormat_TABLE_FORMAT_ROW_BLOCKS },
		"key":           func(root *TableRoot) { root.PrimaryKeyOrdinals = []int32{1} },
		"type":          func(root *TableRoot) { root.TableSchema.Columns[1].ColumnType = "bigint" },
		"nullable":      func(root *TableRoot) { root.TableSchema.Columns[1].Nullable = false },
		"unique":        func(root *TableRoot) { root.Indexes[0].Unique = true },
		"index column":  func(root *TableRoot) { root.Indexes[0].Columns[0].Name = "Id" },
		"prefix length": func(root *TableRoot) { root.Indexes[0].Columns[1].Length = 4 },
		"comment":       func(root *TableRoot) { root.Indexes[0].Comment = "other" },
		"no index":      func(root *TableRoot) { root.Indexes = nil },
	} {
		if resolve(change) == base {
			t.Errorf("%s: shares the definition of another table", name)
		}
	}

	// Describe an index on a column that the table lacks without another's type.
	broken := resolve(func(root *TableRoot) { root.Indexes[0].Columns[0].Name = "gone" }).secondary[0]
	if !sql.ErrKeyColumnDoesNotExist.Is(broken.err) || broken.key != nil || !slices.Equal(broken.places, []int{-1, -1, -1}) || broken.ordered[0] ||
		broken.expressions[0].Expression != "a.gone" || broken.expressions[0].Type != types.Null {
		t.Errorf("resolved broken index %+v", broken)
	}

	// Resolve names in any case, and the parts of an index.
	if ord, ok := base.columnOrdinal("ID"); ord != 0 || !ok {
		t.Errorf("ID is column %d, %v", ord, ok)
	}
	if _, ok := base.columnOrdinal("none"); ok {
		t.Error("found a column that the table lacks")
	}
	index := base.indexNamed("BY_K")
	if index == nil || !slices.Equal(index.key.ordinals, []int{1, 2}) || !slices.Equal(index.prefixes, []uint16{0, 3}) ||
		!slices.Equal(index.places, []int{-1, 0, -1}) || index.expressions[0].Expression != "a.k" {
		t.Errorf("resolved index %+v", index)
	}
}

// TestTableMetasAreBounded resolves more definitions than the cache holds.
func TestTableMetasAreBounded(t *testing.T) {
	// Resolve tables that differ in name.
	cache := newTableMetaCache()
	root := &TableRoot{TableSchema: NewTableSchema(sql.Schema{{Name: "id", Type: types.Int64, PrimaryKey: true}})}
	for n := range maxTableMetas + 10 {
		if _, err := cache.resolve(fmt.Sprintf("bounded %d", n), root); err != nil {
			t.Fatal(err)
		}
	}

	// Count what the cache kept.
	if len(cache.byHash) != maxTableMetas {
		t.Errorf("%d definitions, want %d", len(cache.byHash), maxTableMetas)
	}
}

// TestCountReadsEntriesAlone counts rows through secondary indexes whose entries
// do not give their columns back.
func TestCountReadsEntriesAlone(t *testing.T) { inTableFormats(t, testCountReadsEntriesAlone) }

// testCountReadsEntriesAlone runs TestCountReadsEntriesAlone on tables stored in
// format.
func testCountReadsEntriesAlone(t *testing.T, format TableFormat) {
	// Store rows that take many more blocks than the entries of any index.
	const count = 1000
	values := make([]string, count)
	for i := range values {
		values[i] = fmt.Sprintf("(%d, 'c%d', 'F%d', %d, '%0200d')", i, i*7919%count, i*7919%count, i*7919%count, i)
	}
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
	runMysqlTx(t, t.Context(), database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY, c CHAR(8), f VARCHAR(20) COLLATE utf8mb4_0900_ai_ci, k INT, pad VARCHAR(200), "+
			"KEY by_c (c), KEY by_f (f), KEY by_prefix (c(2)), KEY by_k (k))",
		"INSERT INTO a VALUES "+strings.Join(values, ","))

	// Count the blocks of a walk over no columns, through each index's tree.
	read := func(walk func(ctx *sql.Context, table *Table) (sql.RowIter, error)) (rows, blocks int) {
		// Open a transaction that has read nothing.
		log := block.NewAccessLogger()
		ctx := sql.NewContext(block.WithAccessLogger(t.Context(), log))
		transaction, err := database.NewMysqlTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer transaction.Discard()
		iter, err := walk(ctx, probeTable(t, ctx, transaction, "a"))
		if err != nil {
			t.Fatal(err)
		}

		// Read empty rows to the end.
		got, err := sql.RowIterToRows(ctx, iter)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range got {
			if len(row) != 0 {
				t.Fatalf("row %v, want no columns", row)
			}
		}
		seen := make(map[string]struct{})
		for _, access := range log.Snapshot().GetAccesses() {
			seen[access.GetRef().MarshalString()] = struct{}{}
		}
		return len(got), len(seen)
	}
	none := newRowProjection(nil, 0, 5)
	_, scan := read(func(ctx *sql.Context, table *Table) (sql.RowIter, error) {
		part, err := table.rowPartition()
		if err != nil {
			return nil, err
		}
		return part.iterateRows(ctx, none)
	})
	for _, name := range []string{"by_c", "by_f", "by_prefix", "by_k"} {
		rows, blocks := read(func(ctx *sql.Context, table *Table) (sql.RowIter, error) {
			index := table.meta.indexNamed(name)
			if !(&tableIndex{indexMeta: index, table: table}).CoversColumns([]string{}) {
				t.Errorf("%s does not cover a count", name)
			}
			return table.lookupRows(ctx, &tableLookupPartition{index: index, ranges: []lookupRange{{points: []sql.Row{{}}}}}, none)
		})
		if rows != count || blocks >= scan {
			t.Errorf("%s: %d rows from %d blocks, want %d from fewer than %d", name, rows, blocks, count, scan)
		}
		t.Logf("%s: %d blocks, %d hold the rows", name, blocks, scan)
	}
}

// TestMoveKeepsUnchangedEntries updates columns that no index holds, or that one
// of them does.
func TestMoveKeepsUnchangedEntries(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Update rows with and without a change to an index.
		ctx, engine, _ := openEditorTestTable(t, format, "a",
			"CREATE TABLE a (id BIGINT PRIMARY KEY, k INT, d DATETIME, v VARCHAR(20), UNIQUE KEY by_k (k), KEY by_d (d, v))",
			"INSERT INTO a VALUES (1, 1, '2020-01-01', 'a'), (2, NULL, NULL, 'b')",
			"UPDATE a SET v = 'c' WHERE id = 1", "UPDATE a SET k = 5 WHERE id = 2", "UPDATE a SET id = 7 WHERE id = 1")
		for query, want := range map[string][]string{
			"SELECT id FROM a FORCE INDEX (by_k) WHERE k = 1":                  {"[7]"},
			"SELECT id FROM a FORCE INDEX (by_k) WHERE k = 5":                  {"[2]"},
			"SELECT id FROM a FORCE INDEX (by_k) WHERE k IS NULL":              {},
			"SELECT id FROM a FORCE INDEX (by_d) WHERE d = '2020-01-01'":       {"[7]"},
			"SELECT v FROM a FORCE INDEX (by_d) WHERE d IS NULL AND v = 'b'":   {"[b]"},
			"SELECT COUNT(*) FROM a FORCE INDEX (by_d) WHERE d = '2020-01-01'": {"[1]"},
		} {
			if got := queryRowStrings(t, ctx, engine, query); !slices.Equal(got, want) {
				t.Errorf("%s: %v, want %v", query, got, want)
			}
		}
	})

	// Compare values as their keys do.
	for _, test := range []struct {
		a, b any
		same bool
	}{
		{nil, nil, true}, {nil, int64(0), false}, {int64(1), int64(1), true}, {int64(1), int32(1), false}, {"a", "a", true},
		{"a", "a ", false}, {[]byte("a"), []byte("a"), true}, {[]byte("a"), "a", false}, {struct{}{}, struct{}{}, false},
	} {
		if got := sameValues(sql.Row{test.a}, sql.Row{test.b}, []int{0}); got != test.same {
			t.Errorf("%#v and %#v: same %v, want %v", test.a, test.b, got, test.same)
		}
	}
}
