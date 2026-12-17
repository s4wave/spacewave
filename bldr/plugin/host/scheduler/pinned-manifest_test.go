package plugin_host_scheduler

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/routine"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// pinnedFixture is a World manifest store and a plugin host that runs "js".
type pinnedFixture struct {
	ctx   context.Context
	le    *logrus.Entry
	ws    world.WorldState
	hosts *pluginHostSet
}

// pinnedHostKey is the fixture's plugin-host manifest store.
const pinnedHostKey = "plugin-host"

// newPinnedFixture opens a World testbed with an empty manifest store.
func newPinnedFixture(t *testing.T) *pinnedFixture {
	// Bind a bounded context and logger for the test.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	t.Cleanup(cancel)
	le := logrus.NewEntry(logrus.New())

	// Open a World testbed and an empty cursor over it.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	cursor, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cursor.Release)

	// Build a mock World state with the plugin-host manifest store.
	ws, err := world_block.BuildMockWorldState(ctx, le, true, cursor, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manifest_world.CreateManifestStore(ctx, ws, pinnedHostKey); err != nil {
		t.Fatal(err)
	}
	hosts := &pluginHostSet{pluginHosts: []plugin_host.PluginHost{&testPluginHost{id: "js"}}, settled: true}
	return &pinnedFixture{ctx: ctx, le: le, ws: ws, hosts: hosts}
}

// store links ref into the host's manifest store under key.
func (f *pinnedFixture) store(t *testing.T, key string, ref *manifest.ManifestRef) {
	t.Helper()
	if err := manifest_world.ExStoreManifestOp(f.ctx, f.ws, "", key, []string{pinnedHostKey}, ref); err != nil {
		t.Fatal(err)
	}
}

// pinned builds the "colors" plugin instance pinned to root.
func (f *pinnedFixture) pinned(root string) *pluginInstance {
	return &pluginInstance{
		c: &Controller{conf: &Config{WatchFetchManifest: true, DisableStoreManifest: true}, objKey: pinnedHostKey}, le: f.le, pluginID: "colors",
		manifestRoot:            root,
		downloadManifestRoutine: routine.NewStateRoutineContainerWithLoggerVT[*manifest.ManifestSnapshot](f.le),
		executePluginRoutine:    routine.NewStateRoutineContainerWithLogger(executePluginArgsEqual, f.le),
		pluginLoadStateCtr:      ccontainer.NewCContainer[bldr_plugin.PluginLoadState](bldr_plugin.NewPluginLoadState(nil, bldr_plugin.InitialCapabilityRegistrationPending)),
		runningPluginCtr:        ccontainer.NewCContainer[bldr_plugin.RunningPlugin](nil),
	}
}

// selectManifest runs instance's manifest selection over the stored host object.
func (f *pinnedFixture) selectManifest(t *testing.T, instance *pluginInstance) {
	// Load the host object, releasing it before returning.
	t.Helper()
	obj, found, err := f.ws.GetObject(f.ctx, pinnedHostKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		t.Fatalf("host object: %t, %v", found, err)
	}

	// Run selection over the loaded host object.
	if _, _, err := instance.processManifestWorldState(f.ctx, f.le, f.hosts, f.ws, obj); err != nil {
		t.Fatal(err)
	}
}

// TestPinnedManifestRetainsExactRevision exercises immutable selection through stored World manifests.
func TestPinnedManifestRetainsExactRevision(t *testing.T) {
	// Store two executable revisions under the same plugin host.
	f := newPinnedFixture(t)
	old, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 1)
	newer, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 2)
	oldKey := manifest.NewManifestKey(pinnedHostKey, old.GetMeta())

	// A signed release stores an authorization envelope whose own root differs
	// from the executable's.
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.SignReleaseAuthorization(key); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []*manifest.ManifestRef{old, newer} {
		f.store(t, manifest.NewManifestKey(pinnedHostKey, ref.GetMeta()), ref)
	}

	// An unrelated retained revision lives in a closed Space. Exact lookup must
	// filter its identity without opening that unavailable bucket.
	closed, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 3)
	closed.GetManifestRef().BucketId = "closed-space"
	f.store(t, "a-closed-artifact", closed)

	// A newer installed revision does not alter the pinned execution.
	instance := f.pinned(old.GetManifestRef().GetRootRef().GetHash().MarshalString())
	f.selectManifest(t, instance)
	selected := instance.executePluginRoutine.GetState()
	if selected == nil || !selected.manifestSnapshot.GetManifestRef().EqualVT(old.GetManifestRef()) {
		t.Fatalf("pinned selection = %#v, want %s", selected, old.GetManifestRef().String())
	}

	// Losing the exact artifact is unavailable, even while the newer one remains.
	if err := f.ws.DeleteGraphQuad(f.ctx, manifest_world.NewManifestQuad(pinnedHostKey, oldKey, "colors")); err != nil {
		t.Fatal(err)
	}
	f.selectManifest(t, instance)
	if instance.executePluginRoutine.GetState() != nil {
		t.Fatal("missing pinned artifact fell back to another executable")
	}
	assertPinnedTransient(t, instance)

	// Restoring the artifact makes the same pinned request usable without new code.
	if err := f.ws.SetGraphQuad(f.ctx, manifest_world.NewManifestQuad(pinnedHostKey, oldKey, "colors")); err != nil {
		t.Fatal(err)
	}
	f.selectManifest(t, instance)
	selected = instance.executePluginRoutine.GetState()
	if selected == nil || !selected.manifestSnapshot.GetManifestRef().EqualVT(old.GetManifestRef()) {
		t.Fatal("restored pinned artifact was not selected")
	}

	// An untyped direct manifest remains usable beside an unreadable reference
	// envelope.
	const legacyKey = "legacy-direct"
	legacy, err := f.ws.CreateObject(f.ctx, legacyKey, old.GetManifestRef())
	world.ReleaseObjectState(legacy)
	if err != nil {
		t.Fatal(err)
	}

	// Keep a sibling whose envelope block is missing, so it cannot supply a
	// root match.
	missing := old.GetManifestRef().Clone()
	missing.RootRef.Hash.Hash[0] ^= 0xff
	broken, err := f.ws.CreateObject(f.ctx, "broken-envelope", missing)
	world.ReleaseObjectState(broken)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(f.ctx, f.ws, "broken-envelope", manifest_world.ManifestRefTypeID); err != nil {
		t.Fatal(err)
	}

	// Replace the signed graph edge with its legacy equivalent without
	// repairing the broken sibling.
	if err := f.ws.DeleteGraphQuad(f.ctx, manifest_world.NewManifestQuad(pinnedHostKey, oldKey, "colors")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{legacyKey, "broken-envelope"} {
		if err := f.ws.SetGraphQuad(f.ctx, manifest_world.NewManifestQuad(pinnedHostKey, key, "colors")); err != nil {
			t.Fatal(err)
		}
	}
	f.selectManifest(t, instance)
	selected = instance.executePluginRoutine.GetState()
	if selected == nil || !selected.manifestSnapshot.GetManifestRef().EqualVT(old.GetManifestRef()) {
		t.Fatal("legacy pinned artifact was blocked by an unreadable sibling")
	}

	// An unreadable candidate is not proof that a running pin disappeared: the
	// selection reports the error and keeps the running pin and its retry.
	if err := f.ws.DeleteGraphQuad(f.ctx, manifest_world.NewManifestQuad(pinnedHostKey, legacyKey, "colors")); err != nil {
		t.Fatal(err)
	}
	obj, err := world.MustGetObject(f.ctx, f.ws, pinnedHostKey)
	if err != nil {
		t.Fatal(err)
	}
	_, _, selectErr := instance.processManifestWorldState(f.ctx, f.le, f.hosts, f.ws, obj)
	world.ReleaseObjectState(obj)
	if selectErr == nil || instance.executePluginRoutine.GetState() == nil {
		t.Fatal("unidentified read failure stopped the running pin instead of retaining its retry")
	}
}

// cancelObjectWorld is a World whose read of one object fails as cancelled.
type cancelObjectWorld struct {
	world.WorldState
	// key is the object whose read is cancelled.
	key string
}

// GetObject reads an object, or fails as cancelled for the chosen key.
func (w *cancelObjectWorld) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	if key == w.key {
		return nil, false, context.Canceled
	}
	return w.WorldState.GetObject(ctx, key)
}

// TestPinnedManifestRetainsCancellation checks that a cancelled read of a
// sibling candidate returns the cancellation, instead of reporting the
// candidate as unreadable, and keeps the running signed pin.
func TestPinnedManifestRetainsCancellation(t *testing.T) {
	// Store a signed executable and pin it.
	f := newPinnedFixture(t)
	signed, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 1)
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := signed.SignReleaseAuthorization(key); err != nil {
		t.Fatal(err)
	}
	f.store(t, manifest.NewManifestKey(pinnedHostKey, signed.GetMeta()), signed)
	instance := f.pinned(signed.GetManifestRef().GetRootRef().GetHash().MarshalString())
	f.selectManifest(t, instance)
	if instance.executePluginRoutine.GetState() == nil {
		t.Fatal("signed pinned artifact was not selected")
	}

	// Link a sibling envelope whose read is cancelled.
	other, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 2)
	f.store(t, "a-cancelled-sibling", other)
	obj, found, err := f.ws.GetObject(f.ctx, pinnedHostKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		t.Fatalf("host object: %t, %v", found, err)
	}

	// Select again: the cancellation surfaces and the running pin stays.
	cancelling := &cancelObjectWorld{WorldState: f.ws, key: "a-cancelled-sibling"}
	_, _, selectErr := instance.processManifestWorldState(f.ctx, f.le, f.hosts, cancelling, obj)
	if !errors.Is(selectErr, context.Canceled) {
		t.Fatalf("selection with a cancelled read returned %v, want context.Canceled", selectErr)
	}
	if instance.executePluginRoutine.GetState() == nil {
		t.Fatal("cancellation dropped the running pin")
	}
}

// failFirstReadWorld is a World whose first read of one object fails with err.
type failFirstReadWorld struct {
	world.WorldState
	// key is the object whose first read fails.
	key string
	// err is the failure.
	err error
	// failed is set once the failure was returned.
	failed bool
}

// GetObject reads an object, failing the first read of the chosen key.
func (w *failFirstReadWorld) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	if key == w.key && !w.failed {
		w.failed = true
		return nil, false, w.err
	}
	return w.WorldState.GetObject(ctx, key)
}

// TestPinnedManifestUntypedReadFailure checks that an untyped candidate whose
// envelope cannot be read is reported, not treated as a direct manifest that
// does not match: a storage failure or a cancellation is no proof the pinned
// executable is gone, so the running pin and its retry stay.
func TestPinnedManifestUntypedReadFailure(t *testing.T) {
	// Select a signed executable, so the pin is running.
	f := newPinnedFixture(t)
	signed, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 1)
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := signed.SignReleaseAuthorization(key); err != nil {
		t.Fatal(err)
	}
	signedKey := manifest.NewManifestKey(pinnedHostKey, signed.GetMeta())
	f.store(t, signedKey, signed)
	instance := f.pinned(signed.GetManifestRef().GetRootRef().GetHash().MarshalString())
	f.selectManifest(t, instance)
	if instance.executePluginRoutine.GetState() == nil {
		t.Fatal("signed pinned artifact was not selected")
	}

	// Replace its edge with an untyped envelope whose block is missing.
	missing := signed.GetManifestRef().Clone()
	missing.RootRef.Hash.Hash[0] ^= 0xff
	broken, err := f.ws.CreateObject(f.ctx, "untyped-broken", missing)
	world.ReleaseObjectState(broken)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ws.DeleteGraphQuad(f.ctx, manifest_world.NewManifestQuad(pinnedHostKey, signedKey, "colors")); err != nil {
		t.Fatal(err)
	}
	if err := f.ws.SetGraphQuad(f.ctx, manifest_world.NewManifestQuad(pinnedHostKey, "untyped-broken", "colors")); err != nil {
		t.Fatal(err)
	}

	// Load the host object for the selections below.
	obj, found, err := f.ws.GetObject(f.ctx, pinnedHostKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		t.Fatalf("host object: %t, %v", found, err)
	}

	// A missing envelope block is reported and keeps the running pin.
	_, _, selectErr := instance.processManifestWorldState(f.ctx, f.le, f.hosts, f.ws, obj)
	if selectErr == nil || instance.executePluginRoutine.GetState() == nil {
		t.Fatalf("unreadable untyped envelope returned %v, pin kept %t", selectErr, instance.executePluginRoutine.GetState() != nil)
	}

	// A cancelled first read is reported as cancellation, though a second
	// read of the object would succeed.
	cancelling := &failFirstReadWorld{WorldState: f.ws, key: "untyped-broken", err: context.Canceled}
	_, _, selectErr = instance.processManifestWorldState(f.ctx, f.le, f.hosts, cancelling, obj)
	if !errors.Is(selectErr, context.Canceled) || instance.executePluginRoutine.GetState() == nil {
		t.Fatalf("cancelled untyped read returned %v, pin kept %t", selectErr, instance.executePluginRoutine.GetState() != nil)
	}
}

// TestPinnedManifestMissingIsProven fails a pinned load as missing only when
// the host set is complete and the manifest at the root was read whole and
// declares a platform no host runs. A host set taken while the lookup is
// busy or failing, or a root whose block cannot be read, stays a failure
// that may pass.
func TestPinnedManifestMissingIsProven(t *testing.T) {
	// Store a web-only build while only a native host is registered.
	f := newPinnedFixture(t)
	web, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 1)
	f.store(t, manifest.NewManifestKey(pinnedHostKey, web.GetMeta()), web)
	root := web.GetManifestRef().GetRootRef().GetHash().MarshalString()
	native := []plugin_host.PluginHost{&testPluginHost{id: "desktop/darwin/arm64"}}

	// A host set taken before the lookup settled may still lack the web host.
	f.hosts = &pluginHostSet{pluginHosts: native}
	instance := f.pinned(root)
	f.selectManifest(t, instance)
	assertPinnedTransient(t, instance)

	// A host set carrying a resolver error may lack the failing host.
	f.hosts = &pluginHostSet{pluginHosts: native, err: errors.New("host resolver failed"), settled: true}
	instance = f.pinned(root)
	f.selectManifest(t, instance)
	assertPinnedTransient(t, instance)

	// A settled, error-free set proves the pinned root has no build here.
	f.hosts = &pluginHostSet{pluginHosts: native, settled: true}
	instance = f.pinned(root)
	f.selectManifest(t, instance)
	state := instance.pluginLoadStateCtr.GetValue()
	var missing *bldr_plugin.PinnedManifestMissingError
	if !errors.As(state.GetStartupError(), &missing) || missing.ManifestRoot != root || missing.PluginID != "colors" {
		t.Fatalf("web-only pinned build: startup error %v, want PinnedManifestMissingError", state.GetStartupError())
	}

	// Plant a "js" build whose root block was never written.
	absent, err := hash.Sum(hash.RecommendedHashType, []byte("absent manifest block"))
	if err != nil {
		t.Fatal(err)
	}
	unread, _ := storeTestWorldManifest(t, f.ctx, f.ws, "colors", "js", 2)
	unread.GetManifestRef().GetRootRef().Hash = absent
	f.store(t, "an-unread-artifact", unread)

	// A root that could not be read is not proven missing: the load waits.
	f.hosts = &pluginHostSet{pluginHosts: []plugin_host.PluginHost{&testPluginHost{id: "js"}}, settled: true}
	instance = f.pinned(absent.MarshalString())
	f.selectManifest(t, instance)
	if instance.executePluginRoutine.GetState() != nil {
		t.Fatal("unreadable pinned root selected an executable")
	}
	assertPinnedTransient(t, instance)
}

// assertPinnedTransient fails unless instance's load failed with no cause, the
// state that waits for the World or its storage to change.
func assertPinnedTransient(t *testing.T, instance *pluginInstance) {
	t.Helper()
	state := instance.pluginLoadStateCtr.GetValue()
	if state.GetInitialCapabilityRegistrationState() != bldr_plugin.InitialCapabilityRegistrationFailed || state.GetStartupError() != nil {
		t.Fatalf("pinned load = %v, %v; want a failure with no cause", state.GetInitialCapabilityRegistrationState(), state.GetStartupError())
	}
}
