package os_sources_service_test

import (
	"archive/tar"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"debug/elf"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/db/world"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	"github.com/s4wave/spacewave/net/peer"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	"github.com/s4wave/spacewave/os/sources/sourcestest"
	os_space_subspace "github.com/s4wave/spacewave/os/space/subspace"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/sirupsen/logrus"
)

// TestOSSourcesStageRunsPastLeaseRenewal exercises a real StageModeSandbox OS
// sources staging handoff through os/space/subspace.StartLocalSandboxWorker
// with a fast lease renewal interval, holding the staging sandbox active past
// at least two real WorkerAdmission lease renewals before assembling cleanly.
func TestOSSourcesStageRunsPastLeaseRenewal(t *testing.T) {
	// Boot an isolated parent Space World with os/workspace ops and a guarded toolroot.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parentTB.Release)
	wsOps := world.NewLookupOpController("ws-ops-lease", parentTB.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relWS, err := parentTB.Bus.AddController(ctx, wsOps, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relWS)
	toolBase, err := os.MkdirTemp("/tmp", "spacewave-sources-lease-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(toolBase) })
	toolRootPath := filepath.Join(toolBase, "toolroot")
	if err := os.MkdirAll(filepath.Join(toolRootPath, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolRootPath, ".spacewave-toolroot"), []byte("test-toolroot\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard := os_sources.NewTrustedToolRootGuard(toolBase)

	// Seed approved bwrap Device, SkiffOS board, Debian base_root, and signing keyring.
	devKey := "device/sources-lease-bwrap"
	workerKey := "forge/worker/sources-lease-bwrap"
	seedApprovedBwrapDevice(t, ctx, parentTB.Engine, devKey, workerKey, true, false)
	amd64Glibc := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, parentTB.Engine, "os/sources/skiffos", amd64Glibc)
	keyPin := seedUnixFSTree(t, ctx, parentTB.Engine, "os/keyrings/ed25519", map[string][]byte{"ed25519.pub": pub})
	debPin := seedDebianBaseRootSnapshot(t, ctx, parentTB.Engine, "os/sources/debian", priv, amd64Glibc)

	// Save the initial SkiffOS workspace in the parent Space.
	wsKey := "os/workspace/sources-lease-test"
	ts := time.Unix(1_800_000_000, 0).UTC()
	initWS := &os_workspace.SkiffOSWorkspace{
		Name:             "Sources Lease Test",
		Board:            "intel/x64",
		SourceMode:       os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SkiffosSourceKey: "os/sources/skiffos",
		SkiffosRevision:  skiffPin,
		DraftRevision:    1,
	}
	if _, _, err := parentTB.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 0, initWS, ts), peer.ID("writer")); err != nil {
		t.Fatal(err)
	}

	// Build a sandbox runtime that waits for two real WorkerAdmission lease renewals
	// inside the child Space World before copying the staged root into the output mount.
	childWSCh := make(chan world.WorldState, 1)
	renewalObserved := make(chan int, 1)
	var renewOnce sync.Once
	rt := &leaseObservingSourcesRuntime{
		elfPayload: amd64Glibc,
		onStart: func(sctx context.Context) error {
			var childWS world.WorldState
			select {
			case childWS = <-childWSCh:
			case <-sctx.Done():
				return sctx.Err()
			}
			capKey := forge_runtime.BuildWorkerCapacityObjectKey(workerKey)
			initialCap, err := forge_runtime.LookupWorkerCapacity(sctx, childWS, workerKey)
			if err != nil {
				return err
			}
			lastExpiry := initialCap.GetOwnerLeaseExpiresAt().AsTime()
			renewals := 0
			for renewals < 2 {
				seen, err := world.GetObjectRoot(sctx, childWS, capKey)
				if err != nil {
					return err
				}
				cur, err := forge_runtime.LookupWorkerCapacity(sctx, childWS, workerKey)
				if err != nil {
					return err
				}
				if exp := cur.GetOwnerLeaseExpiresAt().AsTime(); exp.After(lastExpiry) {
					lastExpiry = exp
					renewals++
					continue
				}
				if err := world.WaitObjectChange(sctx, childWS, seen); err != nil {
					return err
				}
			}
			renewOnce.Do(func() { renewalObserved <- renewals })
			return nil
		},
	}

	// Configure DevicePolicy consent and a provisioner running os/space/subspace with 25ms renewal.
	policySnap := func() *device_policy.DevicePolicy {
		return &device_policy.DevicePolicy{
			ServedSpace: []*device_policy.ServedSpace{{SpaceId: testFixtureSpaceID, SessionIndex: 1}},
		}
	}
	consent := forge_sandbox.NewDevicePolicyGate(policySnap, []string{forge_sandbox.BackendBwrap}, true)
	prov := &fakeSubSpaceProvisioner{
		onCreate: func(cctx context.Context, tb *forge_testbed.Testbed, req os_sources_service.CreateSourceSpaceRequest) (string, func(), error) {
			worker, err := os_space_subspace.StartLocalSandboxWorker(cctx, logrus.NewEntry(logrus.New()), parentTB.Bus, os_space_subspace.WorkerConfig{
				Role:               "os-sources",
				ChildEngine:        tb.Engine,
				ChildEngineID:      tb.EngineID,
				ChildWS:            tb.WorldState,
				ClusterKey:         req.ClusterKey,
				Device:             req.Device,
				Sender:             req.Sender,
				Runtime:            rt,
				Consent:            consent,
				DefaultMilliCPU:    2000,
				DefaultMemoryBytes: 4 << 30,
				RenewInterval:      25 * time.Millisecond,
			})
			if err != nil {
				return "", nil, err
			}
			select {
			case childWSCh <- world.NewEngineWorldState(tb.Engine, false):
			default:
			}
			return worker.WorkerPeerID, worker.Stop, nil
		},
	}
	t.Cleanup(prov.Close)

	// Start OSSourcesService in StageModeSandbox, select Debian base_root, and stage.
	svc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    testFixtureSpaceID,
		ParentEngineID:   parentTB.EngineID,
		ParentEngine:     parentTB.Engine,
		ParentWorldState: parentTB.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		Consent:          consent,
		ToolRoot:         &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: toolRootPath}}},
		ToolRootGuard:    guard,
		StageMode:        os_sources.StageModeSandbox,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svc.Close)
	mux := srpc.NewMux()
	if err := os_sources_service.SRPCRegisterOSSourcesService(mux, svc); err != nil {
		t.Fatal(err)
	}
	client := os_sources_service.NewSRPCOSSourcesServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	if _, err := client.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection: &os_workspace.ProviderSourceSelection{
			Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
			SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "os/sources/debian", Pin: debPin},
			KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "os/keyrings/ed25519", Pin: keyPin},
			Suite:             "bookworm",
			Component:         "main",
			RequestedPackages: []string{"busybox-deb"},
		},
	}); err != nil {
		t.Fatalf("ApplyProviderSelection: %v", err)
	}

	// Run StageAndAssembleHandoff and verify it completed after at least two lease renewals.
	stageResp, err := client.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 2,
		DeviceKey:                 devKey,
		PromoteTargets:            []string{"os/artifacts/sources-lease-base"},
	})
	if err != nil {
		t.Fatalf("StageAndAssembleHandoff: %v", err)
	}
	snap := stageResp.GetSnapshot()
	if snap.GetPhase() != os_sources_service.HandoffPhase_HANDOFF_PHASE_ASSEMBLED || !snap.GetVerified() {
		t.Fatalf("expected verified HANDOFF_PHASE_ASSEMBLED, got %+v", snap)
	}
	select {
	case count := <-renewalObserved:
		if count < 2 {
			t.Fatalf("expected >= 2 lease renewals during OS sources stage, got %d", count)
		}
	default:
		t.Fatal("OS sources stage completed without observing lease renewals")
	}
}

// leaseObservingSourcesRuntime executes StageModeSandbox staging commands in-process
// after invoking onStart to observe WorkerAdmission lease renewals.
type leaseObservingSourcesRuntime struct {
	// elfPayload supplies a valid ELF binary for the staged rootfs tar output.
	elfPayload []byte
	// onStart runs once before writing staged files into the sandbox output mount.
	onStart func(context.Context) error
	// runOnce ensures onStart blocks only the first stage task.
	runOnce sync.Once
	// seq numbers each role staging invocation so role outputs stay disjoint.
	seq atomic.Int32
}

// Capabilities advertises Bubblewrap process confinement with offline network mode.
func (*leaseObservingSourcesRuntime) Capabilities(context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:             forge_sandbox.BackendBwrap,
		IsolationFloor:        forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{forge_sandbox.NetworkMode_NETWORK_MODE_NONE},
	}, nil
}

// Start observes lease renewals via onStart and mirrors the staged input mount into /out.
func (r *leaseObservingSourcesRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Wait for WorkerAdmission lease renewals during the first sandbox execution.
	var hookErr error
	r.runOnce.Do(func() {
		if r.onStart != nil {
			hookErr = r.onStart(ctx)
		}
	})
	if hookErr != nil {
		return nil, hookErr
	}

	// Write a valid staged/rootfs.tar into the writable output mount.
	var outDir string
	for _, m := range req.MountedSpec().GetMounts() {
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND && !m.GetReadOnly() {
			outDir = m.GetSource()
		}
	}
	if outDir != "" {
		stagedDir := filepath.Join(outDir, "staged")
		if err := os.MkdirAll(stagedDir, 0o755); err != nil {
			return nil, err
		}
		n := r.seq.Add(1)
		if err := writeStagedRootfsTar(filepath.Join(stagedDir, "rootfs.tar"), "usr/bin/busybox", true, r.elfPayload); err != nil {
			return nil, err
		}
		roleFile := "boot/role-" + strconv.Itoa(int(n)) + ".bin"
		if err := writeStagedRootfsTar(filepath.Join(stagedDir, "role.tar"), roleFile, false, r.elfPayload); err != nil {
			return nil, err
		}
	}

	// Return a completed StartResult with exit code 0.
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendBwrap,
			Id:      req.RuntimeID,
		},
		Wait: func(context.Context) (int, string, error) {
			return 0, "staged", nil
		},
	}, nil
}

// Stop reports clean runtime termination.
func (*leaseObservingSourcesRuntime) Stop(context.Context, string) (*forge_runtime.CleanupReceipt, error) {
	return &forge_runtime.CleanupReceipt{RuntimeStopped: true}, nil
}

// Attach is unsupported by leaseObservingSourcesRuntime.
func (*leaseObservingSourcesRuntime) Attach(context.Context, string, *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unsupported by leaseObservingSourcesRuntime.
func (*leaseObservingSourcesRuntime) Snapshot(context.Context, string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unsupported by leaseObservingSourcesRuntime.
func (*leaseObservingSourcesRuntime) Restore(context.Context, *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports no active runtime instances.
func (*leaseObservingSourcesRuntime) Reconcile(context.Context, *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// writeStagedRootfsTar writes a minimal valid staged tar archive for one
// StageModeSandbox role output.
func writeStagedRootfsTar(tarPath string, entryPath string, includeDpkg bool, elfPayload []byte) error {
	// Create the output tar file.
	f, err := os.Create(tarPath)
	if err != nil {
		return err
	}
	defer f.Close()

	// Write the staged payload entry and optional dpkg status marker.
	tw := tar.NewWriter(f)
	if err := tw.WriteHeader(&tar.Header{
		Name:     entryPath,
		Typeflag: tar.TypeReg,
		Mode:     0o755,
		Size:     int64(len(elfPayload)),
	}); err != nil {
		return err
	}
	if _, err := tw.Write(elfPayload); err != nil {
		return err
	}
	if includeDpkg {
		dpkgStatus := []byte("Package: busybox-deb\nStatus: install ok installed\n")
		if err := tw.WriteHeader(&tar.Header{
			Name:     "var/lib/dpkg/status",
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(dpkgStatus)),
		}); err != nil {
			return err
		}
		if _, err := tw.Write(dpkgStatus); err != nil {
			return err
		}
	}
	return tw.Close()
}

// _ is a type assertion.
var _ forge_sandbox.SandboxRuntime = (*leaseObservingSourcesRuntime)(nil)
