package resource_space

import (
	"context"
	"testing"

	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_approval "github.com/s4wave/spacewave/core/plugin/approval"
	"github.com/s4wave/spacewave/db/bucket"
	s4wave_plugin_approval "github.com/s4wave/spacewave/sdk/plugin/approval"
)

// TestPinnedPluginAsksForApproval pins a plugin to builds that this device has
// not approved. The Space must show the first build that runs here as waiting
// for approval and start the plugin only after the approval. When the approval
// is withdrawn, the plugin must stop and show as waiting again.
func TestPinnedPluginAsksForApproval(t *testing.T) {
	// Run a Space that starts a plugin only when this device approved the
	// build.
	f := newContinuityFixture(t)
	f.addHost(t, "a1", continuityPlatform)
	approvals := plugin_approval.NewApprovals(f.tb.Bus, f.tb.EngineVolumeID, "pinned-plugin-approvals")
	addSpaceRuntimeController(t, f.tb.Bus, plugin_approval.NewController(f.tb.Logger, approvals))
	peerID := f.tb.Volume.GetPeerID().String()
	decide := func(ref *bucket.ObjectRef, state s4wave_plugin_approval.PluginApprovalState) {
		t.Helper()
		if err := approvals.Set(f.ctx, peerID, &s4wave_plugin_approval.PluginApproval{
			PluginId:     spaceRuntimeManifestID,
			ManifestRoot: ref.GetRootRef().GetHash().MarshalString(),
			State:        state,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Pin a build for another platform ahead of two for this one.
	foreignKey, _ := f.store(t, "desktop/darwin/arm64", 3)
	newKey, newRef := f.store(t, continuityPlatform, 2)
	oldKey, _ := f.store(t, continuityPlatform, 1)
	f.pin(t, foreignKey, newKey, oldKey)

	// Watch the plugin's status, which the approvals command also reads.
	mount := f.mount(t)
	gen := waitSpaceRuntimeGeneration(t, mount.runtime, nil)
	stream, stop := startSpaceRuntimeWatch(t, f.ctx, mount)
	defer stop()
	waitSwap := func(what string, match func(*bldr_plugin.PluginSwap) bool) {
		t.Helper()
		for {
			state := recvSpaceRuntimeWatchState(t, stream)
			if len(state.GetPlugins()) == 1 && match(state.GetPlugins()[0].GetSwap()) {
				return
			}
			if f.ctx.Err() != nil {
				t.Fatalf("plugin never reached: %s", what)
			}
		}
	}
	awaiting := func(swap *bldr_plugin.PluginSwap) bool {
		st := swap.GetAwaitingApproval()
		return st.GetCandidateManifestRef() == newRef.MarshalB58() &&
			st.GetCandidateManifestRev() == 2 && st.GetPeerId() == peerID
	}

	// The build this device can run waits for approval, and the plugin stays
	// stopped.
	waitSwap("awaiting approval", awaiting)
	f.quiet(t, "undecided pinned plugin")

	// WatchAwaitingApproval reports the plugin too.
	watchCtx, stopWatch := context.WithCancel(f.ctx)
	waiting := make(chan []string, 16)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- gen.WatchAwaitingApproval(watchCtx, []string{spaceRuntimeManifestID}, func(ids []string) {
			waiting <- ids
		})
	}()
	select {
	case ids := <-waiting:
		if len(ids) != 1 || ids[0] != spaceRuntimeManifestID {
			t.Fatalf("plugins awaiting approval = %v", ids)
		}
	case <-f.ctx.Done():
		t.Fatal("the awaiting-approval watch reported nothing")
	}
	stopWatch()
	<-watchDone

	// Approving that build starts it, and the plugin no longer shows as
	// waiting.
	decide(newRef, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED)
	f.next(t, "a1:start")
	waitSwap("not awaiting approval", func(swap *bldr_plugin.PluginSwap) bool {
		return swap.GetAwaitingApproval() == nil
	})

	// Withdrawing the approval stops the build. The older build must not start.
	decide(newRef, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_DECLINED)
	f.next(t, "a1:stop")
	waitSwap("awaiting approval again", awaiting)
	f.quiet(t, "declined pinned plugin")
}
