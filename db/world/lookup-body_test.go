package world_test

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// bodyOnlyWorld exposes the remote body-read contract and rejects object handles.
type bodyOnlyWorld struct {
	world.WorldState
	inner        world.WorldState
	batches      int
	bodyError    error
	withhold     bool
	allowHandles bool
	handles      int
}

func (w *bodyOnlyWorld) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	w.handles++
	if !w.allowHandles {
		return nil, false, errors.New("body lookup allocated an object handle")
	}
	return w.inner.GetObject(ctx, key)
}

func (w *bodyOnlyWorld) AccessWorldState(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	return w.inner.AccessWorldState(ctx, ref, cb)
}

func (w *bodyOnlyWorld) GetObjectBodiesBatchPage(ctx context.Context, keys []string, byteBudget int) ([]*world.ObjectBody, uint32, uint64, error) {
	w.batches++
	if w.bodyError != nil {
		return nil, 0, 0, w.bodyError
	}
	bodies, consumed, seqno, err := w.inner.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
	if err != nil || !w.withhold {
		return bodies, consumed, seqno, err
	}
	for _, body := range bodies {
		body.WithheldSize, body.Body = uint64(len(body.Body)), nil
	}
	return bodies, consumed, seqno, nil
}

// TestLookupObjectBodyUsesBodyRead preserves values and missing errors without resource allocation.
func TestLookupObjectBodyUsesBodyRead(t *testing.T) {
	// Seed a real World object behind the body-only transport boundary.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws := world.NewEngineWorldState(tb.Engine, true)
	state, _, err := world.CreateWorldObject(ctx, ws, "example/body", func(cursor *block.Cursor) error {
		cursor.SetBlock(block_mock.NewExample("retained value"), true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(state)

	// The singular typed read uses the same immutable body contract as batch reads.
	reader := &bodyOnlyWorld{inner: ws}
	value, err := world.LookupObjectBody[block_mock.Example](ctx, reader, "example/body")
	if err != nil {
		t.Fatal(err)
	}
	if value.GetMsg() != "retained value" || reader.batches != 1 {
		t.Fatalf("body = %v, requests = %d", value, reader.batches)
	}
	if _, err := world.LookupObjectBody[block_mock.Example](ctx, reader, "missing"); !errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("missing object error = %v", err)
	}

	// A body the transport withholds or rejects is read through the object.
	reader.allowHandles = true
	reader.withhold = true
	value, err = world.LookupObjectBody[block_mock.Example](ctx, reader, "example/body")
	if err != nil || value.GetMsg() != "retained value" || reader.handles != 1 {
		t.Fatalf("withheld body = %v, handles = %d, error = %v", value, reader.handles, err)
	}
	reader.withhold = false
	reader.bodyError = errors.New("remote response exceeds unary envelope")
	value, err = world.LookupObjectBody[block_mock.Example](ctx, reader, "example/body")
	if err != nil || value.GetMsg() != "retained value" || reader.handles != 2 {
		t.Fatalf("rejected body = %v, handles = %d, error = %v", value, reader.handles, err)
	}
}

// TestBodyReadsReportLostRootBlock checks that an object whose root block
// storage no longer holds reads as lost, not as a bare object: the single
// reads return block.ErrNotFound naming the block, and the batch marks only
// that entry, keeping its neighbors.
func TestBodyReadsReportLostRootBlock(t *testing.T) {
	// Seed a present object, a bare object and an object whose root block is
	// absent from storage.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws := world.NewEngineWorldState(tb.Engine, true)
	for _, key := range []string{"example/body", "example/lost"} {
		state, _, err := world.CreateWorldObject(ctx, ws, key, func(cursor *block.Cursor) error {
			cursor.SetBlock(block_mock.NewExample("retained value"), true)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		world.ReleaseObjectState(state)
	}
	bare, err := ws.CreateObject(ctx, "example/bare", nil)
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(bare)
	lost, err := world.MustGetObject(ctx, ws, "example/lost")
	if err != nil {
		t.Fatal(err)
	}
	rootRef, _, err := lost.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	absent, err := block.BuildBlockRef([]byte("a block storage never held"), nil)
	if err != nil {
		t.Fatal(err)
	}
	lostRef := rootRef.Clone()
	lostRef.RootRef = absent
	if _, err := lost.SetRootRef(ctx, lostRef, rootRef); err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(lost)

	// The single reads fail on the lost block and keep the bare object empty.
	if _, err := world.LookupObjectBody[block_mock.Example](ctx, ws, "example/lost"); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("typed lost body error = %v", err)
	}
	if _, _, err := world.LookupObjectBodyBytes(ctx, ws, "example/lost"); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("lost body bytes error = %v", err)
	}
	if data, found, err := world.LookupObjectBodyBytes(ctx, ws, "example/bare"); err != nil || !found || len(data) != 0 {
		t.Fatalf("bare body = %q, found = %v, error = %v", data, found, err)
	}

	// The batch marks only the lost entry.
	keys := []string{"example/body", "example/lost", "example/bare", "missing"}
	results, err := world.LookupObjectBodies[block_mock.Example](ctx, ws, keys)
	if err != nil {
		t.Fatal(err)
	}
	if r := results[0]; !r.Exists || r.MissingRoot != nil || r.Body.GetMsg() != "retained value" {
		t.Fatalf("present entry = %+v", r)
	}
	if r := results[1]; !r.Exists || r.Body != nil || !r.MissingRoot.EqualsRef(absent) {
		t.Fatalf("lost entry = %+v", r)
	}
	if r := results[2]; !r.Exists || r.MissingRoot != nil || r.Body == nil {
		t.Fatalf("bare entry = %+v", r)
	}
	if r := results[3]; r.Exists || r.MissingRoot != nil {
		t.Fatalf("missing entry = %+v", r)
	}
}

var _ world.WorldState = (*bodyOnlyWorld)(nil)
