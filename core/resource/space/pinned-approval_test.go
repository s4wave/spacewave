package resource_space

import (
	"context"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	plugin_host_controller "github.com/s4wave/spacewave/bldr/plugin/host/controller"
	plugin_host_mock "github.com/s4wave/spacewave/bldr/plugin/host/mock"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
	plugin_approval "github.com/s4wave/spacewave/core/plugin/approval"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	s4wave_plugin_approval "github.com/s4wave/spacewave/sdk/plugin/approval"
)

// registeringContinuityHost reports start/stop events and completes initial
// capability registration over the host resource service so the scheduler
// settles each started build.
type registeringContinuityHost struct {
	*plugin_host_mock.Host
	// name identifies the host in events.
	name string
	// events receives execution lifecycle events.
	events chan<- string
}

// ExecutePlugin reports start, completes initial capability registration, and
// runs until ctx ends.
func (h *registeringContinuityHost) ExecutePlugin(
	ctx context.Context,
	_, _, _, _, _ string,
	_, _ *unixfs.FSHandle,
	hostRpcMux srpc.Mux,
	rpcInit plugin_host.PluginRpcInitCb,
) error {
	// Publish the plugin RPC client and complete initial capability registration.
	h.events <- h.name + ":start"
	if err := rpcInit(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux())))); err != nil {
		return err
	}
	hostClient := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(hostRpcMux)))
	resources, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(hostClient))
	if err != nil {
		return err
	}
	defer resources.Release()
	root := resources.AccessRootResource()
	defer root.Release()
	rootClient, err := root.GetClient()
	if err != nil {
		return err
	}
	if _, err := sdk_plugin_host.NewSRPCPluginHostResourceServiceClient(rootClient).CompleteInitialCapabilityRegistration(
		ctx,
		&sdk_plugin_host.CompleteInitialCapabilityRegistrationRequest{},
	); err != nil {
		return err
	}

	// Run until the scheduler stops this execution.
	<-ctx.Done()
	h.events <- h.name + ":stop"
	return context.Canceled
}

// _ is a type assertion.
var _ plugin_host.PluginHost = (*registeringContinuityHost)(nil)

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

// TestPinnedMixedBuildShowsWaitWhileFallbackRuns pins a new unapproved build
// ahead of an older approved build. The approved fallback must start, settle,
// and keep running while WatchState reports the new build awaiting approval,
// and approving the new build must clear the wait and start it.
func TestPinnedMixedBuildShowsWaitWhileFallbackRuns(t *testing.T) {
	// Run a Space with a host that completes initial capability registration.
	f := newContinuityFixture(t)
	host := &registeringContinuityHost{
		Host:   plugin_host_mock.NewHost(continuityPlatform),
		name:   "a1",
		events: f.events,
	}
	releaseHost, err := f.tb.Bus.AddController(f.ctx, plugin_host_controller.NewController(
		f.tb.Logger,
		f.tb.Bus,
		controller.NewInfo("test/registering-host/a1", controller.MustParseVersion("0.0.1"), ""),
		host,
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseHost()
	approvals := plugin_approval.NewApprovals(f.tb.Bus, f.tb.EngineVolumeID, "pinned-mixed-approvals")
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

	// Pin a foreign build and an unapproved rev 2 ahead of an approved rev 1.
	foreignKey, _ := f.store(t, "desktop/darwin/arm64", 3)
	newKey, newRef := f.store(t, continuityPlatform, 2)
	oldKey, oldRef := f.store(t, continuityPlatform, 1)
	decide(oldRef, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED)
	f.pin(t, foreignKey, newKey, oldKey)

	// Watch Space contents while the approved fallback starts and settles.
	mount := f.mount(t)
	stream, stop := startSpaceRuntimeWatch(t, f.ctx, mount)
	defer stop()
	f.next(t, "a1:start")

	// The plugin reports loaded on rev 1 while rev 2 awaits approval.
	for {
		state := recvSpaceRuntimeWatchState(t, stream)
		if len(state.GetPlugins()) == 1 {
			p := state.GetPlugins()[0]
			wait := p.GetSwap().GetAwaitingApproval()
			if p.GetLoaded() && p.GetRunningManifestRev() == 1 &&
				wait.GetCandidateManifestRef() == newRef.MarshalB58() &&
				wait.GetCandidateManifestRev() == 2 && wait.GetPeerId() == peerID {
				break
			}
		}
		if f.ctx.Err() != nil {
			t.Fatal("mixed pinned plugin never showed rev 2 awaiting approval while rev 1 ran")
		}
	}

	// WatchAwaitingApproval ignores the mixed plugin because rev 1 can run.
	watchCtx, stopWatch := context.WithCancel(f.ctx)
	seen := make(chan []string, 4)
	watchDone := make(chan error, 1)
	gen := waitSpaceRuntimeGeneration(t, mount.runtime, nil)
	go func() {
		watchDone <- gen.WatchAwaitingApproval(watchCtx, []string{spaceRuntimeManifestID}, func(ids []string) { seen <- ids })
	}()
	select {
	case ids := <-seen:
		if len(ids) != 0 {
			t.Fatalf("WatchAwaitingApproval reported %v while rev 1 runs, want empty", ids)
		}
	case <-f.ctx.Done():
		t.Fatal("WatchAwaitingApproval never reported initial state")
	}
	stopWatch()
	<-watchDone

	// Approving rev 2 replaces rev 1 and clears the approval wait.
	decide(newRef, s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED)
	f.moved(t, "a1", "a1")
	for {
		state := recvSpaceRuntimeWatchState(t, stream)
		if len(state.GetPlugins()) == 1 {
			p := state.GetPlugins()[0]
			if p.GetRunningManifestRev() == 2 && p.GetSwap().GetAwaitingApproval() == nil {
				return
			}
		}
		if f.ctx.Err() != nil {
			t.Fatal("approving rev 2 never cleared awaiting approval")
		}
	}
}
