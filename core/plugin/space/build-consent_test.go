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
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	s4wave_plugin_approval "github.com/s4wave/spacewave/sdk/plugin/approval"
)

// TestPinnedSpaceBuildAsksOncePerBuild checks the member consent contract for
// a build pinned in a Space from outside the release, such as one built in a
// developer Space: the build does not load until this device's person allows
// its manifest root, it loads again later from the same decision without a
// second one, and pinning a new build of the plugin waits for a decision on
// the new root while the allowed build keeps running.
func TestPinnedSpaceBuildAsksOncePerBuild(t *testing.T) {
	// Start a hosted Space and pin its first build, which nobody allowed.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	h := startHostedSpace(ctx, t)
	first := h.storePinnedBuild(ctx, t, 1)
	firstKeys := artifactKeys([]*bldr_manifest.ManifestRef{first})
	h.pinBuild(ctx, t, first)

	// The unallowed build waits: its root was asked about and never starts.
	h.waitRefused(ctx, t, first)
	h.loads.wait(ctx, t, []string{"absent"})
	if starts := h.loads.getStartsOf(pluginReadinessPluginID, firstKeys); starts != 0 {
		t.Fatalf("unallowed pinned build started %d times", starts)
	}

	// Allowing the root loads the pinned build.
	h.setApproval(ctx, t, first, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED)
	h.loads.waitStarts(ctx, t, pluginReadinessPluginID, firstKeys, 1)
	h.loads.wait(ctx, t, []string{"absent", pluginReadinessPluginID})

	// Unlisting and pinning the same build again loads it from the stored
	// decision, without a second one.
	h.unlist(ctx, t)
	h.loads.wait(ctx, t, []string{"absent"})
	h.pinBuild(ctx, t, first)
	h.loads.waitStarts(ctx, t, pluginReadinessPluginID, firstKeys, 2)
	if n := h.countApprovals(ctx, t); n != 1 {
		t.Fatalf("approval records after reloading the same build = %d, want 1", n)
	}

	// Pinning a new build asks about its root and does not start it, while
	// the allowed build keeps running.
	second := h.storePinnedBuild(ctx, t, 2)
	secondKeys := artifactKeys([]*bldr_manifest.ManifestRef{second})
	if manifestRoot(second) == manifestRoot(first) {
		t.Fatal("the new build has the same manifest root")
	}
	h.pinBuild(ctx, t, second)
	h.waitRefused(ctx, t, second)
	h.loads.waitManifests(ctx, t, pluginReadinessPluginID, firstKeys)
	if starts := h.loads.getStartsOf(pluginReadinessPluginID, secondKeys); starts != 0 {
		t.Fatalf("unallowed new build started %d times", starts)
	}

	// Allowing the new root replaces the running build with it.
	h.setApproval(ctx, t, second, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED)
	h.loads.waitStarts(ctx, t, pluginReadinessPluginID, secondKeys, 1)
	h.loads.waitManifests(ctx, t, pluginReadinessPluginID, secondKeys)
	if n := h.countApprovals(ctx, t); n != 2 {
		t.Fatalf("approval records after the new build = %d, want 2", n)
	}
}

// TestPinnedReleaseBuildRunsWithoutApproval checks that a build pinned in a
// Space whose root the release trusts loads at once, with no decision from
// this device's person and none recorded.
func TestPinnedReleaseBuildRunsWithoutApproval(t *testing.T) {
	// Start a hosted Space holding a build of the plugin.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	h := startHostedSpace(ctx, t)
	release := h.storePinnedBuild(ctx, t, 1)

	// Trust the build's root on the host, as a verified release signature or
	// the binary's own roots do.
	trusted := bldr_manifest_trust.NewSet()
	trusted.Add(bldr_manifest_trust.Root{PluginID: pluginReadinessPluginID, ManifestRoot: manifestRoot(release)})
	releaseTrust, err := h.tb.Bus.AddController(ctx, bldr_manifest_trust.NewController(trusted), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseTrust()

	// Pinning the release build loads it without any approval record.
	h.pinBuild(ctx, t, release)
	h.loads.waitStarts(ctx, t, pluginReadinessPluginID, artifactKeys([]*bldr_manifest.ManifestRef{release}), 1)
	h.loads.wait(ctx, t, []string{"absent", pluginReadinessPluginID})
	if n := h.countApprovals(ctx, t); n != 0 {
		t.Fatalf("approval records for a release build = %d, want 0", n)
	}
}

// storePinnedBuild stores a readiness build at its artifact key, which a
// Space installation pins.
func (h *hostedSpace) storePinnedBuild(ctx context.Context, t *testing.T, rev uint64) *bldr_manifest.ManifestRef {
	// Write the build and store it under its artifact key.
	t.Helper()
	ref := createReadinessManifestRev(t, ctx, h.tb, rev)
	key := bldr_manifest.NewManifestArtifactKey(ref.GetManifestRef())
	if err := bldr_manifest_world.ExStoreManifestOp(
		ctx, h.tb.WorldState, h.tb.Volume.GetPeerID(), key, []string{hostedManifestStore}, ref,
	); err != nil {
		t.Fatal(err)
	}
	return ref
}

// pinBuild lists the readiness plugin and pins its installation to ref.
func (h *hostedSpace) pinBuild(ctx context.Context, t *testing.T, ref *bldr_manifest.ManifestRef) {
	t.Helper()
	h.setSettings(ctx, t, &space_world.SpaceSettings{
		PluginIds: []string{"absent", pluginReadinessPluginID},
		PluginInstallations: map[string]*space_world.SpacePluginInstallation{
			pluginReadinessPluginID: {ManifestKeys: []string{bldr_manifest.NewManifestArtifactKey(ref.GetManifestRef())}},
		},
	})
}

// unlist removes the readiness plugin and its installation from the Space.
func (h *hostedSpace) unlist(ctx context.Context, t *testing.T) {
	t.Helper()
	h.setSettings(ctx, t, &space_world.SpaceSettings{PluginIds: []string{"absent"}})
}

// setSettings replaces the Space settings.
func (h *hostedSpace) setSettings(ctx context.Context, t *testing.T, settings *space_world.SpaceSettings) {
	t.Helper()
	if _, _, err := space_world_ops.SetSpaceSettings(
		ctx,
		h.tb.WorldState,
		"",
		space_world_ops.DefaultSpaceSettingsObjectKey,
		settings,
		true,
		time.Now(),
	); err != nil {
		t.Fatal(err)
	}
}

// waitRefused waits until the Space asked admission for ref's root and the
// device's approvals answered that the root is not admitted.
func (h *hostedSpace) waitRefused(ctx context.Context, t *testing.T, ref *bldr_manifest.ManifestRef) {
	// Wait for the Space's admission gate to ask about the root.
	t.Helper()
	root := manifestRoot(ref)
	for {
		var asked bool
		var ch <-chan struct{}
		h.loads.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			_, asked = h.loads.asked[rootKey(pluginReadinessPluginID, root)]
			ch = getWaitCh()
		})
		if asked {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("admission for root %s was never asked", root)
		case <-ch:
		}
	}

	// Read the answer once the approvals settle: no value is a refusal.
	peerID := h.tb.Volume.GetPeerID().String()
	_, _, valsRef, err := bus.ExecWaitValue[bldr_plugin.AdmitPluginRootValue](
		ctx, h.tb.Bus, bldr_plugin.NewAdmitPluginRoot(peerID, pluginReadinessPluginID, root), bus.ReturnIfIdle(true), nil, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if valsRef != nil {
		valsRef.Release()
		t.Fatalf("root %s admitted without a decision", root)
	}
}

// countApprovals returns how many decisions the session peer recorded.
func (h *hostedSpace) countApprovals(ctx context.Context, t *testing.T) int {
	t.Helper()
	var n int
	if err := h.approvals.Scan(ctx, h.tb.Volume.GetPeerID().String(), func(*s4wave_plugin_approval.PluginApproval) error {
		n++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestUnpinnedPluginFallsBackToApprovedBuild checks that a hosted Space that
// starts loading an unpinned plugin while its latest build waits for approval
// loads the approved build before it, and the latest once it is approved.
func TestUnpinnedPluginFallsBackToApprovedBuild(t *testing.T) {
	// Store two builds of a plugin the Space does not load yet, and approve
	// only the older one.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	h := startHostedSpaceWith(ctx, t, []string{"absent"}, true)
	approved := h.storePinnedBuild(ctx, t, 1)
	latest := h.storePinnedBuild(ctx, t, 2)
	h.setApproval(ctx, t, approved, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED)

	// List it without a pin, as a cold start finds it. The Space loads the
	// approved build and reports that the latest waits.
	h.setSettings(ctx, t, &space_world.SpaceSettings{PluginIds: []string{"absent", pluginReadinessPluginID}})
	for {
		installs, changed := h.space.GetUnadmittedInstallsAndWaitCh()
		if inst := installs[pluginReadinessPluginID]; inst != nil && inst.hasAdmitted {
			if len(inst.Manifests) != 1 || manifestRoot(inst.Manifests[0]) != manifestRoot(latest) {
				t.Fatalf("builds waiting for approval = %v, want the latest", inst.Manifests)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the Space never ran a fallback for the waiting build")
		case <-changed:
		}
	}
	h.loads.waitManifests(ctx, t, pluginReadinessPluginID, artifactKeys([]*bldr_manifest.ManifestRef{approved}))
	latestKeys := artifactKeys([]*bldr_manifest.ManifestRef{latest})
	if starts := h.loads.getStartsOf(pluginReadinessPluginID, latestKeys); starts != 0 {
		t.Fatalf("unapproved build started %d times", starts)
	}

	// Approving the latest offers both, the latest first.
	h.setApproval(ctx, t, latest, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED)
	h.loads.waitManifests(ctx, t, pluginReadinessPluginID, artifactKeys([]*bldr_manifest.ManifestRef{latest, approved}))
}
