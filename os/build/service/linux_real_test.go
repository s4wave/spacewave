//go:build linux

package os_build_service_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ulid"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	"github.com/s4wave/spacewave/net/peer"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/testbed"
)

// TestRealLinuxBwrapOSBuildServiceEndToEnd exercises OSBuildService on Linux
// with real Bubblewrap (sandbox_bwrap.NewRuntime), a digest-verified isolated
// ToolRoot, real Spacewave provider_local sub-Space creation, real os/build,
// real Forge Worker execution, make show-info inside bwrap, artifact read-back
// verification, and authorized promotion to the parent Space.
func TestRealLinuxBwrapOSBuildServiceEndToEnd(t *testing.T) {
	// Require Linux bwrap and a digest-pinned isolated ToolRoot directory via env.
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("requires Linux bwrap binary")
	}
	toolRootDir := strings.TrimSpace(os.Getenv("SW_OS_BUILD_TOOLROOT"))
	if toolRootDir == "" {
		t.Skip("set SW_OS_BUILD_TOOLROOT to a non-root isolated Linux tool root directory")
	}
	toolDigest, err := os_build.ComputeToolRootDigest(toolRootDir)
	if err != nil {
		t.Fatalf("ComputeToolRootDigest(%q): %v", toolRootDir, err)
	}
	toolRoot := &os_build.ToolRoot{HostPath: filepath.Clean(toolRootDir), Digest: toolDigest}

	// Boot a real Spacewave provider_local parent Space and SpaceResource mux.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world_optypes.NewFactory(tb.Bus))
	_, provRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	_, bodyRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bodyRef.Release)

	// Allow caller to specify a Space ID via env (never embedded in source code).
	parentID := strings.TrimSpace(os.Getenv("SW_OS_BUILD_TEST_SPACE_ID"))
	if parentID == "" {
		parentID = ulid.NewULID()
	}
	accID := "linux-bwrap-acc-" + ulid.NewULID()
	provAcc, relAcc, err := provider.ExCreateProviderAccount(ctx, tb.Bus, "local", accID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relAcc)
	soFeat, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := space.NewSharedObjectMeta("os-run-linux-bwrap")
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

	// Configure DevicePolicy consent and real Linux Bubblewrap SandboxRuntime.
	policy := &device_policy.DevicePolicy{
		ServedSpace: []*device_policy.ServedSpace{{SpaceId: parentID}},
	}
	consent := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy { return policy },
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	bwrapRT := sandbox_bwrap.NewRuntime(bwrapPath, consent)

	// Register OSBuildService with custom offline bwrap solve/compile/assemble scripts.
	unreg := resource_space.RegisterSpaceServiceRegistrar(func(r *resource_space.SpaceResource, mux srpc.Mux) error {
		prov := os_build_service.NewSpacewaveSubSpaceProvisioner(r.GetLogger(), r.GetBus(), r.GetWorldEngineID(), bwrapRT, consent)
		svc := os_build_service.NewService(os_build_service.Options{
			Logger:                r.GetLogger(),
			ParentSpaceID:         r.GetSpaceID(),
			ParentEngineID:        r.GetWorldEngineID(),
			ParentEngine:          r.GetWorldEngine(),
			ParentWorldState:      world.NewEngineWorldState(r.GetWorldEngine(), true),
			Authorizer:            &linuxSpaceAuth{r: r},
			Provisioner:           prov,
			Consent:               consent,
			SandboxRuntime:        bwrapRT,
			DefaultBuildEnvDigest: "linux-bwrap-env-v1",
			ToolRoot:              toolRoot,
			ShowInfoEvaluator: os_build_service.NewSandboxShowInfoEvaluator(bwrapRT, consent, []string{"/bin/sh", "-ec", `
test -f /tmp/in/cfg/buildroot.config
printf '{"busybox":{"type":"target","virtual":false,"version":"1.38.0","package_dir":"package/busybox","build_dir":"build/busybox-1.38.0","dependencies":[]}}\n'
`}),
			SolveEntrypoint: []string{"/bin/sh", "-ec", `
mkdir -p /tmp/work /tmp/out/resolved
cp /tmp/in/cfg/buildroot.config /tmp/out/resolved/buildroot.config
printf '{"busybox":{"type":"target","virtual":false,"version":"1.38.0","package_dir":"package/busybox","build_dir":"build/busybox-1.38.0","dependencies":[]}}\n' > /tmp/out/show-info.json
`},
			CompileEntrypoint: []string{"/bin/sh", "-ec", `
mkdir -p /tmp/work /tmp/out/built
dd if=/dev/zero bs=1024 count=1 of=/tmp/out/built/bzImage 2>/dev/null
printf '\125\252' | dd of=/tmp/out/built/bzImage bs=1 seek=510 conv=notrunc 2>/dev/null
printf 'HdrS' | dd of=/tmp/out/built/bzImage bs=1 seek=514 conv=notrunc 2>/dev/null
cat /tmp/in/resolved/buildroot.config >> /tmp/out/built/bzImage
printf '07070100000000LINUX-BWRAP-ROOTFS\n' > /tmp/out/built/rootfs.cpio
dd if=/dev/zero bs=512 count=1 >> /tmp/out/built/rootfs.cpio 2>/dev/null
printf 'linux bwrap compile ok\n' > /tmp/out/build.log
`},
			AssembleEntrypoint: []string{"/bin/sh", "-ec", `
mkdir -p /tmp/work /tmp/out/images
cp /tmp/in/built/bzImage /tmp/out/images/bzImage
cp /tmp/in/built/rootfs.cpio /tmp/out/images/rootfs.cpio
printf '{"board":"%s","runtime":"bwrap"}\n' "$SW_BOARD" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
`},
		})
		t.Cleanup(svc.Close)
		return os_build_service.SRPCRegisterOSBuildService(mux, svc)
	})
	t.Cleanup(unreg)

	// Mount SpaceResource, seed pinned workspace + approved Device, and run end-to-end.
	h := &serviceHarness{
		t:            t,
		ctx:          ctx,
		tb:           tb,
		parentSpace:  parentBody,
		parentID:     parentID,
		parentEngine: parentEngine,
		parentWS:     parentWS,
	}
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("linux-bwrap"))
	h.seedDevice("device/linux-bwrap", h.approvedTestDevice("worker/linux-bwrap"))
	h.seedWorkspace("os/workspace/linux-qemu", &os_workspace.SkiffOSWorkspace{
		Name:               "Linux Bwrap QEMU",
		Board:              "intel/x64",
		BuildrootSourceKey: "os/sources/buildroot",
		BuildrootRevision:  brRef,
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"},
		},
		DraftRevision:         1,
		BuildrootConfigDigest: "1212121212121212121212121212121212121212121212121212121212121212",
	})
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, parentBody, tb.Volume.GetPeerID().String())
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))))

	// Preview BUILD_MODE_GRAPH inside real Linux bwrap via SandboxShowInfoEvaluator.
	graphPlan, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/linux-qemu",
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/linux-bwrap",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(linux bwrap graph preview) failed: %v", err)
	}
	if graphPlan.GetSnapshot().GetPreview().GetBuildCount() != 1 {
		t.Fatalf("expected 1 package from real bwrap show-info preview, got %d", graphPlan.GetSnapshot().GetPreview().GetBuildCount())
	}

	// Plan, Start, Watch to verified RUN_PHASE_SUCCEEDED, Inspect, and Promote.
	planResp, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/linux-qemu",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/linux-bwrap",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:  []string{"os/artifacts/linux-qemu"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(linux bwrap) failed: %v", err)
	}
	startResp, err := client.StartBuild(ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	})
	if err != nil {
		t.Fatalf("StartBuild(linux bwrap) failed: %v", err)
	}
	if startResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_RUNNING {
		t.Fatalf("StartBuild phase=%s, want RUNNING", startResp.GetSnapshot().GetPhase())
	}
	watchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	done := drainWatchToTerminal(t, watchCtx, client, &os_build_service.WatchBuildRunRequest{
		RunId: planResp.GetSnapshot().GetRunId(),
	})
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done.GetOutputsVerified() {
		t.Fatalf("linux bwrap run failed: phase=%s verified=%v reason=%q", done.GetPhase(), done.GetOutputsVerified(), done.GetFailureReason())
	}
	prom, err := client.PromoteArtifact(ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           done.GetRunId(),
		TargetObjectKey: "os/artifacts/linux-qemu",
	})
	if err != nil {
		t.Fatalf("PromoteArtifact(linux bwrap) failed: %v", err)
	}
	t.Logf("REAL_LINUX_BWRAP_RUN_OK child_space=%s digest=%s root_ref=%s", done.GetChildSpaceId(), prom.GetManifestDigest(), prom.GetRootRef())
}

// linuxSpaceAuth delegates SpaceResource authorization checks in linux_real_test.go.
type linuxSpaceAuth struct {
	r *resource_space.SpaceResource
}

// CheckCaller enforces Space caller binding.
func (a *linuxSpaceAuth) CheckCaller(ctx context.Context) error {
	return a.r.CheckSpaceCaller(ctx)
}

// CheckWriter enforces Space writer authority.
func (a *linuxSpaceAuth) CheckWriter(ctx context.Context) error {
	_, err := a.r.CheckSpaceWriter(ctx)
	return err
}

// WriterPeerID returns the session peer ID on the mounted SpaceResource.
func (a *linuxSpaceAuth) WriterPeerID() peer.ID {
	raw := a.r.GetSessionPeerID()
	if raw == "" {
		return ""
	}
	id, err := peer.IDB58Decode(raw)
	if err != nil {
		return ""
	}
	return id
}
