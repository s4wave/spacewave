package plugin_host_scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	plugin_host_controller "github.com/s4wave/spacewave/bldr/plugin/host/controller"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
)

// scriptedPluginHost runs script as the plugin. The script reaches the host
// through the mux the scheduler built, as a plugin process does.
type scriptedPluginHost struct {
	testPluginHost
	// starts counts the executions.
	starts atomic.Int32
	// script runs one execution and returns its result.
	script func(ctx context.Context, hostRpcMux srpc.Mux, rpcInit bldr_plugin_host.PluginRpcInitCb) error
}

// ExecutePlugin runs the script.
func (h *scriptedPluginHost) ExecutePlugin(
	ctx context.Context,
	pluginID,
	instanceKey,
	executionKey,
	manifestRoot,
	entrypoint string,
	pluginDist *unixfs.FSHandle,
	pluginAssets *unixfs.FSHandle,
	hostRpcMux srpc.Mux,
	rpcInit bldr_plugin_host.PluginRpcInitCb,
) error {
	h.starts.Add(1)
	return h.script(ctx, hostRpcMux, rpcInit)
}

// registerOverRPC connects the plugin and completes its initial capability
// registration through the host's resource service.
func registerOverRPC(ctx context.Context, hostRpcMux srpc.Mux, rpcInit bldr_plugin_host.PluginRpcInitCb) error {
	// Publish the plugin's own RPC client.
	if err := rpcInit(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux())))); err != nil {
		return err
	}

	// Open the root resource the host serves the plugin.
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

	// Report the registration pass complete.
	_, err = sdk_plugin_host.NewSRPCPluginHostResourceServiceClient(rootClient).CompleteInitialCapabilityRegistration(
		ctx,
		&sdk_plugin_host.CompleteInitialCapabilityRegistrationRequest{},
	)
	return err
}

// newExecutionFixture builds a binding that runs a stored manifest on host
// through execPlugin, and returns the binding and the manifest's candidate.
func newExecutionFixture(t *testing.T, host *scriptedPluginHost) (*pluginInstance, *executePluginArgs) {
	// Open a testbed and mock World state.
	t.Helper()
	ctx, le := t.Context(), logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ocs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ocs.Release)
	mock, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	var ws world.WorldState = mock

	// Store the plugin's manifest.
	host.id = "js"
	distFS := memfs.New()
	if err := billy_util.WriteFile(distFS, "sample.js", []byte("export {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := bldr_manifest.NewManifest(
		bldr_manifest.NewManifestMeta("sample", bldr_manifest.BuildType_RELEASE, host.id, 1),
		"sample.js",
	)
	ref, err := world.AccessObject(ctx, ws.AccessWorldState, nil, func(bcs *block.Cursor) error {
		return bldr_manifest.CreateManifestWithBilly(ctx, bcs, manifest, distFS, nil, timestamppb.Now())
	})
	if err != nil {
		t.Fatal(err)
	}

	// Serve the host's root resource on the bus.
	hostRel, err := tb.Bus.AddController(ctx, plugin_host_controller.NewController(
		le, tb.Bus, controller.NewInfo("test/plugin-host", controller.MustParseVersion("0.0.1"), ""), host,
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hostRel)

	// Build the binding with the scheduler's own workers.
	c := &Controller{
		le:            le,
		bus:           tb.Bus,
		conf:          &Config{},
		worldStateCtr: ccontainer.NewCContainer(ws),
		hostVolumeCtr: ccontainer.NewCContainer(&hostVol{vol: tb.Volume, info: &volume.VolumeInfo{VolumeId: tb.Volume.GetID()}}),
	}
	_, instance := c.newPluginInstance(pluginReference{pluginID: "sample"})
	instance.executions.SetContext(ctx, true)
	t.Cleanup(instance.executions.ClearContext)
	t.Cleanup(func() { instance.clearExecution(nil) })
	return instance, &executePluginArgs{
		pluginHost:       host,
		rev:              1,
		manifestSnapshot: &bldr_manifest.ManifestSnapshot{ManifestRef: ref, Manifest: manifest},
	}
}

// TestExecPluginRejectsStartupMemoryLimit runs execPlugin with the mux the
// scheduler builds and checks that a plugin which reaches the memory limit
// while it starts is rejected with that cause and not started again.
func TestExecPluginRejectsStartupMemoryLimit(t *testing.T) {
	t.Parallel()
	host := &scriptedPluginHost{script: func(context.Context, srpc.Mux, bldr_plugin_host.PluginRpcInitCb) error {
		return failAtMemoryLimit(t.Context(), nil)
	}}
	instance, args := newExecutionFixture(t, host)

	// Select the manifest twice, as a restarted routine does.
	for range 2 {
		if err := instance.execSelectedPlugin(t.Context(), args); err != nil {
			t.Fatalf("selection returned retryable error: %v", err)
		}
	}
	if got := host.starts.Load(); got != 1 {
		t.Fatalf("started %d times, want 1", got)
	}
	if !instance.incompatibleManifest(args.manifestSnapshot.GetManifestRef()) {
		t.Fatal("the memory limit during startup did not reject the manifest")
	}

	// Report the cause to whoever waits for the plugin.
	state := instance.pluginLoadStateCtr.GetValue()
	var limitErr *bldr_plugin_host.MemoryLimitError
	if state.GetInitialCapabilityRegistrationState() != bldr_plugin.InitialCapabilityRegistrationFailed || !errors.As(state.GetStartupError(), &limitErr) {
		t.Fatalf("load state = %v, %v; want the memory limit", state.GetInitialCapabilityRegistrationState(), state.GetStartupError())
	}
}

// TestExecPluginRetriesMemoryLimitAfterStartup checks that a plugin which
// completed its registration over RPC and then reached the memory limit keeps
// its manifest and starts again.
func TestExecPluginRetriesMemoryLimitAfterStartup(t *testing.T) {
	t.Parallel()
	var instance *pluginInstance
	host := &scriptedPluginHost{script: func(ctx context.Context, hostRpcMux srpc.Mux, rpcInit bldr_plugin_host.PluginRpcInitCb) error {
		// Reach the limit once the binding shows the plugin running.
		if err := registerOverRPC(ctx, hostRpcMux, rpcInit); err != nil {
			return err
		}
		if _, err := instance.runningPluginCtr.WaitValue(ctx, nil); err != nil {
			return err
		}
		return failAtMemoryLimit(t.Context(), nil)
	}}
	instance, args := newExecutionFixture(t, host)

	// Require a retryable error and a new start on each attempt.
	for i := range int32(2) {
		if err := instance.execSelectedPlugin(t.Context(), args); err == nil {
			t.Fatal("the memory limit after startup ended the retries")
		}
		if got := host.starts.Load(); got != i+1 {
			t.Fatalf("started %d times, want %d", got, i+1)
		}
		if instance.incompatibleManifest(args.manifestSnapshot.GetManifestRef()) {
			t.Fatal("the memory limit after startup rejected the manifest")
		}
	}
}

// TestExecPluginPublishesFailureWithCause checks that a worker which fails
// during startup never publishes the failure without its cause, which a waiter
// would report as an unexplained exit.
func TestExecPluginPublishesFailureWithCause(t *testing.T) {
	t.Parallel()
	refused := errors.New("connection refused")
	for _, tc := range []struct {
		// name names the case.
		name string
		// result is what the host returns.
		result error
		// rejects is whether the failure rejects the manifest.
		rejects bool
	}{
		{"memory limit", failAtMemoryLimit(t.Context(), nil), true},
		{"protocol mismatch", bldr_plugin_host.NewStartupProtocolError("host-a", "plugin-b", errors.New("proto: wrong wireType")), true},
		{"other error", refused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := &scriptedPluginHost{script: func(context.Context, srpc.Mux, bldr_plugin_host.PluginRpcInitCb) error { return tc.result }}
			instance, args := newExecutionFixture(t, host)

			// Record every state one worker publishes.
			_, worker := instance.newExecution(executionReference{args: args})
			var mtx sync.Mutex
			var failures []error
			worker.onLoadState = func(state bldr_plugin.PluginLoadState) {
				mtx.Lock()
				defer mtx.Unlock()
				if state.GetInitialCapabilityRegistrationState() == bldr_plugin.InitialCapabilityRegistrationFailed {
					failures = append(failures, state.GetStartupError())
				}
			}
			if err := worker.execPlugin(t.Context(), args); !errors.Is(err, tc.result) {
				t.Fatalf("execPlugin = %v, want %v", err, tc.result)
			}

			// Require one failure, which carries the host's result.
			mtx.Lock()
			defer mtx.Unlock()
			if len(failures) != 1 || !errors.Is(failures[0], tc.result) {
				t.Fatalf("published failures %v, want only %v", failures, tc.result)
			}
			if startupRejectsManifest(failures[0]) != tc.rejects {
				t.Fatalf("rejects manifest = %t for %v", !tc.rejects, failures[0])
			}
		})
	}
}
