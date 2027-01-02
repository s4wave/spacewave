package space_world_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql/driver"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	hydra_sql "github.com/s4wave/spacewave/db/sql"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_kv_world "github.com/s4wave/spacewave/sdk/kv/world"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// TestUpdatedObjectLeavesRemovedKey updates an object a removed member could
// read. The member opens none of the blocks the update wrote.
func TestUpdatedObjectLeavesRemovedKey(t *testing.T) {
	// Write the object while the member is in.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	so := f.space(t)
	member := addDevice(t, so)
	putBlob(ctx, t, eng, "doc")
	kept := keepKeys(ctx, t, eng, so, member)
	before := worldBlocks(ctx, t, eng)

	// Update it after the removal.
	removeDevice(ctx, t, so, member)
	_, _, err := world.AccessWorldObject(ctx, world.NewEngineWorldState(eng, true), "doc", true, func(bcs *block.Cursor) error {
		_, err := blob.BuildBlobWithBytes(ctx, blobBytes("doc-2"), bcs)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	later := newBlocks(before, worldBlocks(ctx, t, eng))
	if n := kept.opens(ctx, t, so, later); len(later) == 0 || n != 0 {
		t.Fatalf("the removed member opens %d of %d later blocks", n, len(later))
	}
}

// TestBuildAcrossRemovalRunsAgain removes a member while an update of an object
// is being built. The update builds again under the new key and succeeds.
func TestBuildAcrossRemovalRunsAgain(t *testing.T) {
	// Write the object while the member is in.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	so := f.space(t)
	member := addDevice(t, so)
	putBlob(ctx, t, eng, "doc")
	kept := keepKeys(ctx, t, eng, so, member)
	before := worldBlocks(ctx, t, eng)

	// Remove the member during the first build.
	var runs int
	_, _, err := world.AccessWorldObject(ctx, world.NewEngineWorldState(eng, true), "doc", true, func(bcs *block.Cursor) error {
		if runs++; runs == 1 {
			removeDevice(ctx, t, so, member)
		}
		_, err := blob.BuildBlobWithBytes(ctx, blobBytes("doc-2"), bcs)
		return err
	})
	if err != nil || runs != 2 {
		t.Fatalf("the update ran %d times, want 2: %v", runs, err)
	}
	later := newBlocks(before, worldBlocks(ctx, t, eng))
	if n := kept.opens(ctx, t, so, later); len(later) == 0 || n != 0 {
		t.Fatalf("the removed member opens %d of %d later blocks", n, len(later))
	}
}

// TestHeldStageStopsAtRemoval keeps a stage and a cursor of it open across a
// removal, as a long-lived store does. Neither writes another block under the
// key the removed member holds, and the stage's owner reopens on the next
// engine.
func TestHeldStageStopsAtRemoval(t *testing.T) {
	// Open the stage and its cursor while the member is in.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	so := f.space(t)
	member := addDevice(t, so)
	putBlob(ctx, t, eng, "before")
	stage, err := eng.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()
	cursor, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	kept := keepKeys(ctx, t, eng, so, member)

	// Write through the open cursor right after the removal, and again once
	// the World moved to its new key.
	write := func(key string) (*bucket.ObjectRef, error) {
		btx, bcs := cursor.BuildTransactionAtRef(nil, nil)
		if _, err := blob.BuildBlobWithBytes(ctx, blobBytes(key), bcs); err != nil {
			return nil, err
		}
		root, _, err := btx.Write(ctx, true)
		return &bucket.ObjectRef{RootRef: root}, err
	}
	if _, err := write("held-before"); err != nil {
		t.Fatal(err)
	}
	removeDevice(ctx, t, so, member)
	for _, key := range []string{"held-first", "held-later"} {
		if ref, err := write(key); !errors.Is(err, world.ErrSuperseded) {
			data, _, _ := cursor.GetBlockStore().GetBlock(ctx, ref.GetRootRef())
			n := kept.opens(ctx, t, so, map[string][]byte{"root": data})
			t.Fatalf("%s: the held cursor wrote on: %v; the removed member opens %d of its 1 root", key, err, n)
		}
		putBlob(ctx, t, eng, "after-"+key)
	}
	requireBlobs(ctx, t, eng, "before", "after-held-first", "after-held-later")
}

// TestOpenStoresOutliveRemoval keeps a KV store and a SQL database open across a
// removal, as a mounted object does. Both go on reading what they held and
// writing without an error, and the removed member opens none of what they
// write.
func TestOpenStoresOutliveRemoval(t *testing.T) {
	// Open both stores on fresh objects while the member is in.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{Lookup: world.NewSchema(s4wave_kv_world.WorldTypes, s4wave_sql_world.WorldTypes).LookupOp}})
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	ws := world.NewEngineWorldState(eng, true)
	so := f.space(t)
	first, second := addDevice(t, so), addDevice(t, so)
	createStoreObjects(ctx, t, ws)
	kv, err := s4wave_kv_world.NewWorldBackedStore(ctx, logrus.NewEntry(logrus.New()), ws, "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer kv.Close()
	db, err := s4wave_sql_world.NewWorldBackedSql(ctx, ws, "sql")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Write through each, before and after two removals.
	write := func(i int) {
		t.Helper()
		key := []byte("key-" + strconv.Itoa(i))
		tx, err := kv.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if err := tx.Set(ctx, key, blobBytes(string(key))); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("kv write %d: %v", i, err)
		}
		if err := execSQL(ctx, db, "/app", "INSERT INTO t (id, v) VALUES ("+strconv.Itoa(i)+", 'v')"); err != nil {
			t.Fatalf("sql write %d: %v", i, err)
		}
	}
	if err := execSQL(ctx, db, "/", "CREATE DATABASE app"); err != nil {
		t.Fatal(err)
	}
	if err := execSQL(ctx, db, "/app", "CREATE TABLE t (id BIGINT PRIMARY KEY, v TEXT)"); err != nil {
		t.Fatal(err)
	}
	write(0)
	n := 1
	for round, member := range []*testDevice{first, second} {
		// Hold a reader open across the removal and the first write after it.
		kept := keepKeys(ctx, t, eng, so, member)
		before := worldBlocks(ctx, t, eng)
		reader, err := kv.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		removeDevice(ctx, t, so, member)
		for range 2 {
			write(n)
			n++
			later := newBlocks(before, worldBlocks(ctx, t, eng))
			if opened := kept.opens(ctx, t, so, later); len(later) == 0 || opened != 0 {
				t.Fatalf("round %d: the removed member opens %d of %d later blocks", round, opened, len(later))
			}
		}
		if _, found, err := reader.Get(ctx, []byte("key-0")); err != nil || !found {
			t.Fatalf("round %d: the open reader lost key-0: %v, %v", round, found, err)
		}
		reader.Discard()
	}

	// Read everything back through the open handles.
	tx, err := kv.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for i := range n {
		key := "key-" + strconv.Itoa(i)
		got, found, err := tx.Get(ctx, []byte(key))
		if err != nil || !found || !bytes.Equal(got, blobBytes(key)) {
			t.Fatalf("%s: found %v, %d bytes: %v", key, found, len(got), err)
		}
	}
	if rows, err := countSQL(ctx, db, "SELECT id FROM t"); err != nil || rows != n {
		t.Fatalf("the database holds %d rows, want %d: %v", rows, n, err)
	}
}

// createStoreObjects creates the empty objects "kv" and "sql" with their types.
func createStoreObjects(ctx context.Context, t *testing.T, ws world.WorldState) {
	t.Helper()
	for key, typeID := range map[string]string{"kv": s4wave_kv_world.KvStoreTypeID, "sql": s4wave_sql_world.SqlDbTypeID} {
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(*block.Cursor) error { return nil })
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := world_types.SetObjectType(ctx, ws, key, typeID); err != nil {
			t.Fatal(err)
		}
	}
}

// execSQL runs one statement on dsn in a transaction of its own.
func execSQL(ctx context.Context, db hydra_sql.SqlStore, dsn, query string) error {
	tx, err := db.NewSqlTransaction(ctx, true, dsn)
	if err != nil {
		return err
	}
	defer tx.Discard()
	ops, err := tx.GetSqlOps(ctx)
	if err != nil {
		return err
	}
	if _, err := ops.ExecContext(ctx, query, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// countSQL returns the number of rows query reads.
func countSQL(ctx context.Context, db hydra_sql.SqlStore, query string) (int, error) {
	// Run the query on a read transaction.
	tx, err := db.NewSqlTransaction(ctx, false, "/app")
	if err != nil {
		return 0, err
	}
	defer tx.Discard()
	ops, err := tx.GetSqlOps(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := ops.QueryContext(ctx, query, nil)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	// Count its rows.
	dest := make([]driver.Value, len(rows.Columns()))
	for n := 0; ; n++ {
		if err := rows.Next(dest); err == io.EOF {
			return n, nil
		} else if err != nil {
			return 0, err
		}
	}
}

// TestWritersRacingRemoval has writers create, update and stage while members
// are removed. Each write that began after a removal returned stores nothing the
// removed member opens, and every write that returned stays readable.
func TestWritersRacingRemoval(t *testing.T) {
	// Write one object per writer while every member is in.
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true})
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	so := f.space(t)
	members := []*testDevice{addDevice(t, so), addDevice(t, so), addDevice(t, so)}
	const writers = 4
	for i := range writers {
		putBlob(ctx, t, eng, "doc-"+strconv.Itoa(i))
	}

	// Each writer rewrites its object, and puts through a stage it keeps until
	// the stage retires, recording what it stored and the removals that had
	// returned when the write began.
	type stored struct {
		removals int
		data     []byte
	}
	var (
		mtx      sync.Mutex
		puts     []stored
		removals atomic.Int64
		retired  atomic.Int64
	)
	run, stop := context.WithCancel(ctx)
	defer stop()
	eg, run := errgroup.WithContext(run)
	for i := range writers {
		eg.Go(func() error {
			var stage world.WorldStage
			var cursor *bucket_lookup.Cursor
			release := func() {
				if stage != nil {
					cursor.Release()
					stage.Release()
					stage = nil
				}
			}
			defer release()
			ws := world.NewEngineWorldState(eng, true)
			for n := 0; run.Err() == nil; n++ {
				// Rewrite the object. A switch replaces the engine, which leaves
				// a write it had admitted with an unknown outcome.
				_, _, err := world.AccessWorldObject(ctx, ws, "doc-"+strconv.Itoa(i), true, func(bcs *block.Cursor) error {
					_, err := blob.BuildBlobWithBytes(ctx, blobBytes("doc-"+strconv.Itoa(i)), bcs)
					return err
				})
				if err != nil && !world.IsSuperseded(err) && !errors.Is(err, world.ErrDurabilityUnknown) {
					return errors.Wrap(err, "rewrite")
				}

				// Put a block through the held stage.
				if stage == nil {
					if stage, err = eng.StageWorldState(ctx); err != nil {
						return errors.Wrap(err, "stage")
					}
					if cursor, err = stage.BuildStorageCursor(ctx); err != nil {
						stage.Release()
						stage = nil
						if world.IsSuperseded(err) {
							continue
						}
						return errors.Wrap(err, "cursor")
					}
				}
				began := int(removals.Load())
				ref, _, err := cursor.PutBlock(ctx, blobBytes("put-"+strconv.Itoa(i)+"-"+strconv.Itoa(n)), nil)
				if world.IsSuperseded(err) {
					retired.Add(1)
					release()
					continue
				}
				if err != nil {
					return errors.Wrap(err, "put")
				}
				data, found, err := cursor.GetBlockStore().GetBlock(ctx, ref)
				if err != nil || !found {
					return errors.Errorf("read a staged block: found %v, %v", found, err)
				}
				mtx.Lock()
				puts = append(puts, stored{removals: began, data: bytes.Clone(data)})
				mtx.Unlock()
			}
			return nil
		})
	}

	// Remove the members one at a time under the writers.
	var kept []*thief
	for _, member := range members {
		kept = append(kept, keepKeys(ctx, t, eng, so, member))
		removeDevice(ctx, t, so, member)
		removals.Add(1)
		for range 3 {
			putBlob(ctx, t, eng, "main-"+strconv.FormatInt(removals.Load(), 10)+"-"+rand.Text())
		}
	}
	stop()
	if err := eg.Wait(); err != nil {
		t.Fatal(err)
	}

	// Give each removed member every block put after its removal returned.
	for i, th := range kept {
		later := make(map[string][]byte)
		for n, put := range puts {
			if put.removals > i {
				later[strconv.Itoa(n)] = put.data
			}
		}
		if opened := th.opens(ctx, t, so, later); opened != 0 {
			t.Fatalf("member %d opens %d of %d blocks staged after its removal", i, opened, len(later))
		}
	}
	if retired.Load() == 0 {
		t.Fatal("no held stage lived across a removal")
	}

	// The objects read after every rewrite, and one more rewrite of each leaves
	// none of the World's pages or payloads to any of them but what the World
	// had before the last removal.
	docs := make([]string, writers)
	before := worldBlocks(ctx, t, eng)
	for i := range docs {
		docs[i] = "doc-" + strconv.Itoa(i)
		_, _, err := world.AccessWorldObject(ctx, world.NewEngineWorldState(eng, true), docs[i], true, func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, append(blobBytes(docs[i]), 1), bcs)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	later := newBlocks(before, worldBlocks(ctx, t, eng))
	for i, th := range kept {
		if opened := th.opens(ctx, t, so, later); len(later) == 0 || opened != 0 {
			t.Fatalf("member %d opens %d of %d later blocks", i, opened, len(later))
		}
	}
}

// TestReadWaitsForReplacedEngine opens a read while the published engine is
// behind a World that replaced its own. The engine cannot read the heads
// accepted since, so it refuses both kinds of read as retired, and the read a
// client reruns sees the write accepted before it.
func TestReadWaitsForReplacedEngine(t *testing.T) {
	// Write an object, then hold the serving loop behind a replacement.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	putBlob(ctx, t, eng, "doc")
	adapter := adapterOf(ctx, t, eng)
	behind, release, err := adapter.AcquireEngine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	wake := adapter.ReplaceWorldUnserved()

	// Read it each way, first while it is published and then once withdrawn.
	reads := map[string]func(context.Context) error{
		"transaction": func(ctx context.Context) error {
			tx, err := behind.NewTransaction(ctx, false)
			if err == nil {
				tx.Discard()
			}
			return err
		},
		"cursor": func(ctx context.Context) error {
			return behind.AccessWorldState(ctx, nil, func(*bucket_lookup.Cursor) error { return nil })
		},
	}
	for name, read := range reads {
		waitCtx, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		err := read(waitCtx)
		stop()
		if err == nil {
			t.Fatalf("the replaced engine opened a %s", name)
		}
	}
	wake()
	for name, read := range reads {
		if err := read(ctx); !errors.Is(err, world.ErrEngineRetired) {
			t.Fatalf("%s on the replaced engine = %v, want %v", name, err, world.ErrEngineRetired)
		}
	}

	// The client's read runs on the successor.
	requireBlobs(ctx, t, eng, "doc")
}
