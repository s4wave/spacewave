package s4wave_sql_world_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	hydra_sql "github.com/s4wave/spacewave/db/sql"
	sql_mysql "github.com/s4wave/spacewave/db/sql/mysql"
	sql_rpc "github.com/s4wave/spacewave/db/sql/rpc"
	sql_rpc_client "github.com/s4wave/spacewave/db/sql/rpc/client"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
	"github.com/s4wave/spacewave/sdk/sql/world/sqltest"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

func TestWorldBackedSqlFirstCommitFromEmptyRootLands(t *testing.T) {
	// Bound the empty-root SQL commit test with a cancelable context.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Start the testbed that holds the SQL World object.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Create a typed SQL object with an empty root.
	objectKey := "sql/empty-root-db"
	createEmptySqlDbObject(t, ctx, tb.WorldState, objectKey)

	// Open an SRPC SQL client for the empty-root World object.
	inv, cleanup, err := s4wave_sql_world.SqlDbFactory(
		ctx,
		logrus.NewEntry(logrus.New()),
		tb.Bus,
		tb.Engine,
		tb.WorldState,
		objectKey,
	)
	if err != nil {
		t.Fatalf("SqlDbFactory: %v", err)
	}
	t.Cleanup(cleanup)
	store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv)))))

	// Commit the quickstart database into the initially empty SQL object.
	rootTx := sqltest.OpenTx(t, ctx, store, true, "")
	sqltest.Exec(t, ctx, rootTx, "CREATE DATABASE quickstart")
	sqltest.Commit(t, ctx, rootTx)

	// Commit the notes table and its first row.
	writeTx := sqltest.OpenTx(t, ctx, store, true, "/quickstart")
	sqltest.Exec(t, ctx, writeTx, "CREATE TABLE notes (id BIGINT NOT NULL PRIMARY KEY, body TEXT NOT NULL)")
	sqltest.Exec(t, ctx, writeTx, "INSERT INTO notes (id, body) VALUES (1, 'first')")
	sqltest.Commit(t, ctx, writeTx)

	// Reopen the World SQL store and verify the first row persisted.
	finalStore, closeFn := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeFn()
	readTx := sqltest.OpenTx(t, ctx, finalStore, false, "/quickstart")
	defer readTx.Discard()
	if body := querySingleString(t, ctx, readTx, "SELECT body FROM notes WHERE id = 1"); body != "first" {
		t.Fatalf("SELECT body = %q, want first", body)
	}
}

func TestWorldBackedSqlFirstCommitFromEmptyObjectRefLands(t *testing.T) {
	// Bound the empty-reference SQL commit test with a cancelable context.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Start the testbed that holds the SQL World object.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Create and type the SQL object with an empty ObjectRef.
	objectKey := "sql/empty-object-ref-db"
	{
		createdObject, err := tb.WorldState.CreateObject(ctx, objectKey, &bucket.ObjectRef{})
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatalf("CreateObject(%s): %v", objectKey, err)
		}
	}
	if err := world_types.SetObjectType(ctx, tb.WorldState, objectKey, s4wave_sql_world.SqlDbTypeID); err != nil {
		t.Fatalf("SetObjectType(%s): %v", objectKey, err)
	}

	// Open an SRPC SQL client for the empty-reference World object.
	inv, cleanup, err := s4wave_sql_world.SqlDbFactory(
		ctx,
		logrus.NewEntry(logrus.New()),
		tb.Bus,
		tb.Engine,
		tb.WorldState,
		objectKey,
	)
	if err != nil {
		t.Fatalf("SqlDbFactory: %v", err)
	}
	t.Cleanup(cleanup)
	store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv)))))

	// Commit the quickstart database into the initially empty SQL object.
	rootTx := sqltest.OpenTx(t, ctx, store, true, "")
	sqltest.Exec(t, ctx, rootTx, "CREATE DATABASE quickstart")
	sqltest.Commit(t, ctx, rootTx)

	// Commit the notes table and its first row.
	writeTx := sqltest.OpenTx(t, ctx, store, true, "/quickstart")
	sqltest.Exec(t, ctx, writeTx, "CREATE TABLE notes (id BIGINT NOT NULL PRIMARY KEY, body TEXT NOT NULL)")
	sqltest.Exec(t, ctx, writeTx, "INSERT INTO notes (id, body) VALUES (1, 'first')")
	sqltest.Commit(t, ctx, writeTx)

	// Reopen the World SQL store and verify the first row persisted.
	finalStore, closeFn := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeFn()
	readTx := sqltest.OpenTx(t, ctx, finalStore, false, "/quickstart")
	defer readTx.Discard()
	if body := querySingleString(t, ctx, readTx, "SELECT body FROM notes WHERE id = 1"); body != "first" {
		t.Fatalf("SELECT body = %q, want first", body)
	}
}

func TestWorldBackedSqlFirstCommitFromNilRootLands(t *testing.T) {
	// Bound the nil-root SQL commit test with a cancelable context.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Start the testbed that holds the SQL World object.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Create and type the SQL object with a nil root.
	objectKey := "sql/nil-root-db"
	{
		createdObject, err := tb.WorldState.CreateObject(ctx, objectKey, nil)
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatalf("CreateObject(%s): %v", objectKey, err)
		}
	}
	if err := world_types.SetObjectType(ctx, tb.WorldState, objectKey, s4wave_sql_world.SqlDbTypeID); err != nil {
		t.Fatalf("SetObjectType(%s): %v", objectKey, err)
	}

	// Open an SRPC SQL client for the nil-root World object.
	inv, cleanup, err := s4wave_sql_world.SqlDbFactory(
		ctx,
		logrus.NewEntry(logrus.New()),
		tb.Bus,
		tb.Engine,
		tb.WorldState,
		objectKey,
	)
	if err != nil {
		t.Fatalf("SqlDbFactory: %v", err)
	}
	t.Cleanup(cleanup)
	store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv)))))

	// Commit the quickstart database into the initially empty SQL object.
	rootTx := sqltest.OpenTx(t, ctx, store, true, "")
	sqltest.Exec(t, ctx, rootTx, "CREATE DATABASE quickstart")
	sqltest.Commit(t, ctx, rootTx)

	// Commit the notes table and its first row.
	writeTx := sqltest.OpenTx(t, ctx, store, true, "/quickstart")
	sqltest.Exec(t, ctx, writeTx, "CREATE TABLE notes (id BIGINT NOT NULL PRIMARY KEY, body TEXT NOT NULL)")
	sqltest.Exec(t, ctx, writeTx, "INSERT INTO notes (id, body) VALUES (1, 'first')")
	sqltest.Commit(t, ctx, writeTx)

	// Reopen the World SQL store and verify the first row persisted.
	finalStore, closeFn := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeFn()
	readTx := sqltest.OpenTx(t, ctx, finalStore, false, "/quickstart")
	defer readTx.Discard()
	if body := querySingleString(t, ctx, readTx, "SELECT body FROM notes WHERE id = 1"); body != "first" {
		t.Fatalf("SELECT body = %q, want first", body)
	}
}

func TestWorldBackedSqlConcurrentCommitsLandInWorldObjectRoot(t *testing.T) {
	// Replay diverged commits on tables stored in each format.
	for _, format := range []sql_mysql.TableFormat{
		sql_mysql.TableFormat_TABLE_FORMAT_ROW_BLOCKS,
		sql_mysql.TableFormat_TABLE_FORMAT_PAGES,
	} {
		t.Run(format.String(), func(t *testing.T) { testConcurrentCommitsLand(t, format) })
	}
}

// testConcurrentCommitsLand commits from two clients at once to a table stored
// in format, and checks that every row lands.
func testConcurrentCommitsLand(t *testing.T, format sql_mysql.TableFormat) {
	// Bound the concurrent SQL commit test with a cancelable context.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Start the testbed that holds the shared SQL World object.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Create and seed the SQL object shared by the concurrent clients.
	objectKey := "sql/concurrent-db"
	createSqlDbObject(t, ctx, tb.WorldState, objectKey, true)
	seedConcurrentSqlTable(t, ctx, tb.WorldState, objectKey, format)

	// Open independent SRPC SQL clients against the same World object.
	stores := make([]hydra_sql.SqlStore, 0, 2)
	for idx := range 2 {
		inv, cleanup, err := s4wave_sql_world.SqlDbFactory(
			ctx,
			logrus.NewEntry(logrus.New()),
			tb.Bus,
			tb.Engine,
			tb.WorldState,
			objectKey,
		)
		if err != nil {
			t.Fatalf("SqlDbFactory(%d): %v", idx, err)
		}
		t.Cleanup(cleanup)
		store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv)))))
		stores = append(stores, store)
	}

	// Prepare the concurrent SQL writer results and start barrier.
	type result struct {
		client int
		id     int
		name   string
		err    error
	}
	const writesPerClient = 4
	start := make(chan struct{})
	results := make(chan result, len(stores)*writesPerClient)
	var wg sync.WaitGroup

	// Start each SQL writer with its client and row identity.
	for clientIdx, store := range stores {
		for writeIdx := range writesPerClient {
			clientIdx := clientIdx
			writeIdx := writeIdx
			store := store
			wg.Go(func() {
				// Wait for the shared start barrier and open the client write transaction.
				<-start
				id := clientIdx*writesPerClient + writeIdx + 1
				name := "name-" + strconv.Itoa(id)
				tx, err := store.NewSqlTransaction(ctx, true, "/alpha")
				if err != nil {
					results <- result{client: clientIdx, id: id, err: err}
					return
				}

				// Obtain SQL operations for the client write transaction.
				ops, err := tx.GetSqlOps(ctx)
				if err != nil {
					tx.Discard()
					results <- result{client: clientIdx, id: id, err: err}
					return
				}

				// Insert the client row and discard its transaction on failure.
				_, err = ops.ExecContext(ctx, "INSERT INTO soak (id, name) VALUES (?, ?)", []driver.NamedValue{
					{Ordinal: 1, Value: int64(id)},
					{Ordinal: 2, Value: name},
				})
				if err != nil {
					tx.Discard()
					results <- result{client: clientIdx, id: id, err: err}
					return
				}

				// Commit the client row and publish the writer result.
				if err := tx.Commit(ctx); err != nil {
					tx.Discard()
					results <- result{client: clientIdx, id: id, err: err}
					return
				}
				tx.Discard()
				results <- result{client: clientIdx, id: id, name: name}
			})
		}
	}

	// Release the SQL writer barrier and wait for every result.
	close(start)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("concurrent SQL commits did not finish: %v", ctx.Err())
	}
	close(results)

	// Collect every SQL writer result and require each commit to succeed.
	successes := make([]result, 0, len(stores)*writesPerClient)
	for res := range results {
		if res.err != nil {
			t.Fatalf("client %d commit id %d: %v", res.client, res.id, res.err)
		}
		successes = append(successes, res)
	}
	if len(successes) != len(stores)*writesPerClient {
		t.Fatalf("successful commits = %d, want %d", len(successes), len(stores)*writesPerClient)
	}

	// Reopen the SQL World root and verify every committed row.
	finalStore, cleanup := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer cleanup()
	readTx := sqltest.OpenTx(t, ctx, finalStore, false, "/alpha")
	defer readTx.Discard()
	for _, res := range successes {
		name := querySingleString(t, ctx, readTx, "SELECT name FROM soak WHERE id = "+strconv.Itoa(res.id))
		if name != res.name {
			t.Fatalf("id %d name = %q, want %q", res.id, name, res.name)
		}
	}
}

// TestSqlSetRootOpRebasesOnEmptyRoot replays the commit of a store's first
// database on an object without a root, and expects the format the writer chose.
func TestSqlSetRootOpRebasesOnEmptyRoot(t *testing.T) {
	// Start a World.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	for _, format := range []sql_mysql.TableFormat{
		sql_mysql.TableFormat_TABLE_FORMAT_ROW_BLOCKS,
		sql_mysql.TableFormat_TABLE_FORMAT_PAGES,
	} {
		t.Run(format.String(), func(t *testing.T) {
			// Commit a database in the format to one object.
			source, target := "sql/source-"+format.String(), "sql/target-"+format.String()
			createSqlDbObject(t, ctx, tb.WorldState, source, true)
			seedConcurrentSqlTable(t, ctx, tb.WorldState, source, format)
			root := getObjectRoot(t, ctx, tb.WorldState, source)

			// Replay its statement on another, which moved off the base to an
			// empty root.
			createEmptySqlDbObject(t, ctx, tb.WorldState, target)
			op := s4wave_sql_world.NewSqlSetRootOp(target, root, root, []*s4wave_sql_world.SqlStatement{{
				Kind:  s4wave_sql_world.SqlStatementKind_SQL_STATEMENT_KIND_EXEC,
				Query: "CREATE DATABASE beta",
			}})
			if _, sysErr, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil || sysErr {
				t.Fatalf("rebase returned %v, system error %v", err, sysErr)
			}

			// Read the format from the root it stored.
			var got sql_mysql.TableFormat
			rebased := getObjectRoot(t, ctx, tb.WorldState, target)
			object, err := world.MustGetObject(ctx, tb.WorldState, target)
			defer world.ReleaseObjectState(object)
			if err != nil {
				t.Fatal(err)
			}
			if err := object.AccessWorldState(ctx, rebased, func(cursor *bucket_lookup.Cursor) error {
				_, bcs := cursor.BuildTransaction(nil)
				stored, err := sql_mysql.LoadRoot(ctx, bcs)
				got = stored.GetTableFormat()
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got != format {
				t.Errorf("rebased store has format %s, want %s", got, format)
			}
		})
	}
}

// TestWorldBackedSqlLoadTable lands a bulk load in the World, and refuses to
// rebase one onto a root that another client advanced.
func TestWorldBackedSqlLoadTable(t *testing.T) {
	// Seed a database stored in the page format.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	objectKey := "sql/load-db"
	createSqlDbObject(t, ctx, tb.WorldState, objectKey, true)
	seedConcurrentSqlTable(t, ctx, tb.WorldState, objectKey, sql_mysql.TableFormat_TABLE_FORMAT_PAGES)

	// Load the table from one client while a second one holds the same root.
	first, closeFirst := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeFirst()
	second, closeSecond := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeSecond()
	load := func(store hydra_sql.SqlStore, prefix string) error {
		tx := sqltest.OpenTx(t, ctx, store, true, "/alpha")
		defer tx.Discard()
		err := tx.(sql_mysql.TableLoader).LoadTable(ctx, "alpha", "soak", func(yield func(sql.Row, error) bool) {
			for id := range int64(1000) {
				if !yield(sql.Row{id, prefix + strconv.FormatInt(id, 10)}, nil) {
					return
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return tx.Commit(ctx)
	}
	if err := load(first, "first-"); err != nil {
		t.Fatal(err)
	}

	// The second load started from the root before the first one.
	if err := load(second, "second-"); !errors.Is(err, s4wave_sql_world.ErrLoadConflict) {
		t.Fatalf("load on a moved root returned %v, want %v", err, s4wave_sql_world.ErrLoadConflict)
	}
	final, closeFinal := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeFinal()
	tx := sqltest.OpenTx(t, ctx, final, false, "/alpha")
	defer tx.Discard()
	if name := querySingleString(t, ctx, tx, "SELECT name FROM soak WHERE id = 999"); name != "first-999" {
		t.Fatalf("name = %q, want first-999", name)
	}
}

// TestWorldBackedSqlChangedRows finds the rows that another client committed since
// a root a reader kept.
func TestWorldBackedSqlChangedRows(t *testing.T) {
	// Seed a table with one row.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	objectKey := "sql/changes-db"
	createSqlDbObject(t, ctx, tb.WorldState, objectKey, true)
	seedConcurrentSqlTable(t, ctx, tb.WorldState, objectKey, sql_mysql.TableFormat_TABLE_FORMAT_PAGES)
	writer, closeWriter := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeWriter()
	write := func(statement string) {
		tx := sqltest.OpenTx(t, ctx, writer, true, "/alpha")
		defer tx.Discard()
		sqltest.Exec(t, ctx, tx, statement)
		sqltest.Commit(t, ctx, tx)
	}
	write("INSERT INTO soak VALUES (1, 'one')")

	// Keep the root one reader saw, then commit from the writer.
	before, closeBefore := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeBefore()
	kept := sqltest.OpenTx(t, ctx, before, false, "/alpha")
	older := kept.(sql_mysql.ChangeReader).RootRef()
	kept.Discard()
	write("UPDATE soak SET name = 'changed' WHERE id = 1")
	write("INSERT INTO soak VALUES (2, 'two')")

	// Read the changes from a store opened later.
	after, closeAfter := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeAfter()
	tx := sqltest.OpenTx(t, ctx, after, false, "/alpha")
	defer tx.Discard()
	var changes []sql_mysql.RowChange
	for change, err := range tx.(sql_mysql.ChangeReader).ChangedRows(ctx, older, "alpha", "soak") {
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, change)
	}
	want := []sql_mysql.RowChange{
		{Before: sql.Row{int64(1), "one"}, After: sql.Row{int64(1), "changed"}},
		{After: sql.Row{int64(2), "two"}},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("changes %v, want %v", changes, want)
	}
}

func seedConcurrentSqlTable(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
	format sql_mysql.TableFormat,
) {
	// Commit the alpha database, which fixes the store's table format.
	t.Helper()
	store, err := s4wave_sql_world.NewWorldBackedSql(ctx, ws, objectKey, sql_mysql.WithTableFormat(format))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rootTx := sqltest.OpenTx(t, ctx, store, true, "")
	sqltest.Exec(t, ctx, rootTx, "CREATE DATABASE alpha")
	sqltest.Commit(t, ctx, rootTx)

	// Commit the soak table for the concurrent inserts.
	writeTx := sqltest.OpenTx(t, ctx, store, true, "/alpha")
	sqltest.Exec(t, ctx, writeTx, "CREATE TABLE soak (id BIGINT NOT NULL PRIMARY KEY, name TEXT NOT NULL)")
	sqltest.Commit(t, ctx, writeTx)
}
