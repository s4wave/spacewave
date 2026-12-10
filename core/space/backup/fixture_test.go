package space_backup_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// fixtureObject is the UnixFS object the fixture writes.
const fixtureObject = "fs/media"

// backupPrefix is the backup's object prefix in the fake Drive.
const backupPrefix = "space-backups/space/"

// backupFixture is an encrypted UnixFS World in a testbed volume, with an
// entity keypair to seal its indexes to.
type backupFixture struct {
	// le is the fixture's logger.
	le *logrus.Entry
	// source is the volume holding the World's encrypted blocks.
	source block.StoreOps
	// engine writes the World.
	engine *world_block.Engine
	// transform is the World's block transform.
	transform *block_transform.Config
	// priv and pub are the entity keypair.
	priv crypto.PrivKey
	pub  crypto.PubKey
}

// newBackupFixture builds the World and writes three files into it.
func newBackupFixture(t *testing.T) *backupFixture {
	// Start a testbed whose volume holds the World's blocks.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Encrypt every block with an inline transform an index can carry.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	transform, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      key,
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Open a World engine on an empty encrypted cursor.
	cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), transform, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cursor.Release)
	engine, err := world_block.NewEngine(ctx, le, cursor, world.NewSchema(unixfs_world.UnixfsTypes).LookupOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})

	// Generate the entity keypair.
	priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Create the UnixFS object and write the first files.
	fx := &backupFixture{le: le, source: tb.Volume, engine: engine, transform: transform, priv: priv, pub: pub}
	ws := world.NewEngineWorldState(engine, true)
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", fixtureObject, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	fx.write(t, 0, 3)
	return fx
}

// write writes files [from, to) of the fixture's sequence.
func (fx *backupFixture) write(t *testing.T, from, to int) {
	// Build the files, each with its own bytes.
	ctx := t.Context()
	files := fstest.MapFS{}
	for i := from; i < to; i++ {
		data := bytes.Repeat([]byte{byte(i + 1)}, (i+1)*(48<<10))
		sum := sha256.Sum256(data)
		files[hex.EncodeToString(sum[:8])] = &fstest.MapFile{Data: data, Mode: 0o644, ModTime: time.Unix(1700000000, 0)}
	}

	// Sync them into the UnixFS object, keeping the earlier files.
	ws := world.NewEngineWorldState(fx.engine, true)
	writer, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, fx.le, ws, fixtureObject, unixfs_world.FSType_FSType_FS_NODE, "")
	defer writer.Release()
	handle, err := unixfs.NewFSHandle(writer)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()
	if err := unixfs_sync.SyncFromFS(ctx, handle, fs.FS(files), unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		t.Fatal(err)
	}

	// Flush the World root.
	if _, err := fx.engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}
}

// snapshot returns the World's current root with its transform inline.
func (fx *backupFixture) snapshot(t *testing.T) *space_backup.Snapshot {
	// Read the root and the seqno.
	root := fx.engine.GetRootRef()
	root.TransformConf, root.TransformConfRef = fx.transform.CloneVT(), nil
	seqno, err := fx.engine.GetSeqno(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return &space_backup.Snapshot{World: &s4wave_world.WorldRootSnapshot{RootRef: root, Seqno: seqno}}
}

// newLocal returns an empty device-local store.
func newLocal() kvtx.Store {
	return kvtx_inmem.NewStore()
}

// rootTypes decodes the UnixFS object roots.
func rootTypes() packcopy_world.RootTypes {
	return packcopy_world.RootTypes{unixfs_world.FSNodeTypeID: unixfs_block.NewFSNodeBlock}
}

// killTransport fails every request once it is killed, and kills itself
// with its hook after a set number of answered requests.
type killTransport struct {
	// base sends the requests.
	base http.RoundTripper
	// after is the requests answered before the kill, zero for never.
	after int64
	// answered counts the answered requests.
	answered atomic.Int64
	// killed is set once the transport is killed.
	killed atomic.Bool
	// kill runs once at the kill.
	kill func()
}

// errKilled is the error of a request sent after the kill.
var errKilled = errors.New("process killed")

// RoundTrip sends the request unless the transport is killed.
func (k *killTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Refuse requests after the kill.
	if k.killed.Load() {
		return nil, errKilled
	}
	resp, err := k.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}

	// Kill the process once the set request has been answered.
	if k.after != 0 && k.answered.Add(1) == k.after && k.killed.CompareAndSwap(false, true) {
		k.kill()
	}
	return resp, nil
}

// newDriveClient returns a Drive client of srv, sending through transport
// when set.
func newDriveClient(t *testing.T, srv *gdrivetest.Server, transport http.RoundTripper) *block_store_gdrive.Client {
	// Wrap the server's transport.
	t.Helper()
	hc := srv.HTTPClient()
	if transport != nil {
		hc = &http.Client{Transport: transport}
	}

	// Open the client with short retries.
	c, err := block_store_gdrive.NewClient(block_store_gdrive.Config{
		RootFolderID: srv.RootID(),
		Endpoint:     srv.URL(),
		HTTPClient:   hc,
		MinBackoff:   time.Millisecond,
		MaxBackoff:   4 * time.Millisecond,
		MaxAttempts:  3,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// newPass returns a pass of the fixture's current World to client.
func newPass(t *testing.T, fx *backupFixture, client *block_store_gdrive.Client, local kvtx.Store, destination string) *space_backup.Pass {
	return &space_backup.Pass{
		Log:               fx.le,
		Snapshot:          fx.snapshot(t),
		Source:            fx.source,
		Local:             local,
		Destination:       destination,
		Prefix:            backupPrefix,
		RootTypes:         rootTypes(),
		ProviderAccountID: "account",
		EntityID:          "entity",
		Recipients:        []crypto.PubKey{fx.pub},
		Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
			store := block_store_s3.NewPackStore(fx.le, client, "", backupPrefix, &block_store_s3.PackStoreOptions{
				KeepPacks:  true,
				SoleWriter: true,
				Index:      index,
			})
			return store, client, store.Close, nil
		},
	}
}

// checkIndexes checks that srv holds at least one index, that every block
// each index names is readable from srv alone, and that srv saw no delete.
func checkIndexes(t *testing.T, fx *backupFixture, srv *gdrivetest.Server) int {
	// List the indexes with a fresh client.
	t.Helper()
	ctx := t.Context()
	client := newDriveClient(t, srv, nil)
	var keys []string
	if err := client.ListObjects(ctx, "", backupPrefix+"snapshots/", func(key string, _ int64) error {
		keys = append(keys, key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) == 0 {
		t.Fatal("no index published")
	}

	// Read the packs through a store with no local state.
	store := block_store_s3.NewPackStore(fx.le, client, "", backupPrefix, &block_store_s3.PackStoreOptions{KeepPacks: true})
	defer store.Close()

	// Unseal each index and copy what it names out of the packs alone.
	for _, key := range keys {
		snapshot := unsealIndex(t, fx, client, key)
		heads, roots := space_backup.SnapshotHeads(snapshot)
		typer, err := packcopy_world.New(ctx, fx.le, store, heads, rootTypes())
		if err != nil {
			t.Fatalf("index %s: %v", key, err)
		}
		sink := gdrivetest.New(t)
		target := block_store_s3.NewPackStore(fx.le, newDriveClient(t, sink, nil), "", "check/", &block_store_s3.PackStoreOptions{KeepPacks: true, SoleWriter: true, Index: newLocal()})
		var holes []string
		res, err := packcopy.Copy(ctx, &packcopy.Options{
			Roots:   roots,
			Target:  target,
			Sources: []packcopy.Source{store},
			Proofs:  newLocal(),
			Typer:   typer,
			Holes: func(ref *block.BlockRef, reason string) error {
				holes = append(holes, ref.MarshalString()+" "+reason)
				return nil
			},
		})
		target.Close()
		if err != nil || !res.Complete || len(holes) != 0 {
			t.Fatalf("index %s names unreadable blocks: %v %v %v", key, err, res, holes)
		}
	}

	// Require that nothing was ever deleted.
	if n := srv.Count(gdrivetest.KindDelete); n != 0 {
		t.Fatalf("drive saw %d deletes", n)
	}
	return len(keys)
}

// unsealIndex reads and unseals one index object.
func unsealIndex(t *testing.T, fx *backupFixture, client *block_store_gdrive.Client, key string) *space_backup.Snapshot {
	// Read the object.
	t.Helper()
	body, err := client.GetObject(t.Context(), "", key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil {
		t.Fatal(err)
	}

	// Decode the index and check its header names no secret.
	index := &space_backup.Index{}
	if err := index.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	if index.GetProviderAccountId() != "account" || index.GetEntityId() != "entity" || !strings.Contains(key, "/snapshots/") {
		t.Fatalf("index %s header: %v", key, index)
	}

	// Unseal it with the entity key.
	snapshot, err := space_backup.Unseal(index, []crypto.PrivKey{fx.priv})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
