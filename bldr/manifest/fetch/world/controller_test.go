package manifest_fetch_world

import (
	"context"
	stderrors "errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestControllerCoalescesManifestCollection checks shared collection and re-keying after every waiter joins.
func TestControllerCoalescesManifestCollection(t *testing.T) {
	// Bound the test with a five second timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Build a World with manifests for five ids at sequence two.
	const storeKey = "release/manifests"
	ids := []string{"core", "web", "app", "cli", "notes"}
	ws, tb := buildCollectionTestWorld(t, ctx, storeKey)
	for _, id := range ids {
		storeCollectionTestManifest(t, ctx, tb, ws, storeKey, id, "js", 2)
	}
	storeCollectionTestManifest(t, ctx, tb, ws, storeKey, ids[0], "desktop", 1)

	// Start a controller with a counting world state and one resolver per id.
	started := make(chan struct{})
	release := make(chan struct{})
	countedWS := &collectionCountingWorldState{
		WorldState: ws,
		seqno:      1,
		started:    started,
		release:    release,
	}
	ctrl := NewController(logrus.NewEntry(logrus.New()), nil, &Config{
		ObjectKeys:   []string{storeKey},
		DisableWatch: true,
	})
	defer func() { _ = ctrl.Close() }()
	for _, id := range ids {
		resolver := &fetchManifestResolver{c: ctrl, dir: manifest.NewFetchManifest(id, nil, []string{"js"}, 0)}
		ctrl.addResolver(resolver)
		defer ctrl.removeResolver(resolver)
	}

	// The leader begins sequence one and cannot return until the blocked graph
	// traversal completes. It therefore proves a later sequence re-key happens
	// before any result is published to its caller.
	type collectionResult struct {
		snapshot *manifestCollectionSnapshot
		err      error
	}
	leader := make(chan collectionResult, 1)
	go func() {
		snapshot, err := ctrl.collectManifests(ctx, countedWS)
		leader <- collectionResult{snapshot: snapshot, err: err}
	}()

	// Wait for the leader to start its blocked traversal.
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Cancel a waiter while the controller-owned traversal remains available to
	// the leader and other resolvers.
	cancelCtx, cancelCollection := context.WithCancel(ctx)
	canceled := make(chan error, 1)
	go func() {
		_, err := ctrl.collectManifests(cancelCtx, countedWS)
		canceled <- err
	}()
	cancelCollection()

	// The canceled collection must report the context error.
	select {
	case err := <-canceled:
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("canceled collection error = %v, want context canceled", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Resolve five IDs concurrently through the same controller and world state.
	type result struct {
		id      string
		handler *collectionTestHandler
		err     error
	}
	results := make(chan result, len(ids))
	joined := make(chan struct{}, len(ids))
	for _, id := range ids {
		go func() {
			handler := &collectionTestHandler{}
			resolver := &fetchManifestResolver{
				c:   ctrl,
				dir: manifest.NewFetchManifest(id, nil, []string{"js"}, 0),
			}
			waitCtx := &collectionWaitContext{Context: ctx, joined: joined}
			_, err := resolver.reconcileManifestsCore(waitCtx, logrus.NewEntry(logrus.New()), handler, countedWS)
			results <- result{id: id, handler: handler, err: err}
		}()
	}

	// Establish that every resolver joined the same sequence-one collection.
	for range ids {
		select {
		case <-joined:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	// Advance the world while the first traversal is blocked. No resolver may
	// publish that sequence-one map. Resolvers must coalesce again at
	// sequence two.
	countedWS.setSeqno(2)
	close(release)

	// The leader must publish a sequence-two snapshot.
	select {
	case result := <-leader:
		if result.err != nil {
			t.Fatalf("sequence-advanced manifest collection: %v", result.err)
		}
		if result.snapshot == nil || result.snapshot.key.seqno != 2 {
			t.Fatalf("leader manifest snapshot = %#v, want sequence 2", result.snapshot)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Every concurrent resolver must observe its manifest at sequence two.
	for range ids {
		select {
		case result := <-results:
			if result.err != nil {
				t.Fatalf("concurrent FetchManifest %s: %v", result.id, result.err)
			}
			assertCollectionTestManifest(t, result.handler, result.id, "js", 2)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	// The coalesced collections must traverse the graph four times.
	if got := countedWS.traversals(); got != 4 {
		t.Fatalf("manifest graph traversals across sequence advance = %d, want 4", got)
	}

	// The published snapshot must hold the sorted active ids at sequence two.
	ctrl.mtx.Lock()
	snapshot := ctrl.collectionSnapshot
	ctrl.mtx.Unlock()
	if snapshot == nil || snapshot.key.seqno != 2 || !slices.Equal(snapshot.key.manifestIDs, []string{"app", "cli", "core", "notes", "web"}) {
		t.Fatalf("published manifest snapshot = %#v, want sequence 2 sorted active IDs", snapshot)
	}

	// Reuse the same immutable snapshot for sequential IDs.
	for _, id := range ids {
		handler := &collectionTestHandler{}
		resolver := &fetchManifestResolver{
			c:   ctrl,
			dir: manifest.NewFetchManifest(id, nil, []string{"js"}, 0),
		}
		if _, err := resolver.reconcileManifestsCore(ctx, logrus.NewEntry(logrus.New()), handler, countedWS); err != nil {
			t.Fatalf("sequential FetchManifest %s: %v", id, err)
		}
		assertCollectionTestManifest(t, handler, id, "js", 2)
	}

	// The sequential resolutions must not traverse the graph again.
	if got := countedWS.traversals(); got != 4 {
		t.Fatalf("sequential manifest graph traversals = %d, want 4", got)
	}

	// A world sequence advance invalidates the snapshot and traverses again.
	countedWS.setSeqno(3)
	handler := &collectionTestHandler{}
	resolver := &fetchManifestResolver{
		c:   ctrl,
		dir: manifest.NewFetchManifest(ids[0], nil, []string{"js"}, 0),
	}
	if _, err := resolver.reconcileManifestsCore(ctx, logrus.NewEntry(logrus.New()), handler, countedWS); err != nil {
		t.Fatalf("FetchManifest after sequence advance: %v", err)
	}
	assertCollectionTestManifest(t, handler, ids[0], "js", 2)

	// The invalidated snapshot must add two more traversals.
	if got := countedWS.traversals(); got != 6 {
		t.Fatalf("manifest graph traversals after sequence advance = %d, want 6", got)
	}
}

// TestControllerSelectedManifestCollectionBoundsReleaseReads limits collection reads to the active manifest IDs.
func TestControllerSelectedManifestCollectionBoundsReleaseReads(t *testing.T) {
	// Bound the test with a five second timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Build a World with thirteen stored manifests.
	const storeKey = "release/manifests"
	manifestIDs := []string{
		"spacewave-app",
		"spacewave-cli",
		"spacewave-core",
		"spacewave-devtool",
		"spacewave-docs",
		"spacewave-forge",
		"spacewave-gateway",
		"spacewave-host",
		"spacewave-identity",
		"spacewave-notes",
		"spacewave-shell",
		"spacewave-web",
		"spacewave-world",
	}
	ws, tb := buildCollectionTestWorld(t, ctx, storeKey)
	for i, manifestID := range manifestIDs {
		storeCollectionTestManifest(t, ctx, tb, ws, storeKey, manifestID, "js", uint64(i+1))
	}

	// Start a controller with resolvers for two selected ids.
	countedWS := &collectionCountingWorldState{WorldState: ws, seqno: 1}
	ctrl := NewController(logrus.NewEntry(logrus.New()), nil, &Config{ObjectKeys: []string{storeKey}})
	t.Cleanup(func() { _ = ctrl.Close() })
	for _, manifestID := range []string{"spacewave-web", "spacewave-core", "spacewave-web"} {
		resolver := &fetchManifestResolver{c: ctrl, dir: manifest.NewFetchManifest(manifestID, nil, nil, 0)}
		ctrl.addResolver(resolver)
		t.Cleanup(func() { ctrl.removeResolver(resolver) })
	}

	// The snapshot must hold only the selected ids and their manifests.
	snapshot, err := ctrl.collectManifests(ctx, countedWS)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snapshot.key.manifestIDs, []string{"spacewave-core", "spacewave-web"}) {
		t.Fatalf("selected manifest IDs = %v", snapshot.key.manifestIDs)
	}
	if len(snapshot.manifests) != 2 || len(snapshot.manifests["spacewave-core"]) != 1 || len(snapshot.manifests["spacewave-web"]) != 1 {
		t.Fatalf("selected manifests = %#v", snapshot.manifests)
	}

	// The collection must read only the selected release refs.
	if got := countedWS.manifestReads.Load(); got != 2 {
		t.Fatalf("selected manifest reads = %d, want 2 of 13 release refs", got)
	}
}

// TestControllerRekeysUnsupportedHashReset rebuilds the collection after resetting an unreadable store.
func TestControllerRekeysUnsupportedHashReset(t *testing.T) {
	// Bound the test with a five second timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Store a manifest object whose block uses an unsupported hash type.
	const storeKey = "release/manifests"
	const badManifestKey = "release/manifests/bad"
	ws, _ := buildCollectionTestWorld(t, ctx, storeKey)
	badRef := &bucket.ObjectRef{
		RootRef: block.NewBlockRef(hash.NewHash(hash.HashType(999), []byte{1, 2, 3})),
	}
	{
		createdObject, err := ws.CreateObject(ctx, badManifestKey, badRef)
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := world_types.SetObjectType(ctx, ws, badManifestKey, bldr_manifest_world.ManifestTypeID); err != nil {
		t.Fatal(err)
	}
	if err := ws.SetGraphQuad(ctx, bldr_manifest_world.NewManifestQuad(storeKey, badManifestKey, "core")); err != nil {
		t.Fatal(err)
	}

	// Start a controller whose world state advances the seqno on delete.
	countedWS := &collectionCountingWorldState{
		WorldState:       ws,
		seqno:            1,
		seqnoAfterDelete: 2,
	}
	ctrl := NewController(logrus.NewEntry(logrus.New()), nil, &Config{ObjectKeys: []string{storeKey}})
	defer func() { _ = ctrl.Close() }()
	resolver := &fetchManifestResolver{c: ctrl, dir: manifest.NewFetchManifest("core", nil, nil, 0)}
	ctrl.addResolver(resolver)
	defer ctrl.removeResolver(resolver)

	// The reset must produce an empty snapshot at sequence two.
	snapshot, err := ctrl.collectManifests(ctx, countedWS)
	if err != nil {
		t.Fatalf("collect manifests after unsupported hash reset: %v", err)
	}
	if snapshot.key.seqno != 2 || len(snapshot.manifests) != 0 {
		t.Fatalf("manifest snapshot after reset = %#v, want empty sequence 2", snapshot)
	}

	// Each graph level is one batch. The selected and full walks of the stale
	// store each read the store and the bad manifest's empty edge set. The
	// selected walk of the empty replacement reads only the store.
	if got := countedWS.traversals(); got != 5 {
		t.Fatalf("manifest graph traversals across reset = %d, want 5", got)
	}

	// The manifest store must be reset and type-checked.
	if err := bldr_manifest_world.CheckManifestStoreType(ctx, ws, storeKey); err != nil {
		t.Fatalf("reset manifest store: %v", err)
	}

	// A cached post-reset collection must not traverse again.
	if _, err := ctrl.collectManifests(ctx, countedWS); err != nil {
		t.Fatalf("cached post-reset manifest collection: %v", err)
	}
	if got := countedWS.traversals(); got != 5 {
		t.Fatalf("post-reset manifest graph traversals = %d, want 5", got)
	}
}

// TestControllerRetriesFailedAndCanceledManifestCollections retries a failed controller-owned traversal.
func TestControllerRetriesFailedAndCanceledManifestCollections(t *testing.T) {
	// Bound the test with a five second timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Start a controller whose graph traversals fail.
	const storeKey = "release/manifests"
	ws, _ := buildCollectionTestWorld(t, ctx, storeKey)
	countedWS := &collectionCountingWorldState{
		WorldState:   ws,
		seqno:        1,
		traversalErr: stderrors.New("manifest graph unavailable"),
	}
	ctrl := NewController(logrus.NewEntry(logrus.New()), nil, &Config{ObjectKeys: []string{storeKey}})
	defer func() { _ = ctrl.Close() }()
	resolver := &fetchManifestResolver{c: ctrl, dir: manifest.NewFetchManifest("core", nil, nil, 0)}
	ctrl.addResolver(resolver)
	defer ctrl.removeResolver(resolver)

	// The failed and canceled collections must report their errors.
	if _, err := ctrl.collectManifests(ctx, countedWS); !stderrors.Is(err, countedWS.getTraversalErr()) {
		t.Fatalf("failed collection error = %v, want graph error", err)
	}
	countedWS.setTraversalErr(context.Canceled)
	if _, err := ctrl.collectManifests(ctx, countedWS); !stderrors.Is(err, context.Canceled) {
		t.Fatalf("canceled collection error = %v, want context canceled", err)
	}

	// Clearing the error must allow a retry and then a cached collection.
	countedWS.setTraversalErr(nil)
	if _, err := ctrl.collectManifests(ctx, countedWS); err != nil {
		t.Fatalf("retry manifest collection: %v", err)
	}
	if _, err := ctrl.collectManifests(ctx, countedWS); err != nil {
		t.Fatalf("cached manifest collection: %v", err)
	}

	// The retries must traverse the graph three times.
	if got := countedWS.traversals(); got != 3 {
		t.Fatalf("manifest graph traversals after retries = %d, want 3", got)
	}

	// Closing the controller must drop the collection snapshot.
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close manifest collection controller: %v", err)
	}
	ctrl.mtx.Lock()
	snapshot := ctrl.collectionSnapshot
	ctrl.mtx.Unlock()
	if snapshot != nil {
		t.Fatal("controller close retained manifest collection snapshot")
	}
}

// TestControllerRekeysManifestCollectionAfterResolverRemoval drops removed manifest IDs from the collection key.
func TestControllerRekeysManifestCollectionAfterResolverRemoval(t *testing.T) {
	// Bound the test with a five second timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Build a World with two manifests and add resolvers for both.
	const storeKey = "release/manifests"
	ws, tb := buildCollectionTestWorld(t, ctx, storeKey)
	storeCollectionTestManifest(t, ctx, tb, ws, storeKey, "core", "js", 2)
	storeCollectionTestManifest(t, ctx, tb, ws, storeKey, "web", "js", 2)
	countedWS := &collectionCountingWorldState{WorldState: ws, seqno: 1}
	ctrl := NewController(logrus.NewEntry(logrus.New()), nil, &Config{ObjectKeys: []string{storeKey}})
	defer func() { _ = ctrl.Close() }()

	// Add a resolver per manifest id.
	core := &fetchManifestResolver{c: ctrl, dir: manifest.NewFetchManifest("core", nil, nil, 0)}
	web := &fetchManifestResolver{c: ctrl, dir: manifest.NewFetchManifest("web", nil, nil, 0)}
	ctrl.addResolver(core)
	ctrl.addResolver(web)
	defer ctrl.removeResolver(core)

	// The initial collection must hold both ids.
	snapshot, err := ctrl.collectManifests(ctx, countedWS)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snapshot.key.manifestIDs, []string{"core", "web"}) || len(snapshot.manifests) != 2 {
		t.Fatalf("initial manifest snapshot = %#v", snapshot)
	}

	// Removing the web resolver must re-key the snapshot to core alone.
	ctrl.removeResolver(web)
	snapshot, err = ctrl.collectManifests(ctx, countedWS)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snapshot.key.manifestIDs, []string{"core"}) || len(snapshot.manifests) != 1 || len(snapshot.manifests["core"]) != 1 {
		t.Fatalf("post-removal manifest snapshot = %#v", snapshot)
	}

	// The re-key must traverse the graph twice more.
	if got := countedWS.traversals(); got != 4 {
		t.Fatalf("manifest traversals after resolver removal = %d, want 4", got)
	}
}

// buildCollectionTestWorld creates a World containing the manifest store.
func buildCollectionTestWorld(
	t *testing.T,
	ctx context.Context,
	storeKey string,
) (world.WorldState, *testbed.Testbed) {
	// Mark the helper and start a testbed.
	t.Helper()

	// Start a testbed and an empty cursor for the World state.
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Build the World state on the empty cursor.
	ocs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ocs.Release)
	ws, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}

	// Create the manifest store in the World.
	if _, err := bldr_manifest_world.CreateManifestStore(ctx, ws, storeKey); err != nil {
		t.Fatal(err)
	}
	return ws, tb
}

// storeCollectionTestManifest writes and links one manifest in the fixture World.
func storeCollectionTestManifest(
	t *testing.T,
	ctx context.Context,
	tb *testbed.Testbed,
	ws world.WorldState,
	storeKey string,
	manifestID string,
	platformID string,
	rev uint64,
) {
	// Mark the helper and build the manifest meta for the stored manifest.
	t.Helper()

	// Build the manifest meta for the stored manifest.
	meta := &manifest.ManifestMeta{
		ManifestId: manifestID,
		BuildType:  "production",
		PlatformId: platformID,
		Rev:        rev,
	}

	// Write the manifest block through a fresh cursor.
	cursor, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()

	// Write the manifest block into the cursor transaction.
	tx, bcs := cursor.BuildTransaction(nil)
	bcs.SetBlock(manifest.NewManifest(meta, "entrypoint"), true)
	rootRef, _, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	cursor.SetRootRef(rootRef)

	// Store the manifest reference in the World under its key.
	manifestRef := manifest.NewManifestRef(meta, cursor.GetRef())
	manifestKey := manifest.NewManifestKey(storeKey, meta)
	if err := bldr_manifest_world.ExStoreManifestOp(
		ctx,
		ws,
		peer.ID("test"),
		manifestKey,
		[]string{storeKey},
		manifestRef,
	); err != nil {
		t.Fatal(err)
	}
}

// assertCollectionTestManifest requires the resolver to publish the selected manifest revision.
func assertCollectionTestManifest(
	t *testing.T,
	handler *collectionTestHandler,
	manifestID string,
	platformID string,
	rev uint64,
) {
	// Mark the helper and check the single fetched value.
	t.Helper()
	if len(handler.values) != 1 {
		t.Fatalf("FetchManifest %s values = %d, want 1", manifestID, len(handler.values))
	}
	value, ok := handler.values[0].(*manifest.FetchManifestValue)
	if !ok {
		t.Fatalf("FetchManifest %s value type = %T", manifestID, handler.values[0])
	}

	// The value must carry one manifest ref with the expected metadata.
	refs := value.GetManifestRefs()
	if len(refs) != 1 {
		t.Fatalf("FetchManifest %s refs = %d, want 1", manifestID, len(refs))
	}
	meta := refs[0].GetMeta()
	if meta.GetManifestId() != manifestID || meta.GetPlatformId() != platformID || meta.GetRev() != rev {
		t.Fatalf("FetchManifest %s metadata = %#v", manifestID, meta)
	}
}

// collectionWaitContext reports the first promise wait of one resolver.
// The counting World's GetSeqno ignores ctx, so Promise.Await is its first Done call.
type collectionWaitContext struct {
	// Context owns the resolver's cancellation.
	context.Context
	// joined records entry into the blocked collection promise.
	joined chan<- struct{}
	// once records this resolver only once across re-keyed collections.
	once sync.Once
}

// Done records the promise wait and preserves the resolver's cancellation.
func (c *collectionWaitContext) Done() <-chan struct{} {
	// Record the first wait without counting later sequence retries again.
	c.once.Do(func() { c.joined <- struct{}{} })

	// Preserve the original cancellation signal.
	return c.Context.Done()
}

// collectionCountingWorldState controls revision changes and graph traversal gates.
type collectionCountingWorldState struct {
	// WorldState supplies real object and graph operations.
	world.WorldState

	// mtx guards the controlled revision and graph traversal state.
	mtx sync.Mutex
	// seqno is the revision returned to collection callers.
	seqno uint64
	// traversalCount counts graph batches begun.
	traversalCount int
	// manifestReads counts object-body accesses independently of graph batches.
	manifestReads atomic.Int64
	// traversalErr is the injected graph traversal result.
	traversalErr error
	// seqnoAfterDelete advances the fixture after an unsupported store is reset.
	seqnoAfterDelete uint64
	// started reports the first graph traversal.
	started chan struct{}
	// startedOnce publishes that first traversal only once.
	startedOnce sync.Once
	// release gates graph traversal completion when non-nil.
	release <-chan struct{}
}

// GetObject counts manifest-body reads through the returned object.
func (w *collectionCountingWorldState) GetObject(
	ctx context.Context,
	key string,
) (world.ObjectState, bool, error) {
	obj, ok, err := w.WorldState.GetObject(ctx, key)
	if obj == nil {
		return nil, ok, err
	}
	return &collectionCountingObjectState{
		ObjectState:   obj,
		manifestReads: &w.manifestReads,
	}, ok, err
}

// GetSeqno returns the revision controlled by this fixture.
func (w *collectionCountingWorldState) GetSeqno(context.Context) (uint64, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	return w.seqno, nil
}

// collectionCountingObjectState counts reads through one manifest object.
type collectionCountingObjectState struct {
	// ObjectState supplies the real object's body access.
	world.ObjectState

	// manifestReads counts body-access attempts.
	manifestReads *atomic.Int64
}

// AccessWorldState counts access to a manifest object body.
func (s *collectionCountingObjectState) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	s.manifestReads.Add(1)
	return s.ObjectState.AccessWorldState(ctx, ref, cb)
}

// DeleteObject applies the configured revision change after deleting an object.
func (w *collectionCountingWorldState) DeleteObject(ctx context.Context, key string) (bool, error) {
	deleted, err := w.WorldState.DeleteObject(ctx, key)
	if err == nil && w.seqnoAfterDelete != 0 {
		w.setSeqno(w.seqnoAfterDelete)
	}
	return deleted, err
}

// DeleteObjects applies the configured revision change after a batch delete.
func (w *collectionCountingWorldState) DeleteObjects(ctx context.Context, keys []string) ([]bool, error) {
	deleted, err := w.WorldState.DeleteObjects(ctx, keys)
	if err == nil && w.seqnoAfterDelete != 0 {
		w.setSeqno(w.seqnoAfterDelete)
	}
	return deleted, err
}

// LookupGraphQuadsBatch counts and gates a batched manifest graph traversal.
func (w *collectionCountingWorldState) LookupGraphQuadsBatch(
	ctx context.Context,
	filters []world.GraphQuad,
	limitPerFilter uint32,
) ([][]world.GraphQuad, error) {
	// Count the traversal and snapshot the blocking state.
	w.mtx.Lock()
	w.traversalCount++
	traversalErr := w.traversalErr
	release := w.release
	started := w.started
	w.mtx.Unlock()

	// Signal the traversal start.
	if started != nil {
		w.startedOnce.Do(func() { close(started) })
	}

	// Block until the traversal is released or the context ends.
	if release != nil {
		select {
		case <-ctx.Done():
			return nil, context.Canceled
		case <-release:
		}
	}

	// Report the configured traversal error.
	if traversalErr != nil {
		return nil, traversalErr
	}
	return w.WorldState.LookupGraphQuadsBatch(ctx, filters, limitPerFilter)
}

// AccessCayleyGraph counts and gates a direct manifest graph traversal.
func (w *collectionCountingWorldState) AccessCayleyGraph(
	ctx context.Context,
	write bool,
	cb func(context.Context, world.CayleyHandle) error,
) error {
	// Count the traversal and snapshot the blocking state.
	w.mtx.Lock()
	w.traversalCount++
	traversalErr := w.traversalErr
	release := w.release
	started := w.started
	w.mtx.Unlock()

	// Signal the traversal start.
	if started != nil {
		w.startedOnce.Do(func() { close(started) })
	}

	// Block until the traversal is released or the context ends.
	if release != nil {
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-release:
		}
	}

	// Report the configured traversal error.
	if traversalErr != nil {
		return traversalErr
	}
	return w.WorldState.AccessCayleyGraph(ctx, write, cb)
}

// setSeqno publishes the fixture World revision.
func (w *collectionCountingWorldState) setSeqno(seqno uint64) {
	w.mtx.Lock()
	w.seqno = seqno
	w.mtx.Unlock()
}

// setTraversalErr sets the next graph traversal result.
func (w *collectionCountingWorldState) setTraversalErr(err error) {
	w.mtx.Lock()
	w.traversalErr = err
	w.mtx.Unlock()
}

// getTraversalErr returns the configured graph traversal failure.
func (w *collectionCountingWorldState) getTraversalErr() error {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	return w.traversalErr
}

// traversals returns the number of graph traversals begun.
func (w *collectionCountingWorldState) traversals() int {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	return w.traversalCount
}

// collectionTestHandler retains values published by a manifest resolver.
type collectionTestHandler struct {
	// values holds published values in their assigned slots.
	values []directive.Value
	// idle is the last reported resolver idle state.
	idle bool
}

// AddValue retains the resolver value and assigns its one-based ID.
func (h *collectionTestHandler) AddValue(value directive.Value) (uint32, bool) {
	h.values = append(h.values, value)
	return uint32(len(h.values)), true
}

// RemoveValue removes the value identified by its one-based ID.
func (h *collectionTestHandler) RemoveValue(id uint32) (directive.Value, bool) {
	if id == 0 || int(id) > len(h.values) {
		return nil, false
	}
	value := h.values[id-1]
	h.values[id-1] = nil
	return value, true
}

// CountValues reports the number of value slots allocated by the handler.
func (h *collectionTestHandler) CountValues(allResolvers bool) int {
	return len(h.values)
}

// ClearValues removes every retained value and returns its IDs.
func (h *collectionTestHandler) ClearValues() []uint32 {
	ids := make([]uint32, len(h.values))
	for i := range h.values {
		ids[i] = uint32(i + 1)
	}
	h.values = nil
	return ids
}

// MarkIdle records the resolver's idle state.
func (h *collectionTestHandler) MarkIdle(idle bool) {
	h.idle = idle
}

// AddValueRemovedCallback returns an inert removal callback registration.
func (h *collectionTestHandler) AddValueRemovedCallback(uint32, func()) func() {
	return func() {}
}

// AddResolverRemovedCallback returns an inert resolver callback registration.
func (h *collectionTestHandler) AddResolverRemovedCallback(func()) func() {
	return func() {}
}

// AddResolver returns an inert child-resolver registration.
func (h *collectionTestHandler) AddResolver(directive.Resolver, func()) func() {
	return func() {}
}

// _ is a type assertion
var _ directive.ResolverHandler = (*collectionTestHandler)(nil)

// _ is a type assertion
var _ world.WorldState = (*collectionCountingWorldState)(nil)
