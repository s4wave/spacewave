package manifest_fetch_world

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// storeTestManifest writes one manifest and links it to the store.
func storeTestManifest(t *testing.T, engine world.Engine, storeKey, manifestID string, rev uint64) {
	// Write the manifest's block through the World.
	t.Helper()
	ctx := t.Context()
	ws := world.NewEngineWorldState(engine, true)
	meta := &manifest.ManifestMeta{ManifestId: manifestID, BuildType: "production", PlatformId: "js", Rev: rev}
	stage, err := ws.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()
	ref, err := world.AccessObject(ctx, stage.AccessWorldState, nil, func(cursor *block.Cursor) error {
		cursor.SetBlock(manifest.NewManifest(meta, "entrypoint"), true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Link it.
	key := manifest.NewManifestKey(storeKey, meta)
	if err := bldr_manifest_world.ExStoreManifestOp(ctx, ws, peer.ID("test"), key, []string{storeKey}, manifest.NewManifestRef(meta, ref)); err != nil {
		t.Fatal(err)
	}
}

// gatedEngine holds the first graph read of the World until release closes.
type gatedEngine struct {
	world.Engine
	reading, release chan struct{}
	gated            atomic.Bool
}

// NewTransaction gates the reads of the transaction.
func (e *gatedEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	return &gatedTx{Tx: tx, e: e}, nil
}

// gatedTx is a transaction of a gatedEngine.
type gatedTx struct {
	world.Tx
	e *gatedEngine
}

// LookupGraphQuadsBatch waits at the gate, then reads.
func (t *gatedTx) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limit uint32) ([][]world.GraphQuad, error) {
	if t.e.gated.CompareAndSwap(false, true) {
		close(t.e.reading)
		select {
		case <-t.e.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return t.Tx.LookupGraphQuadsBatch(ctx, filters, limit)
}

// TestFetchManifestSharedCollection resolves one manifest for two observers,
// which share the read of the World. The first one, whose request started the
// read, leaves before the read ends. The other must get the manifest, and each
// later revision, without any other change to the World.
func TestFetchManifestSharedCollection(t *testing.T) {
	// Serve a World with one manifest.
	tb := world_testbed.MustDefault(t, t.Context())
	const storeKey = "release/manifests"
	if _, err := bldr_manifest_world.CreateManifestStore(t.Context(), world.NewEngineWorldState(tb.Engine, true), storeKey); err != nil {
		t.Fatal(err)
	}
	storeTestManifest(t, tb.Engine, storeKey, "core", 1)
	engine := &gatedEngine{Engine: tb.Engine, reading: make(chan struct{}), release: make(chan struct{})}
	releaseEngine, err := tb.Bus.AddController(t.Context(), world.NewEngineController("gated", engine), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseEngine()
	ctrl := NewController(logrus.NewEntry(logrus.New()), tb.Bus, &Config{EngineId: "gated", ObjectKeys: []string{storeKey}})
	defer func() { _ = ctrl.Close() }()

	// Observe it twice.
	observe := func() (<-chan uint64, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		handler := &revisionHandler{revs: make(chan uint64, 16)}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = (&fetchManifestResolver{c: ctrl, dir: manifest.NewFetchManifest("core", nil, []string{"js"}, 0)}).Resolve(ctx, handler)
		}()
		return handler.revs, func() { cancel(); <-done }
	}
	expect := func(revs <-chan uint64, want uint64) {
		t.Helper()
		select {
		case got := <-revs:
			if got != want {
				t.Fatalf("revision %d, want %d", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no revision, want %d", want)
		}
	}
	_, leave := observe()
	<-engine.reading
	revs, stop := observe()
	defer stop()
	time.Sleep(200 * time.Millisecond)

	// Let the first one leave while the World is read.
	leave()
	close(engine.release)
	expect(revs, 1)

	// Follow later revisions.
	storeTestManifest(t, tb.Engine, storeKey, "core", 2)
	expect(revs, 2)
	storeTestManifest(t, tb.Engine, storeKey, "core", 3)
	expect(revs, 3)
}

// revisionHandler passes on the revision of each value.
type revisionHandler struct {
	collectionTestHandler
	revs chan uint64
}

// AddValue passes on the revision.
func (h *revisionHandler) AddValue(value directive.Value) (uint32, bool) {
	h.revs <- value.(*manifest.FetchManifestValue).GetManifestRefs()[0].GetMeta().GetRev()
	return h.collectionTestHandler.AddValue(value)
}
