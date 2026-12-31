package plugin_space

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_trust "github.com/s4wave/spacewave/bldr/manifest/trust"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	plugin_approval "github.com/s4wave/spacewave/core/plugin/approval"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	s4wave_plugin_approval "github.com/s4wave/spacewave/sdk/plugin/approval"
	"github.com/s4wave/spacewave/testbed"
)

// TestAutoApprovePluginsDefaultFalseAndToggle verifies that auto_approve_plugins
// defaults to false (leaving behavior unchanged), admits pending and future
// builds once toggled to true for that Space, preserves explicit DECLINED
// decisions, and writes no approval record for trusted release builds.
func TestAutoApprovePluginsDefaultFalseAndToggle(t *testing.T) {
	// Set up a hosted Space using an engine-formatted SpaceId and a bus-served PolicyStore.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	if _, _, err := space_world_ops.SetSpaceSettings(
		ctx,
		tb.WorldState,
		"",
		space_world_ops.DefaultSpaceSettingsObjectKey,
		&space_world.SpaceSettings{PluginIds: []string{"absent", pluginReadinessPluginID}},
		true,
		time.Now(),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := bldr_manifest_world.CreateManifestStore(ctx, tb.WorldState, hostedManifestStore); err != nil {
		t.Fatal(err)
	}

	// Register the Device PolicyStore, Approvals controller, and load recorder.
	stateRoot := t.TempDir()
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	releasePolicy, err := tb.Bus.AddController(ctx, device_policy.NewStoreController(store), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePolicy)
	approvals := plugin_approval.NewApprovals(tb.Bus, tb.EngineVolumeID, "test-plugin-approvals")
	releaseApprovals, err := tb.Bus.AddController(ctx, plugin_approval.NewController(tb.Logger, approvals), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseApprovals)
	loads := newLoadRecorder()
	loads.admit = tb.Bus
	releaseLoads, err := tb.Bus.AddController(ctx, loads, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseLoads)

	// Start the Space controller with a production-style Space engine ID.
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus, WithLoadTarget(tb.Bus)))
	spaceCtrl, _, spaceRef, err := StartControllerWithConfig(ctx, tb.Bus, &Config{
		SpaceId:       "space/spacewave/acct-1/space-trusted",
		VolumeId:      tb.EngineVolumeID,
		ObjectStoreId: tb.EngineObjectStoreID,
		EngineId:      tb.EngineID,
		SessionPeerId: tb.Volume.GetPeerID().String(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(spaceRef.Release)
	h := &hostedSpace{tb: tb, space: spaceCtrl, approvals: approvals, loads: loads}

	// With auto_approve_plugins disabled (default), pinning rev 1 refuses it.
	first := h.storePinnedBuild(ctx, t, 1)
	firstKeys := artifactKeys([]*bldr_manifest.ManifestRef{first})
	h.pinBuild(ctx, t, first)
	h.waitRefused(ctx, t, first)
	h.loads.wait(ctx, t, []string{"absent"})
	if starts := h.loads.getStartsOf(pluginReadinessPluginID, firstKeys); starts != 0 {
		t.Fatalf("unallowed build started %d times with default policy", starts)
	}
	if n := h.countApprovals(ctx, t); n != 0 {
		t.Fatalf("approval records with default policy = %d, want 0", n)
	}

	// Toggling auto_approve_plugins to true admits the pending build without manual approval.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision: 1,
		LaunchApproval: []*device_policy.LaunchApproval{
			{SpaceId: "space-trusted", AutoApprovePlugins: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	h.loads.waitStarts(ctx, t, pluginReadinessPluginID, firstKeys, 1)
	h.loads.wait(ctx, t, []string{"absent", pluginReadinessPluginID})
	if n := h.countApprovals(ctx, t); n != 1 {
		t.Fatalf("approval records after toggling auto-approve = %d, want 1", n)
	}

	// Pinning rev 2 auto-approves and starts it without manual intervention.
	second := h.storePinnedBuild(ctx, t, 2)
	secondKeys := artifactKeys([]*bldr_manifest.ManifestRef{second})
	h.pinBuild(ctx, t, second)
	h.loads.waitStarts(ctx, t, pluginReadinessPluginID, secondKeys, 1)
	h.loads.waitManifests(ctx, t, pluginReadinessPluginID, secondKeys)
	if n := h.countApprovals(ctx, t); n != 2 {
		t.Fatalf("approval records after rev 2 = %d, want 2", n)
	}

	// An explicit DECLINED decision is preserved and never overwritten by auto-approve.
	third := h.storePinnedBuild(ctx, t, 3)
	thirdKeys := artifactKeys([]*bldr_manifest.ManifestRef{third})
	h.setApproval(ctx, t, third, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_DECLINED)
	h.pinBuild(ctx, t, third)
	h.waitRefused(ctx, t, third)
	h.loads.waitManifests(ctx, t, pluginReadinessPluginID, secondKeys)
	if starts := h.loads.getStartsOf(pluginReadinessPluginID, thirdKeys); starts != 0 {
		t.Fatalf("explicitly declined rev 3 started %d times", starts)
	}

	// A trusted release root runs without writing an extra approval record.
	fourth := h.storePinnedBuild(ctx, t, 4)
	fourthKeys := artifactKeys([]*bldr_manifest.ManifestRef{fourth})
	trusted := bldr_manifest_trust.NewSet()
	trusted.Add(bldr_manifest_trust.Root{PluginID: pluginReadinessPluginID, ManifestRoot: manifestRoot(fourth)})
	releaseTrust, err := tb.Bus.AddController(ctx, bldr_manifest_trust.NewController(trusted), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseTrust)
	h.pinBuild(ctx, t, fourth)
	h.loads.waitStarts(ctx, t, pluginReadinessPluginID, fourthKeys, 1)
	if n := h.countApprovals(ctx, t); n != 3 {
		t.Fatalf("approval records after trusted release build = %d, want 3", n)
	}
}

// TestAutoApprovePluginsScopedToOptedInSpace verifies that opting one Space
// into auto_approve_plugins admits builds only for that Space and does not
// auto-approve builds published in another Space on the same Device.
func TestAutoApprovePluginsScopedToOptedInSpace(t *testing.T) {
	// Start two independent Spaces sharing one parent Device PolicyStore and Approvals owner.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	trustedTB, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(trustedTB.Release)
	otherTB, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(otherTB.Release)

	// Configure DevicePolicy opting only space-trusted into auto_approve_plugins.
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision: 1,
		LaunchApproval: []*device_policy.LaunchApproval{
			{SpaceId: "space-trusted", AutoApprovePlugins: true},
			{SpaceId: "space-other", HostExecution: true, AutoApprovePlugins: false},
		},
	}); err != nil {
		t.Fatal(err)
	}
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	releasePolicy, err := trustedTB.Bus.AddController(ctx, device_policy.NewStoreController(store), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePolicy)

	// Serve one shared Approvals store on the parent bus for the shared session peer.
	peerID := trustedTB.Volume.GetPeerID().String()
	approvals := plugin_approval.NewApprovals(trustedTB.Bus, trustedTB.EngineVolumeID, "test-plugin-approvals")
	releaseApprovals, err := trustedTB.Bus.AddController(ctx, plugin_approval.NewController(trustedTB.Logger, approvals), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseApprovals)
	releaseOtherApprovals, err := otherTB.Bus.AddController(ctx, plugin_approval.NewController(otherTB.Logger, approvals), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOtherApprovals)

	// Initialize manifest stores and controllers for both Spaces.
	startSpace := func(tb *testbed.Testbed, spaceID string) (*hostedSpace, *loadRecorder) {
		t.Helper()
		if _, _, err := space_world_ops.SetSpaceSettings(
			ctx,
			tb.WorldState,
			"",
			space_world_ops.DefaultSpaceSettingsObjectKey,
			&space_world.SpaceSettings{PluginIds: []string{"absent"}},
			true,
			time.Now(),
		); err != nil {
			t.Fatal(err)
		}
		if _, err := bldr_manifest_world.CreateManifestStore(ctx, tb.WorldState, hostedManifestStore); err != nil {
			t.Fatal(err)
		}
		loads := newLoadRecorder()
		loads.admit = trustedTB.Bus
		releaseLoads, err := tb.Bus.AddController(ctx, loads, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(releaseLoads)
		tb.StaticResolver.AddFactory(NewFactory(
			tb.Bus,
			WithManifestSource(trustedTB.Bus),
			WithLoadTarget(tb.Bus),
		))
		ctrl, _, ref, err := StartControllerWithConfig(ctx, tb.Bus, &Config{
			SpaceId:       spaceID,
			VolumeId:      tb.EngineVolumeID,
			ObjectStoreId: tb.EngineObjectStoreID,
			EngineId:      tb.EngineID,
			SessionPeerId: peerID,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ref.Release)
		return &hostedSpace{tb: tb, space: ctrl, approvals: approvals, loads: loads}, loads
	}
	trustedSpace, trustedLoads := startSpace(trustedTB, "space/spacewave/acct-1/space-trusted")
	otherSpace, otherLoads := startSpace(otherTB, "space/spacewave/acct-1/space-other")

	// Pin distinct builds in each Space: rev 1 in space-trusted, rev 2 in space-other.
	trustedRef := trustedSpace.storePinnedBuild(ctx, t, 1)
	otherRef := otherSpace.storePinnedBuild(ctx, t, 2)
	if manifestRoot(trustedRef) == manifestRoot(otherRef) {
		t.Fatal("distinct Space builds unexpectedly shared a manifest root")
	}
	trustedSpace.pinBuild(ctx, t, trustedRef)
	otherSpace.pinBuild(ctx, t, otherRef)

	// space-trusted auto-approves and starts; space-other stays refused.
	trustedLoads.waitStarts(ctx, t, pluginReadinessPluginID, artifactKeys([]*bldr_manifest.ManifestRef{trustedRef}), 1)
	otherSpace.waitRefused(ctx, t, otherRef)
	otherLoads.wait(ctx, t, []string{"absent"})
	if starts := otherLoads.getStartsOf(pluginReadinessPluginID, artifactKeys([]*bldr_manifest.ManifestRef{otherRef})); starts != 0 {
		t.Fatalf("non-opted-in space started %d times, want 0", starts)
	}
	if admitted, err := approvals.Admits(ctx, peerID, pluginReadinessPluginID, manifestRoot(otherRef)); err != nil || admitted {
		t.Fatalf("non-opted-in root admitted = (%v, %v), want (false, nil)", admitted, err)
	}
}

// TestAutoApprovePluginsUnpinnedFetchManifestToggle verifies that an unpinned
// plugin resolved through FetchManifest in a non-hosted Space is refused while
// auto_approve_plugins is false, admitted immediately once toggled to true, and
// auto-approved on subsequent revisions.
func TestAutoApprovePluginsUnpinnedFetchManifestToggle(t *testing.T) {
	// Start a non-hosted Space with PolicyStore and Approvals on its bus.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	if _, _, err := space_world_ops.SetSpaceSettings(
		ctx,
		tb.WorldState,
		"",
		space_world_ops.DefaultSpaceSettingsObjectKey,
		&space_world.SpaceSettings{PluginIds: []string{pluginReadinessPluginID}},
		true,
		time.Now(),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := bldr_manifest_world.CreateManifestStore(ctx, tb.WorldState, hostedManifestStore); err != nil {
		t.Fatal(err)
	}

	// Register PolicyStore, Approvals, and the non-hosted Space controller.
	stateRoot := t.TempDir()
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	releasePolicy, err := tb.Bus.AddController(ctx, device_policy.NewStoreController(store), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePolicy)
	approvals := plugin_approval.NewApprovals(tb.Bus, tb.EngineVolumeID, "test-plugin-approvals")
	releaseApprovals, err := tb.Bus.AddController(ctx, plugin_approval.NewController(tb.Logger, approvals), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseApprovals)
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus))
	peerID := tb.Volume.GetPeerID().String()
	_, _, spaceRef, err := StartControllerWithConfig(ctx, tb.Bus, &Config{
		SpaceId:       "space/spacewave/acct-1/space-unpinned",
		VolumeId:      tb.EngineVolumeID,
		ObjectStoreId: tb.EngineObjectStoreID,
		EngineId:      tb.EngineID,
		SessionPeerId: peerID,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(spaceRef.Release)

	// Store an unpinned rev 1 build and watch FetchManifest as the scheduler does.
	rev1 := createReadinessManifestRev(t, ctx, tb, 1)
	if err := bldr_manifest_world.ExStoreManifestOp(
		ctx, tb.WorldState, tb.Volume.GetPeerID(), "test/manifests/rev1", []string{hostedManifestStore}, rev1,
	); err != nil {
		t.Fatal(err)
	}
	emittedRev := make(chan uint64, 8)
	_, releaseFetch, err := bus.ExecCollectValuesWatch[*bldr_manifest.FetchManifestValue](
		ctx,
		tb.Bus,
		bldr_manifest.NewFetchManifest(pluginReadinessPluginID, nil, []string{pluginReadinessPlatformID}, 0),
		false,
		func(_ []error, vals []*bldr_manifest.FetchManifestValue) error {
			for _, val := range vals {
				for _, ref := range val.GetManifestRefs() {
					select {
					case emittedRev <- ref.GetMeta().GetRev():
					default:
					}
				}
			}
			return nil
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseFetch)

	// Wait for rev 1 to resolve and verify AdmitPluginRoot refuses it while auto-approve is off.
	for {
		select {
		case rev := <-emittedRev:
			if rev == 1 {
				goto rev1Resolved
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for unpinned rev 1 FetchManifest")
		}
	}
rev1Resolved:
	if _, _, ref, err := bus.ExecWaitValue[bldr_plugin.AdmitPluginRootValue](
		ctx, tb.Bus, bldr_plugin.NewAdmitPluginRoot(peerID, pluginReadinessPluginID, manifestRoot(rev1)), bus.ReturnIfIdle(true), nil, nil,
	); err != nil || ref != nil {
		if ref != nil {
			ref.Release()
		}
		t.Fatalf("rev 1 admitted before auto-approve toggle: ref=%v err=%v", ref, err)
	}

	// Enable auto_approve_plugins and verify rev 1 is admitted via AdmitPluginRoot.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision: 1,
		LaunchApproval: []*device_policy.LaunchApproval{
			{SpaceId: "space-unpinned", AutoApprovePlugins: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, err := bldr_plugin.WaitPluginRootAdmitted(ctx, tb.Bus, peerID, pluginReadinessPluginID, manifestRoot(rev1)); err != nil {
		t.Fatalf("rev 1 not admitted after enabling auto-approve: %v", err)
	}

	// Publish rev 2 and verify it is auto-approved automatically.
	rev2 := createReadinessManifestRev(t, ctx, tb, 2)
	if err := bldr_manifest_world.ExStoreManifestOp(
		ctx, tb.WorldState, tb.Volume.GetPeerID(), "test/manifests/rev2", []string{hostedManifestStore}, rev2,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := bldr_plugin.WaitPluginRootAdmitted(ctx, tb.Bus, peerID, pluginReadinessPluginID, manifestRoot(rev2)); err != nil {
		t.Fatalf("rev 2 not auto-approved: %v", err)
	}
}
