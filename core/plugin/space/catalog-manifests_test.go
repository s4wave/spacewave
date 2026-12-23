//go:build !js

package plugin_space

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// testCatalogEngineController resolves LookupWorldEngine for one catalog Space engine ID.
type testCatalogEngineController struct {
	engineID string
	engine   world.Engine
}

// GetControllerInfo returns controller metadata.
func (*testCatalogEngineController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/catalog-world-engine", controller.MustParseVersion("0.0.1"), "test catalog world engine")
}

// Execute waits until ctx ends.
func (*testCatalogEngineController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective resolves LookupWorldEngine for engineID.
func (c *testCatalogEngineController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	d, ok := di.GetDirective().(world.LookupWorldEngine)
	if !ok || d.LookupWorldEngineID() != c.engineID {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		handler.AddValue(c.engine)
		handler.MarkIdle(true)
		<-ctx.Done()
		return nil
	}), nil)
}

// Close releases the controller.
func (*testCatalogEngineController) Close() error {
	return nil
}

// TestCatalogManifestResolverFollowLatestPinAndFallback verifies DevicePolicy
// catalog consent, follow_latest ManifestTypeID-indexed updates (zero wakes on
// non-manifest commits), immutable manifest_key/manifest_ref pins, zero
// manifest objects in the consuming Space, and local fallback when unmounted.
func TestCatalogManifestResolverFollowLatestPinAndFallback(t *testing.T) {
	// Create a parent bus and two independent Space Worlds: catalog (aperture) and consumer (cjs).
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	parentBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}
	catalogTB, err := testbed.Default(ctx)
	if err != nil {
		t.Fatalf("catalog testbed: %v", err)
	}
	defer catalogTB.Release()
	consumerTB, err := testbed.Default(ctx)
	if err != nil {
		t.Fatalf("consumer testbed: %v", err)
	}
	defer consumerTB.Release()

	// Create the catalog manifest store root and publish rev 1 of pluginReadinessPluginID.
	if err := world.ExecTransaction(ctx, catalogTB.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "manifests", &bucket.ObjectRef{})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, "manifests", bldr_manifest_world.ManifestStoreTypeID)
	}); err != nil {
		t.Fatalf("create catalog manifest store: %v", err)
	}
	rev1Ref := createReadinessManifestRev(t, ctx, catalogTB, 1)
	rev1Key := bldr_manifest.NewManifestArtifactKey(rev1Ref.GetManifestRef())
	if err := bldr_manifest_world.ExStoreManifestOp(
		ctx, catalogTB.WorldState, catalogTB.Volume.GetPeerID(), rev1Key, []string{"manifests"}, rev1Ref,
	); err != nil {
		t.Fatalf("ExStoreManifestOp rev 1: %v", err)
	}

	// Register catalog Space's World Engine on parentBus.
	catalogAddr := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "aperture"}
	catalogSO := sobject.NewSharedObjectRef("spacewave", "acct-1", "aperture", "aperture")
	catalogEngineID := space.SpaceEngineId(catalogSO)
	_, err = parentBus.AddController(ctx, &testCatalogEngineController{engineID: catalogEngineID, engine: catalogTB.Engine}, nil)
	if err != nil {
		t.Fatalf("AddController(catalogEngine): %v", err)
	}

	// Start PolicyStore initially empty (aperture not yet approved as catalog).
	stateRoot := t.TempDir()
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatalf("NewPolicyStore: %v", err)
	}
	woken := make(chan struct{}, 16)
	resolver := newCatalogManifestResolver(ctx, parentBus, le, store, func() {
		select {
		case woken <- struct{}{}:
		default:
		}
	})
	defer resolver.release()

	// Verify an unapproved catalog Space is refused.
	followRef := []*space_world.CatalogManifestRef{{
		CatalogSpaceId: "aperture",
		FollowLatest:   true,
	}}
	activeFollow := make(map[string]struct{})
	if got := resolver.resolveRefs(ctx, pluginReadinessPluginID, followRef, activeFollow); len(got) != 0 {
		t.Fatalf("resolveRefs for unapproved catalog = %d refs, want 0", len(got))
	}

	// Approve aperture in DevicePolicy.plugin_catalog_space and reload PolicyStore.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision:           1,
		PluginCatalogSpace: []*device_policy.SpaceAddress{catalogAddr},
	}); err != nil {
		t.Fatalf("WriteFile approve catalog: %v", err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("store.Reload: %v", err)
	}
	select {
	case <-woken:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for policy wake after approving catalog Space")
	}

	// Verify follow_latest resolves rev 1 while consuming Space holds zero manifest objects.
	got := resolver.resolveRefs(ctx, pluginReadinessPluginID, followRef, activeFollow)
	if len(got) != 1 || got[0].GetMeta().GetRev() != 1 {
		t.Fatalf("resolveRefs follow_latest rev 1 = %+v, want rev 1", got)
	}
	consumerManifests, err := world_types.ListObjectsWithType(ctx, consumerTB.WorldState, bldr_manifest_world.ManifestTypeID)
	if err != nil || len(consumerManifests) != 0 {
		t.Fatalf("consumer Space manifests = (%v, %v), want 0 manifest objects", consumerManifests, err)
	}

	// Allow the ManifestTypeID watcher to register, then commit a non-manifest object
	// in aperture and verify zero catalog wakes occur.
	time.Sleep(40 * time.Millisecond)
	resolver.wakeCount.Store(0)
	err = world.ExecTransaction(ctx, catalogTB.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "goals/non-manifest", &bucket.ObjectRef{})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, "goals/non-manifest", "glados/goal")
	})
	if err != nil {
		t.Fatalf("write non-manifest object: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if w := resolver.wakeCount.Load(); w != 0 {
		t.Fatalf("catalog watcher woke %d times on non-manifest commit, want 0", w)
	}

	// Publish rev 2 in aperture and confirm the watcher wakes and resolves rev 2.
	rev2Ref := createReadinessManifestRev(t, ctx, catalogTB, 2)
	rev2Key := bldr_manifest.NewManifestArtifactKey(rev2Ref.GetManifestRef())
	if err := bldr_manifest_world.ExStoreManifestOp(
		ctx, catalogTB.WorldState, catalogTB.Volume.GetPeerID(), rev2Key, []string{"manifests"}, rev2Ref,
	); err != nil {
		t.Fatalf("ExStoreManifestOp rev 2: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for resolver.wakeCount.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if resolver.wakeCount.Load() == 0 {
		t.Fatal("catalog watcher did not wake after publishing rev 2 manifest")
	}
	got2 := resolver.resolveRefs(ctx, pluginReadinessPluginID, followRef, activeFollow)
	if len(got2) != 1 || got2[0].GetMeta().GetRev() != 2 {
		t.Fatalf("resolveRefs follow_latest after rev 2 = %+v, want rev 2", got2)
	}

	// Verify immutable pin (manifest_key + manifest_ref) selects exact rev 1 and refuses mismatch.
	rev1RootHash := rev1Ref.GetManifestRef().GetRootRef().GetHash().MarshalString()
	pinnedRef := []*space_world.CatalogManifestRef{{
		CatalogSpaceId: "aperture",
		FollowLatest:   false,
		ManifestKey:    rev1Key,
		ManifestRef:    rev1RootHash,
	}}
	gotPinned := resolver.resolveRefs(ctx, pluginReadinessPluginID, pinnedRef, make(map[string]struct{}))
	if len(gotPinned) != 1 || gotPinned[0].GetMeta().GetRev() != 1 {
		t.Fatalf("resolveRefs pinned rev 1 = %+v, want rev 1", gotPinned)
	}
	badPin := []*space_world.CatalogManifestRef{{
		CatalogSpaceId: "aperture",
		FollowLatest:   false,
		ManifestKey:    rev1Key,
		ManifestRef:    "mismatched-root-hash",
	}}
	if gotBad := resolver.resolveRefs(ctx, pluginReadinessPluginID, badPin, make(map[string]struct{})); len(gotBad) != 0 {
		t.Fatalf("resolveRefs mismatched manifest_ref = %+v, want empty refusal", gotBad)
	}

	// Verify an unmounted catalog Space returns empty so local manifest_keys fallback applies cleanly.
	unmountedAddr := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "offline-catalog"}
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision:           2,
		PluginCatalogSpace: []*device_policy.SpaceAddress{catalogAddr, unmountedAddr},
	}); err != nil {
		t.Fatalf("WriteFile add offline catalog: %v", err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("store.Reload offline catalog: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	unmountedRef := []*space_world.CatalogManifestRef{{CatalogSpaceId: "offline-catalog", FollowLatest: true}}
	if gotUnmounted := resolver.resolveRefs(ctx, pluginReadinessPluginID, unmountedRef, make(map[string]struct{})); len(gotUnmounted) != 0 {
		t.Fatalf("resolveRefs unmounted catalog = %+v, want empty fallback", gotUnmounted)
	}
}

// TestCatalogPolicyWakesLoopFromStart checks that the Space controller runs
// another reconcile pass after the catalog resolver reads its first
// DevicePolicy from the bus, and one more after the policy changes. The
// resolver reads the first policy while the controller starts, so the race
// detector fails this test if the resolver can wake the loop before the
// controller has built it.
func TestCatalogPolicyWakesLoopFromStart(t *testing.T) {
	// Bound the test and build the testbed.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Serve the policy store on the bus, as the daemon does.
	stateRoot := t.TempDir()
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	releaseStore, err := tb.Bus.AddController(ctx, device_policy.NewStoreController(store), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseStore()

	// Report each reconcile pass.
	passes := make(chan struct{})
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus, WithAccountPlugins(func() []string {
		select {
		case passes <- struct{}{}:
		case <-ctx.Done():
		}
		return nil
	})))
	waitPass := func(reason string) {
		t.Helper()
		select {
		case <-passes:
		case <-ctx.Done():
			t.Fatalf("no reconcile pass for %s", reason)
		}
	}

	// Start the controller. The World does not change, so the second pass can
	// only follow the wake for the first policy snapshot.
	_, _, spaceRef, err := StartControllerWithConfig(ctx, tb.Bus, &Config{
		SpaceId:       "space-test",
		VolumeId:      tb.EngineVolumeID,
		ObjectStoreId: tb.EngineObjectStoreID,
		EngineId:      tb.EngineID,
		SessionPeerId: tb.Volume.GetPeerID().String(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer spaceRef.Release()
	waitPass("the start of the loop")
	waitPass("the first policy snapshot")

	// Change the policy and expect one more pass.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision:           1,
		PluginCatalogSpace: []*device_policy.SpaceAddress{{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "aperture"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	waitPass("the policy change")
}
