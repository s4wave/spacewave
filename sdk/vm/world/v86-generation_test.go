package s4wave_vm_world

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/block"
	unixfs_v86fs "github.com/s4wave/spacewave/db/unixfs/v86fs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_process "github.com/s4wave/spacewave/sdk/process"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	"github.com/sirupsen/logrus"
)

// idlePlugin is a running plugin that serves nothing.
type idlePlugin struct{}

// GetRpcClient returns no client.
func (idlePlugin) GetRpcClient() srpc.Client { return nil }

// idlePluginHost answers every LoadPlugin directive with an idle plugin.
type idlePluginHost struct{}

// GetControllerInfo returns the controller info.
func (idlePluginHost) GetControllerInfo() *controller.Info {
	return controller.NewInfo("sdk/vm/world/test/idle-plugin-host", controller.MustParseVersion("0.0.1"), "idle plugin host")
}

// Execute returns at once because the host only resolves directives.
func (idlePluginHost) Execute(context.Context) error { return nil }

// HandleDirective resolves LoadPlugin directives.
func (idlePluginHost) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(bldr_plugin.LoadPlugin); !ok {
		return nil, nil
	}
	return directive.Resolvers(directive.NewValueResolver([]bldr_plugin.LoadPluginValue{idlePlugin{}})), nil
}

// Close releases nothing.
func (idlePluginHost) Close() error { return nil }

// executeStream records the states that Execute sends.
type executeStream struct {
	srpc.Stream
	ctx    context.Context
	states chan s4wave_process.ExecutionState
}

// Context returns the stream context.
func (s *executeStream) Context() context.Context { return s.ctx }

// Send records one state.
func (s *executeStream) Send(status *s4wave_process.ExecuteStatus) error {
	s.states <- status.GetState()
	return nil
}

// SendAndClose records the last state.
func (s *executeStream) SendAndClose(status *s4wave_process.ExecuteStatus) error {
	return s.Send(status)
}

// createTestFsNodes creates an empty UnixFS object at each key.
func createTestFsNodes(t *testing.T, ws world.WorldState, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, _, err := unixfs_world.FsInit(t.Context(), ws, "", key, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
	}
}

// createTestVm creates a VmV86 block at key.
func createTestVm(t *testing.T, ws world.WorldState, key string, vm *s4wave_vm.VmV86) {
	// Create the VM object and release its temporary handle.
	t.Helper()
	obj, _, err := world.CreateWorldObject(t.Context(), ws, key, func(bcs *block.Cursor) error {
		bcs.SetBlock(vm, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(t.Context(), ws, key, s4wave_vm.VmV86TypeID); err != nil {
		t.Fatal(err)
	}
}

// TestV86RestartInOneRevisionServesTheNewGeneration requires a runtime whose
// stop and restart arrive as one World revision to report its status for the
// new generation.
func TestV86RestartInOneRevisionServesTheNewGeneration(t *testing.T) {
	// Create a running VM whose boot assets are overrides of one empty tree.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	wtb, err := db_world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wtb.Release)
	ws := world.NewEngineWorldState(wtb.Engine, true)
	const objectKey = "vm/v86/restart"
	createTestFsNodes(t, ws, "fs/boot")
	createTestVm(t, ws, objectKey, &s4wave_vm.VmV86{State: s4wave_vm.VmState_VmState_RUNNING, RunGeneration: 1})
	for _, pred := range []quad.IRI{
		s4wave_vm.PredV86RootfsOverride, s4wave_vm.PredV86KernelOverride,
		s4wave_vm.PredV86BiosOverride, s4wave_vm.PredV86WasmOverride,
	} {
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(objectKey, string(pred), "fs/boot", "")); err != nil {
			t.Fatal(err)
		}
	}

	// Execute the VM with a plugin host that loads any runtime.
	relHost, err := wtb.Bus.AddController(ctx, idlePluginHost{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relHost()
	execCtx, execCancel := context.WithCancel(ctx)
	strm := &executeStream{ctx: execCtx, states: make(chan s4wave_process.ExecutionState, 16)}
	res := newV86Resource(
		le, objectKey, ws, wtb.Bus,
		unixfs_v86fs.NewServer(le, nil),
		newV86MountResolver(ctx, le, wtb.Bus, ws, objectKey),
	)
	done := make(chan error, 1)
	go func() { done <- res.Execute(&s4wave_process.ExecuteRequest{}, strm) }()
	defer func() {
		execCancel()
		<-done
	}()

	// Report the runtime ready through the route its plugin would use.
	serverID := bldr_plugin.PluginServerID(defaultVmPluginID, "")
	pipe := srpc.NewServerPipe(srpc.NewServer(bifrost_rpc.NewInvoker(wtb.Bus, serverID, true)))
	client := s4wave_vm.NewSRPCV86RuntimeStatusServiceClientWithServiceID(
		srpc.NewClient(pipe),
		v86RuntimeStatusServicePrefix+objectKey+"/"+s4wave_vm.SRPCV86RuntimeStatusServiceServiceID,
	)
	requireReady := func(generation uint64) {
		t.Helper()
		var resp *s4wave_vm.ReportV86RuntimeStatusResponse
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			resp, err = client.ReportStatus(ctx, &s4wave_vm.ReportV86RuntimeStatusRequest{
				ObjectKey:     objectKey,
				RunGeneration: generation,
				Status:        s4wave_vm.V86RuntimeStatus_V86RuntimeStatus_READY,
			})
			if err == nil && resp.GetAccepted() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("generation %d is not served: response %v, error %v", generation, resp, err)
	}
	requireReady(1)

	// Stop and restart the VM in one transaction, as one revision.
	if err := world.ExecTransaction(ctx, wtb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		for _, state := range []s4wave_vm.VmState{s4wave_vm.VmState_VmState_STOPPED, s4wave_vm.VmState_VmState_RUNNING} {
			if _, err := s4wave_vm.NewSetV86StateOp(objectKey, state, "").ApplyWorldOp(ctx, le, ws, ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Require the runtime to be served for the generation after both changes.
	requireReady(3)
}

// TestRegisterV86ConfigMountsKeepsEachPath requires mounts that share a first
// path segment, or the name of a boot asset, to stay separate mounts.
func TestRegisterV86ConfigMountsKeepsEachPath(t *testing.T) {
	// Create a VM that mounts one tree at several paths.
	wtb, err := db_world_testbed.Default(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wtb.Release)
	ws := world.NewEngineWorldState(wtb.Engine, true)
	createTestFsNodes(t, ws, "fs/data")
	want := []string{"/home/user", "/kernel", "/mnt/a", "/mnt/b", "/workspace"}
	cfg := &s4wave_vm.V86Config{}
	for _, path := range want {
		cfg.Mounts = append(cfg.Mounts, &s4wave_vm.VmMount{Path: path, ObjectKey: "fs/data"})
	}
	createTestVm(t, ws, "vm/v86/mounts", &s4wave_vm.VmV86{Config: cfg})

	// Register the configured mounts on an empty server.
	le := logrus.NewEntry(logrus.New())
	srv := unixfs_v86fs.NewServer(le, nil)
	cleanup, err := registerV86ConfigMounts(t.Context(), le, ws, "vm/v86/mounts", srv)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// Require every path, under names no boot asset or home mount uses.
	var got []string
	for _, mount := range srv.ListMounts() {
		got = append(got, mount.Path)
		if _, _, bootAsset := v86AssetPreds(mount.Name); bootAsset || mount.Name == "home" {
			t.Errorf("mount %s has the reserved name %q", mount.Path, mount.Name)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("mounted paths = %q, want %q", got, want)
	}
}
