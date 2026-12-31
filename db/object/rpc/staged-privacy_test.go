package object_rpc_test

import (
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	object_rpc "github.com/s4wave/spacewave/db/object/rpc"
	object_rpc_client "github.com/s4wave/spacewave/db/object/rpc/client"
	object_rpc_server "github.com/s4wave/spacewave/db/object/rpc/server"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
)

// stagedStoreID is the object store the staging tests write.
const stagedStoreID = "staged"

// revision maps each key of the object store to the data of the block its
// value refers to.
type revision map[string]string

// TestInterruptedStagingStaysPrivate reads a range over RPC, interrupts a write
// transaction with blocks behind it, and checks that every reader and an
// isolated copy of the database still hold the old revision with all its
// blocks. One commit must then show exactly the staged revision.
func TestInterruptedStagingStaysPrivate(t *testing.T) {
	for _, tc := range []struct {
		name string
		// interrupt abandons the transaction or its connection.
		interrupt func(tx kvtx.Tx, conn net.Conn)
	}{
		{"discard", func(tx kvtx.Tx, _ net.Conn) { tx.Discard() }},
		{"lost connection", func(_ kvtx.Tx, conn net.Conn) { _ = conn.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Commit a revision of a few keys.
			path := filepath.Join(t.TempDir(), "volume")
			volume := openStagedVolume(t, path)
			remote, _ := dialStagedVolume(t, volume)
			old := make(revision)
			for i := range 20 {
				old[fmt.Sprintf("key-%02d", i)] = fmt.Sprintf("old block %d", i)
			}
			first := putChange(t, volume, nil, old)
			seed := openStagedTx(t, remote, true)
			first.stage(t, seed)
			if err := seed.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}

			// Read part of the range, and stage the next revision beside it.
			reader := openStagedTx(t, remote, false)
			defer reader.Discard()
			it := reader.Iterate(t.Context(), []byte("key-"), true, false)
			defer it.Close()
			for range 5 {
				if !it.Next() {
					t.Fatalf("the range ended early: %v", it.Err())
				}
			}
			next := maps.Clone(old)
			delete(next, "key-03")
			delete(next, "key-15")
			next["key-10"] = "new block 10"
			next["key-99"] = "new block 99"
			writerStore, conn := dialStagedVolume(t, volume)
			staged := putChange(t, volume, old, next)
			writer := openStagedTx(t, writerStore, true)
			staged.stage(t, writer)

			// Staged data stays with its writer, before and after the
			// interruption. The next writer waits for the abandoned one.
			expectRevision(t, volume, writer, next)
			expectCurrent(t, volume, remote, old)
			expectCopy(t, path, old)
			tc.interrupt(writer, conn)
			last := openStagedTx(t, remote, true)
			defer last.Discard()
			expectRevision(t, volume, last, old)
			expectCurrent(t, volume, remote, old)
			expectCopy(t, path, old)

			// The open range goes on over the old revision.
			for i := 5; i < 20; i++ {
				if want := fmt.Sprintf("key-%02d", i); !it.Next() || string(it.Key()) != want {
					t.Fatalf("the range is at %q, want %q: %v", it.Key(), want, it.Err())
				}
			}
			if it.Next() {
				t.Fatalf("the range goes on to %q", it.Key())
			}

			// One commit shows the staged revision and nothing else.
			staged.stage(t, last)
			if err := last.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			expectCurrent(t, volume, remote, next)
			expectCopy(t, path, next)
			expectRevision(t, volume, reader, old)
		})
	}
}

// TestInterruptedCommitIsWhole drops the connection while a commit runs and
// checks that readers and a copy hold all of it or none of it.
func TestInterruptedCommitIsWhole(t *testing.T) {
	// Commit the first revision.
	path := filepath.Join(t.TempDir(), "volume")
	volume := openStagedVolume(t, path)
	remote, _ := dialStagedVolume(t, volume)
	current := revision{"first": "block 0", "second": "block 0"}
	first := putChange(t, volume, nil, current)
	seed := openStagedTx(t, remote, true)
	first.stage(t, seed)
	if err := seed.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	for i := range 20 {
		// Stage a revision on a connection of its own.
		data := fmt.Sprintf("block %d", i+1)
		next := revision{"first": data, "second": data, "third": data}
		staged := putChange(t, volume, current, next)
		store, conn := dialStagedVolume(t, volume)
		writer := openStagedTx(t, store, true)
		staged.stage(t, writer)

		// Drop the connection beside the commit.
		dropped := make(chan struct{})
		go func() {
			defer close(dropped)
			_ = conn.Close()
		}()
		commitErr := writer.Commit(t.Context())
		<-dropped

		// The next writer runs after the commit ended either way.
		after := openStagedTx(t, remote, true)
		got := readRevision(t, volume, after)
		after.Discard()
		switch {
		case maps.Equal(got, next):
			current = next
		case !maps.Equal(got, current):
			t.Fatalf("commit %d left %v, want all of %v or %v", i, got, next, current)
		case commitErr == nil:
			t.Fatalf("commit %d reported success and wrote nothing", i)
		}
		expectCurrent(t, volume, remote, current)
		expectCopy(t, path, current)
	}
}

// openStagedVolume opens the store of blocks and object stores at path.
func openStagedVolume(t *testing.T, path string) *store_kvtx.KVTx {
	// Open the database and its key layout.
	t.Helper()
	db, err := s4db.Open(path, s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	kvkey, err := store_kvkey.NewKVKey(store_kvkey.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	return store_kvtx.NewKVTx(kvkey, db, nil).(*store_kvtx.KVTx)
}

// dialStagedVolume connects a client to the volume's object store and returns
// it with its connection.
func dialStagedVolume(t *testing.T, volume *store_kvtx.KVTx) (kvtx.Store, net.Conn) {
	// Serve the object stores on one end of a pipe.
	t.Helper()
	clientPipe, serverPipe := net.Pipe()
	t.Cleanup(func() {
		_ = clientPipe.Close()
		_ = serverPipe.Close()
	})
	serverConn, err := srpc.NewMuxedConn(serverPipe, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := srpc.NewMux()
	if err := object_rpc.SRPCRegisterObjectStore(mux, object_rpc_server.NewObjectStore(t.Context(), volume)); err != nil {
		t.Fatal(err)
	}
	go func() { _ = srpc.NewServer(mux).AcceptMuxedConn(t.Context(), serverConn) }()

	// Open the object store from the other end.
	clientConn, err := srpc.NewMuxedConn(clientPipe, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := object_rpc_client.NewObjectStore(object_rpc.NewSRPCObjectStoreClient(srpc.NewClientWithMuxedConn(clientConn)))
	store, release, err := client.AccessObjectStore(t.Context(), stagedStoreID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return store, clientPipe
}

// openStagedTx opens a transaction on the store.
func openStagedTx(t *testing.T, store kvtx.Store, write bool) kvtx.Tx {
	t.Helper()
	tx, err := store.NewTransaction(t.Context(), write)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// change moves a transaction from one revision to the next.
type change struct {
	// set holds the block reference of each changed key.
	set map[string][]byte
	// remove lists the keys the next revision lacks.
	remove []string
}

// putChange stores the new blocks of a change. A write transaction holds the
// volume's writer, which storing a block needs, so the blocks go first.
func putChange(t *testing.T, blocks block.StoreOps, from, to revision) *change {
	// Store the block of each changed key.
	t.Helper()
	c := &change{set: make(map[string][]byte)}
	for key, data := range to {
		if from[key] == data {
			continue
		}
		ref, _, err := blocks.PutBlock(t.Context(), []byte(data), nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.set[key], err = ref.MarshalVT(); err != nil {
			t.Fatal(err)
		}
	}

	// List the keys the next revision lacks.
	for key := range from {
		if _, ok := to[key]; !ok {
			c.remove = append(c.remove, key)
		}
	}
	return c
}

// stage applies the change to the transaction without committing it.
func (c *change) stage(t *testing.T, tx kvtx.Tx) {
	t.Helper()
	for key, value := range c.set {
		if err := tx.Set(t.Context(), []byte(key), value); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range c.remove {
		if err := tx.Delete(t.Context(), []byte(key)); err != nil {
			t.Fatal(err)
		}
	}
}

// readRevision reads every key and follows its reference to the block.
func readRevision(t *testing.T, blocks block.StoreOps, tx kvtx.Tx) revision {
	// Collect the references, which the scan lends only for its callback.
	t.Helper()
	refs := make(map[string]*block.BlockRef)
	if err := tx.ScanPrefix(t.Context(), nil, func(key, value []byte) error {
		ref := &block.BlockRef{}
		refs[string(key)] = ref
		return ref.UnmarshalVT(value)
	}); err != nil {
		t.Fatal(err)
	}

	// Resolve them.
	got := make(revision, len(refs))
	for key, ref := range refs {
		data, found, err := blocks.GetBlock(t.Context(), ref)
		if err != nil || !found {
			t.Fatalf("the block of %q: found %v, err %v", key, found, err)
		}
		got[key] = string(data)
	}
	return got
}

// expectRevision checks that the transaction holds the revision.
func expectRevision(t *testing.T, blocks block.StoreOps, tx kvtx.Tx, want revision) {
	t.Helper()
	if got := readRevision(t, blocks, tx); !maps.Equal(got, want) {
		t.Fatalf("revision = %v, want %v", got, want)
	}
}

// expectCurrent checks the revision a new reader sees.
func expectCurrent(t *testing.T, blocks block.StoreOps, store kvtx.Store, want revision) {
	t.Helper()
	tx := openStagedTx(t, store, false)
	defer tx.Discard()
	expectRevision(t, blocks, tx, want)
}

// expectCopy copies the database file as it stands and checks the revision a
// store opened on the copy holds, with blocks read from the copy alone.
func expectCopy(t *testing.T, path string, want revision) {
	// Copy the file beside its open owner.
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}

	// Open the copy and read it whole.
	volume := openStagedVolume(t, dst)
	store, release, err := volume.AccessObjectStore(t.Context(), stagedStoreID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	expectCurrent(t, volume, store, want)
}
