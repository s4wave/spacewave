package os_build_service_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/s4wave/spacewave/testbed"
)

// scriptedHandler executes one sandbox step inside cross-platform tests.
type scriptedHandler func(
	ctx context.Context,
	req *forge_sandbox.StartRequest,
	inMounts map[string]string,
	outDir string,
) (int, string, error)

// scriptedRuntime implements forge_sandbox.SandboxRuntime with real bwrap
// floor capabilities, mount inspection, and stop/cancel support on all OSes.
type scriptedRuntime struct {
	handler   scriptedHandler
	blockCh   chan struct{}
	startedCh chan string

	mu         sync.Mutex
	instances  map[string]chan struct{}
	startCount int
}

// newScriptedRuntime constructs a scripted SandboxRuntime advertising bwrap.
func newScriptedRuntime(handler scriptedHandler) *scriptedRuntime {
	return &scriptedRuntime{
		handler:   handler,
		instances: make(map[string]chan struct{}),
	}
}

// Capabilities reports Bubblewrap process confinement and offline network mode.
func (r *scriptedRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendBwrap,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		},
		AbiVersion: "scripted-bwrap-v1",
	}, nil
}

// CheckHost always reports the scripted test runtime available.
func (r *scriptedRuntime) CheckHost(_ context.Context, _ *forge_sandbox.SandboxSpec) error {
	return nil
}

// Start executes handler against the staged read-only inputs and writable /tmp/out.
func (r *scriptedRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Reject any spec missing an explicit non-root ToolRoot.
	rootPath := req.Spec.GetRoot().GetHost().GetHostPath()
	if rootPath == "" || filepath.Clean(rootPath) == "/" {
		return nil, errors.New("scripted runtime: refusing empty or host / root")
	}

	// Extract staged read-only host bind inputs and the writable /tmp/out directory.
	inMounts := make(map[string]string)
	var outDir string
	for _, m := range req.MountedSpec().GetMounts() {
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND {
			continue
		}
		if m.GetReadOnly() {
			inMounts[m.GetTarget()] = m.GetSource()
		} else if m.GetTarget() == "/tmp/out" {
			outDir = m.GetSource()
		}
	}

	// Register active runtime instance so Stop can interrupt a blocked task.
	stopCh := make(chan struct{})
	r.mu.Lock()
	r.startCount++
	r.instances[req.RuntimeID] = stopCh
	r.mu.Unlock()
	if r.startedCh != nil {
		select {
		case r.startedCh <- req.RuntimeID:
		default:
		}
	}

	// Execute synchronously unless blockCh holds the task open for cancellation tests.
	doneCh := make(chan struct{})
	var exitCode int
	var outStr string
	var runErr error
	go func() {
		defer close(doneCh)
		if r.blockCh != nil {
			select {
			case <-r.blockCh:
			case <-stopCh:
				exitCode = 137
				outStr = "terminated by stop"
				return
			case <-ctx.Done():
				exitCode = 137
				runErr = ctx.Err()
				return
			}
		}
		if r.handler != nil {
			exitCode, outStr, runErr = r.handler(ctx, req, inMounts, outDir)
		}
	}()

	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendBwrap,
			Id:      req.RuntimeID,
		},
		Wait: func(wctx context.Context) (int, string, error) {
			select {
			case <-doneCh:
				return exitCode, outStr, runErr
			case <-stopCh:
				return 137, "stopped", nil
			case <-wctx.Done():
				return 137, "", wctx.Err()
			}
		},
	}, nil
}

// Stop terminates an active scripted sandbox instance and returns a cleanup receipt.
func (r *scriptedRuntime) Stop(_ context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Close the instance's stop channel and remove it from active tracking.
	r.mu.Lock()
	if ch, ok := r.instances[runtimeID]; ok {
		close(ch)
		delete(r.instances, runtimeID)
	}
	r.mu.Unlock()
	return &forge_runtime.CleanupReceipt{RuntimeStopped: true}, nil
}

// Attach is unused in build tests.
func (r *scriptedRuntime) Attach(_ context.Context, _ string, _ *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unused in build tests.
func (r *scriptedRuntime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unused in build tests.
func (r *scriptedRuntime) Restore(_ context.Context, _ *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports whether runtimeID is currently active.
func (r *scriptedRuntime) Reconcile(_ context.Context, id *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	r.mu.Lock()
	_, active := r.instances[id.GetId()]
	r.mu.Unlock()
	return &forge_sandbox.ReconcileResult{Running: active}, nil
}

// serviceHarness bundles a real Spacewave provider_local account, mounted
// parent Space, authenticated SpaceResource mux, and OSBuildService client.
type serviceHarness struct {
	t            testing.TB
	ctx          context.Context
	tb           *testbed.Testbed
	parentSpace  space.SpaceSharedObjectBody
	parentID     string
	parentEngine world.Engine
	parentWS     world.WorldState
	spaceRes     *resource_space.SpaceResource
	client       os_build_service.SRPCOSBuildServiceClient
	toolRoot     *os_build.ToolRoot
	runtime      *scriptedRuntime
	policy       *atomic.Pointer[device_policy.DevicePolicy]
	consent      *forge_sandbox.DevicePolicyGate
	clock        *atomic.Pointer[time.Time]
}

// now returns the time every OSBuildService of this harness observes.
func (h *serviceHarness) now() time.Time {
	return *h.clock.Load()
}

// setNow moves the clock every OSBuildService of this harness observes to now.
func (h *serviceHarness) setNow(now time.Time) {
	h.clock.Store(&now)
}

// newServiceHarness starts a real Spacewave testbed with provider_local,
// creates and mounts a real parent Space, registers OSBuildService on its
// SpaceResource mux, and returns a StarPC client talking over that mux.
func newServiceHarness(
	t testing.TB,
	runtime *scriptedRuntime,
	showInfoEval os_build_service.ShowInfoEvaluator,
	readOnly bool,
) *serviceHarness {
	// Boot a real Spacewave testbed with provider_local and Space body controllers.
	t.Helper()
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world_optypes.NewFactory(tb.Bus))

	// Load the local provider and Space shared-object body controller.
	_, provRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	_, bodyCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bodyCtrlRef.Release)

	// Create a real local provider account and parent Space via Spacewave APIs.
	accID := "os-run-acc-" + ulid.NewULID()
	provAcc, relAcc, err := provider.ExCreateProviderAccount(ctx, tb.Bus, "local", accID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relAcc)
	soFeat, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		t.Fatal(err)
	}
	parentID := ulid.NewULID()
	meta, err := space.NewSharedObjectMeta("os-run-parent")
	if err != nil {
		t.Fatal(err)
	}
	parentRef, err := soFeat.CreateSharedObject(ctx, parentID, meta, sobject.OwnerTypeAccount, accID)
	if err != nil {
		t.Fatal(err)
	}
	mountedParent, relParent, err := space.ExMountSpaceSoBody(ctx, tb.Bus, parentRef, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relParent.Release)
	parentBody := mountedParent.GetSharedObjectBody()
	parentEngine := parentBody.GetWorldEngine()
	parentWS := world.NewEngineWorldState(parentEngine, true)

	// Create a digest-pinned isolated ToolRoot directory (never host "/").
	toolRoot := makeTestToolRoot(t)

	// Configure DevicePolicy serving ONLY this test parent Space and bwrap.
	var policyPtr atomic.Pointer[device_policy.DevicePolicy]
	policyPtr.Store(&device_policy.DevicePolicy{
		ServedSpace: []*device_policy.ServedSpace{{SpaceId: parentID}},
	})
	consent := forge_sandbox.NewDevicePolicyGate(
		policyPtr.Load,
		[]string{forge_sandbox.BackendBwrap},
		true,
	)

	// Start the service clock at a fixed time tests can move with setNow.
	var clock atomic.Pointer[time.Time]
	startedAt := time.Unix(1700000100, 0).UTC()
	clock.Store(&startedAt)

	// Register OSBuildService via resource_space.RegisterSpaceServiceRegistrar.
	if runtime == nil {
		runtime = newScriptedRuntime(defaultWholeScriptedHandler)
	}
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               runtime,
			Consent:               consent,
			DefaultBuildEnvDigest: "env-digest-test-v1",
			ToolRoot:              toolRoot,
			Now:                   func() time.Time { return *clock.Load() },
			ShowInfoEvaluatorFactory: func(_ *resource_space.SpaceResource) os_build_service.ShowInfoEvaluator {
				return showInfoEval
			},
		}),
	)
	t.Cleanup(unreg)

	// Mount SpaceResource (writable or read-only) and construct the StarPC client over its mux.
	sessionPeerID := tb.Volume.GetPeerID().String()
	if readOnly {
		sessionPeerID = ""
	}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, parentBody, sessionPeerID)
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))))
	return &serviceHarness{
		t:            t,
		ctx:          ctx,
		tb:           tb,
		parentSpace:  parentBody,
		parentID:     parentID,
		parentEngine: parentEngine,
		parentWS:     parentWS,
		spaceRes:     spaceRes,
		client:       client,
		toolRoot:     toolRoot,
		runtime:      runtime,
		policy:       &policyPtr,
		consent:      consent,
		clock:        &clock,
	}
}

// makeTestToolRoot creates a small isolated directory with a verified SHA-256 digest.
func makeTestToolRoot(t testing.TB) *os_build.ToolRoot {
	// Populate an isolated temp tool root directory and compute its canonical digest.
	t.Helper()
	dir := filepath.Join(t.TempDir(), "toolroot")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "tool-marker"), []byte("isolated-toolroot\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := os_build.ComputeToolRootDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &os_build.ToolRoot{HostPath: dir, Digest: digest}
}

// seedUnixFSObject writes fsys into the parent Space World at key and returns
// its canonical root BlockRef string.
func (h *serviceHarness) seedUnixFSObject(key string, fsys fs.FS) string {
	// Store the UnixFS tree and tag its World object type in one transaction.
	h.t.Helper()
	var rootStr string
	err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, ref, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			return unixfs_block.CreateFromFS(ctx, bcs, fsys, timestamp.New(time.Unix(1700000000, 0).UTC()))
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, ws, key, unixfs_world.FSNodeTypeID); err != nil {
			return err
		}
		rootStr = ref.GetRootRef().MarshalString()
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return rootStr
}

// seedWorkspace saves a SkiffOSWorkspace World object at wsKey in the parent Space.
func (h *serviceHarness) seedWorkspace(wsKey string, ws *os_workspace.SkiffOSWorkspace) {
	// Persist the SkiffOSWorkspace block and tag its World object type.
	h.t.Helper()
	err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(ctx context.Context, w world.WorldState) error {
		existing, exists, err := w.GetObject(ctx, wsKey)
		world.ReleaseObjectState(existing)
		if err != nil {
			return err
		}
		if !exists {
			obj, _, err := world.CreateWorldObject(ctx, w, wsKey, func(bcs *block.Cursor) error {
				bcs.SetBlock(ws, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			return world_types.SetObjectType(ctx, w, wsKey, os_workspace.SkiffOSWorkspaceTypeID)
		}
		_, _, err = world.AccessWorldObject(ctx, w, wsKey, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			bcs.SetBlock(ws, true)
			return nil
		})
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// seedDevice stores a sdk/device.Device World object at devKey in the parent Space.
func (h *serviceHarness) seedDevice(devKey string, dev *s4wave_device.Device) {
	// Persist the Device block and tag its World object type.
	h.t.Helper()
	err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(ctx context.Context, w world.WorldState) error {
		existing, exists, err := w.GetObject(ctx, devKey)
		world.ReleaseObjectState(existing)
		if err != nil {
			return err
		}
		if !exists {
			obj, _, err := world.CreateWorldObject(ctx, w, devKey, func(bcs *block.Cursor) error {
				bcs.SetBlock(dev, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			return world_types.SetObjectType(ctx, w, devKey, s4wave_device.DeviceTypeID)
		}
		_, _, err = world.AccessWorldObject(ctx, w, devKey, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			bcs.SetBlock(dev, true)
			return nil
		})
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// approvedTestDevice builds a session-ready Device advertising an approved bwrap Worker.
func (h *serviceHarness) approvedTestDevice(workerKey string) *s4wave_device.Device {
	return &s4wave_device.Device{
		PeerId:     h.tb.Volume.GetPeerID().String(),
		Label:      "test-linux-builder",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{
			{
				Id:    "forge-worker-bwrap",
				Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Policy: &s4wave_device.DeviceCapabilityPolicy{
					LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
				WorkerDeclaration: &s4wave_device.ForgeWorkerDeclaration{
					WorkerObjectKey: workerKey,
					MilliCpu:        4000,
					MemoryBytes:     8 << 30,
					Backends:        []string{forge_sandbox.BackendBwrap},
				},
			},
		},
	}
}

// defaultWholeScriptedHandler produces deterministic solve, compile, package,
// and assemble outputs inside outDir from the staged read-only inputs.
func defaultWholeScriptedHandler(
	_ context.Context,
	req *forge_sandbox.StartRequest,
	inMounts map[string]string,
	outDir string,
) (int, string, error) {
	// Dispatch by SW_STEP so solve, compile, package, and assemble behave authentically.
	step := req.Spec.GetEnv()["SW_STEP"]
	switch step {
	case "solve":
		if err := os.MkdirAll(filepath.Join(outDir, "resolved"), 0o755); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(filepath.Join(outDir, "resolved", "buildroot.config"), []byte("BR2_x86_64=y\n"), 0o644); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(filepath.Join(outDir, "show-info.json"), sampleShowInfoJSON, 0o644); err != nil {
			return 1, "", err
		}
		return 0, "solve ok", nil
	case "compile":
		if err := os.MkdirAll(filepath.Join(outDir, "built"), 0o755); err != nil {
			return 1, "", err
		}
		cfg, _ := os.ReadFile(filepath.Join(inMounts["/tmp/in/resolved"], "buildroot.config"))
		bzImage := makeValidTestBzImage(cfg)
		if err := os.WriteFile(filepath.Join(outDir, "built", "bzImage"), bzImage, 0o644); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(filepath.Join(outDir, "built", "rootfs.cpio"), makeValidTestRootfsCpio("ROOTFS-CPIO-DATA"), 0o644); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(filepath.Join(outDir, "build.log"), []byte("compile ok\n"), 0o644); err != nil {
			return 1, "", err
		}
		return 0, "compile ok", nil
	case "package":
		pkgName := req.Spec.GetEnv()["SW_PKG_NAME"]
		if pkgName == "" {
			return 1, "missing SW_PKG_NAME", nil
		}
		if err := os.MkdirAll(filepath.Join(outDir, "pkg", "usr", "bin"), 0o755); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(filepath.Join(outDir, "pkg", "usr", "bin", pkgName), []byte("\x7fELF:"+pkgName+"\n"), 0o755); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(filepath.Join(outDir, "pkg.log"), []byte("built "+pkgName+"\n"), 0o644); err != nil {
			return 1, "", err
		}
		return 0, "pkg " + pkgName + " ok", nil
	case "assemble":
		if err := os.MkdirAll(filepath.Join(outDir, "images"), 0o755); err != nil {
			return 1, "", err
		}
		if builtDir, ok := inMounts["/tmp/in/built"]; ok {
			bz, _ := os.ReadFile(filepath.Join(builtDir, "bzImage"))
			rf, _ := os.ReadFile(filepath.Join(builtDir, "rootfs.cpio"))
			_ = os.WriteFile(filepath.Join(outDir, "images", "bzImage"), bz, 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "images", "rootfs.cpio"), rf, 0o644)
		} else {
			_ = os.WriteFile(filepath.Join(outDir, "images", "bzImage"), makeValidTestBzImage([]byte("GRAPH-ASSEMBLED-KERNEL")), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "images", "rootfs.cpio"), makeValidTestRootfsCpio("GRAPH-ASSEMBLED-ROOTFS"), 0o644)
		}
		manifest := []byte(`{"board":"` + req.Spec.GetEnv()["SW_BOARD"] + `"}`)
		_ = os.WriteFile(filepath.Join(outDir, "images", "manifest.json"), manifest, 0o644)
		_ = os.WriteFile(filepath.Join(outDir, "manifest.json"), manifest, 0o644)
		return 0, "assemble ok", nil
	default:
		return 1, "unexpected step " + step, nil
	}
}

// makeValidTestBzImage constructs a valid x86 Linux bzImage fixture (>= 1024
// bytes) carrying the boot signature (0x55 0xaa at 510, "HdrS" at 0x202).
func makeValidTestBzImage(payload []byte) []byte {
	// Populate the boot sector signature and setup header magic required by ImageFormatLinuxBzImage.
	size := max(1024, 0x220+len(payload))
	buf := make([]byte, size)
	buf[510] = 0x55
	buf[511] = 0xaa
	copy(buf[0x202:0x206], []byte("HdrS"))
	copy(buf[0x220:], payload)
	return buf
}

// makeValidTestRootfsCpio constructs a valid CPIO newc fixture (>= 512 bytes)
// carrying the "070701" archive magic plus payload and block padding.
func makeValidTestRootfsCpio(label string) []byte {
	// Populate the CPIO newc header prefix and pad to at least 512 bytes.
	header := []byte("07070100000000" + label + "\n")
	size := max(512, len(header))
	buf := make([]byte, size)
	copy(buf, header)
	return buf
}

// staticShowInfoEvaluator returns deterministic Buildroot make show-info JSON
// while verifying that ShowInfoRequest carries a verified non-root ToolRoot.
type staticShowInfoEvaluator struct {
	rawJSON []byte
	calls   int
}

// EvaluateShowInfo verifies ToolRoot and ChildWS, then returns rawJSON.
func (e *staticShowInfoEvaluator) EvaluateShowInfo(_ context.Context, req os_build_service.ShowInfoRequest) ([]byte, error) {
	if err := req.Spec.ToolRoot.Verify(); err != nil {
		return nil, err
	}
	if req.ChildWS == nil || len(req.MaterializedInputs) == 0 {
		return nil, errors.New("missing materialized child Space inputs")
	}
	e.calls++
	return e.rawJSON, nil
}

// sampleShowInfoJSON is a minimal 2-package Buildroot make show-info payload
// (zlib -> busybox) for graph preview, Forge execution, and cache-reuse tests.
var sampleShowInfoJSON = []byte(`{
  "zlib": {
    "type": "target",
    "virtual": false,
    "version": "1.3.1",
    "package_dir": "package/zlib",
    "build_dir": "build/zlib-1.3.1",
    "dependencies": [],
    "downloads": [{"source": "zlib-1.3.1.tar.xz", "uris": ["https://example.invalid/zlib-1.3.1.tar.xz"]}]
  },
  "busybox": {
    "type": "target",
    "virtual": false,
    "version": "1.38.0",
    "package_dir": "package/busybox",
    "build_dir": "build/busybox-1.38.0",
    "dependencies": ["zlib"],
    "downloads": [{"source": "busybox-1.38.0.tar.bz2", "uris": ["https://example.invalid/busybox-1.38.0.tar.bz2"]}]
  }
}`)

// sampleSourceFS creates a minimal read-only pinned source tree for tests.
func sampleSourceFS(marker string) fstest.MapFS {
	return fstest.MapFS{
		"Makefile":     {Data: []byte("all:\n\t@echo " + marker + "\n"), Mode: 0o644},
		"configs":      {Mode: fs.ModeDir | 0o755},
		"configs/qemu": {Data: []byte("BR2_x86_64=y\n"), Mode: 0o644},
	}
}
