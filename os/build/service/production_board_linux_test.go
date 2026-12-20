//go:build linux

package os_build_service_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/fastjson"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ulid"
	storage_native "github.com/s4wave/spacewave/bldr/storage/native"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/s4wave/spacewave/testbed"
)

// productionBoardSkiffOSSpaceID is the dedicated SkiffOS test Space ID (never aperture).
const productionBoardSkiffOSSpaceID = "01ma72avpxsrv258dne8q9nbqb"

// productionBoardPaths holds validated read-only reference paths and isolated
// private scratch paths for TestRealProductionServiceBoardPlanLinux.
type productionBoardPaths struct {
	refDir       string
	scratchDir   string
	toolRootDir  string
	skiffDir     string
	dlDir        string
	refCfgPath   string
	refShowPath  string
	runStart     bool
	startMode    string
	cachedDigest string
}

// TestRealProductionServiceBoardPlanLinux validates the real production
// OSBuildService PlanBuild path (both BUILD_MODE_WHOLE and BUILD_MODE_GRAPH)
// on Linux against a saved multi-source intel/x64,virt/qemu SkiffOS workspace,
// real pinned offline downloads, and the real ~/build/skiffos-full-01ma72
// config and toolroot without any test-only commands, custom entrypoints, or
// mock evaluators. Set SW_OS_PRODUCTION_BOARD_RUN=1 to opt in, and optionally
// set SW_OS_PRODUCTION_BOARD_RUN_START=1 to also execute StartBuild and verify
// terminal outputs after planner validation passes.
func TestRealProductionServiceBoardPlanLinux(t *testing.T) {
	// Require explicit opt-in and Linux bwrap before touching any host path.
	if strings.TrimSpace(os.Getenv("SW_OS_PRODUCTION_BOARD_RUN")) != "1" {
		t.Skip("set SW_OS_PRODUCTION_BOARD_RUN=1 to run the real 216-package production service board test")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap binary on PATH")
	}
	paths := resolveProductionBoardPaths(t)

	// Load reference 216-package show-info.json and clean reference.config from read-only refDir.
	refPkgs := loadReferenceShowInfoPackages(t, paths.refShowPath)
	t.Logf("loaded read-only reference show-info: %d packages from %s", len(refPkgs), paths.refShowPath)
	rawRefCfg, err := os.ReadFile(paths.refCfgPath)
	if err != nil {
		t.Fatalf("read reference config %s: %v", paths.refCfgPath, err)
	}
	boardCfg := rewriteReferenceBoardConfig(rawRefCfg)
	if strings.Contains(string(boardCfg), "/home/") {
		t.Fatalf("rewritten board config still contains host /home/ path")
	}

	// Compute or accept verified ToolRoot SHA-256 digest and build the production ToolRoot.
	toolDigest := paths.cachedDigest
	if toolDigest == "" {
		tStart := time.Now()
		toolDigest, err = os_build.ComputeToolRootDigest(paths.toolRootDir)
		if err != nil {
			t.Fatalf("ComputeToolRootDigest(%s): %v", paths.toolRootDir, err)
		}
		t.Logf("computed ToolRoot digest=%s in %s", toolDigest[:16], time.Since(tStart).Round(time.Millisecond))
	}
	toolRoot := &os_build.ToolRoot{HostPath: paths.toolRootDir, Digest: toolDigest}

	// Boot a real disk-backed s4db Spacewave Space 01ma72avpxsrv258dne8q9nbqb and
	// register the real production OSBuildService with zero custom entrypoints or mocks.
	ctx := t.Context()
	worldsDir := filepath.Join(paths.scratchDir, "worlds", ulid.NewULID())
	if err := os.MkdirAll(worldsDir, 0o755); err != nil {
		t.Fatalf("create scratch worlds dir: %v", err)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			_ = os.RemoveAll(worldsDir)
		}
	})
	tb, err := testbed.Default(ctx, testbed.WithStorages(storage_native.NewS4db(false, worldsDir)))
	if err != nil {
		t.Fatalf("boot disk-backed testbed: %v", err)
	}
	t.Cleanup(tb.Release)
	parentBody, client := mountProductionBoardService(t, ctx, tb, toolRoot)
	parentEngine := parentBody.GetWorldEngine()
	parentWS := world.NewEngineWorldState(parentEngine, true)

	// Import read-only SkiffOS, real 1.7 GiB offline dl, and a secondary package tree
	// into Space 01ma72avpxsrv258dne8q9nbqb World objects without dropping symlinks.
	skiffRef := importSkiffOSDirIntoWorld(t, ctx, parentEngine, "os/sources/skiffos", paths.skiffDir)
	dlRef := importDiskDirIntoWorld(t, ctx, parentEngine, "os/sources/dl", paths.dlDir)
	pkgTreeRef := importMapFSIntoWorld(t, ctx, parentEngine, "os/sources/pkg-overlay", fstest.MapFS{
		"etc":                  {Mode: fs.ModeDir | 0o755},
		"etc/spacewave-os.txt": {Data: []byte("intel/x64,virt/qemu\n"), Mode: 0o644},
	})
	seedProductionBuilderDevice(t, ctx, parentEngine, tb.Volume.GetPeerID().String(), "device/thumper-builder", "worker/thumper-builder")

	// Save the multi-source intel/x64,virt/qemu workspace pinning skiffos, dl, and pkg-overlay.
	const wsKey = "os/workspace/intel-x64-virt-qemu"
	cfgSum := sha256.Sum256(boardCfg)
	ws := &os_workspace.SkiffOSWorkspace{
		Name:                  "Intel x64 QEMU Production",
		Board:                 "intel/x64",
		SkiffWorkspaceName:    "skiffos",
		SkiffosSourceKey:      "os/sources/skiffos",
		SkiffosRevision:       skiffRef,
		BuildrootRevision:     skiffRef,
		DownloadsSourceKey:    "os/sources/dl",
		DownloadsRevision:     dlRef,
		DraftRevision:         1,
		BuildrootConfigDigest: hex.EncodeToString(cfgSum[:]),
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffRef},
			{Name: "virt/qemu", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffRef},
		},
		PackageTrees: []string{"os/sources/pkg-overlay@" + pkgTreeRef},
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: string(boardCfg)},
		},
	}
	saveProductionWorkspace(t, ctx, parentEngine, wsKey, ws)

	// Phase 1: Validate real production PlanBuild in BUILD_MODE_WHOLE.
	wholeStart := time.Now()
	wholeResp, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:   wsKey,
		Mode:           os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:      "device/thumper-builder",
		PromoteTargets: []string{wsKey + "/images"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(BUILD_MODE_WHOLE) failed: %v", err)
	}
	wholeSnap := wholeResp.GetSnapshot()
	t.Logf("WHOLE PlanBuild passed in %s: run=%s child=%s plan=%s", time.Since(wholeStart).Round(time.Millisecond), wholeSnap.GetRunId(), wholeSnap.GetChildSpaceId(), wholeSnap.GetPlanDigest()[:16])
	verifyWholePlanInChildSpace(t, ctx, tb, parentBody.GetWorldEngineID(), wholeSnap)

	// Phase 2: Validate real production PlanBuild in BUILD_MODE_GRAPH (runs real bwrap
	// make olddefconfig + make show-info against /opt/buildroot and 1.7 GiB /tmp/in/dl).
	graphStart := time.Now()
	graphResp, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/thumper-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio"},
		PromoteTargets:  []string{wsKey + "/images"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(BUILD_MODE_GRAPH) failed: %v", err)
	}
	graphSnap := graphResp.GetSnapshot()
	coldGraphDur := time.Since(graphStart)
	t.Logf("GRAPH PlanBuild (cold) passed in %s: run=%s child=%s pkgs=%d build=%d reuse=%d",
		coldGraphDur.Round(time.Millisecond),
		graphSnap.GetRunId(),
		graphSnap.GetChildSpaceId(),
		len(graphSnap.GetPreview().GetNodes()),
		graphSnap.GetPreview().GetBuildCount(),
		graphSnap.GetPreview().GetReuseCount(),
	)
	baseReuseKeys := verifyGraphPlanMatchesReference(t, ctx, tb, parentBody.GetWorldEngineID(), graphSnap, refPkgs)

	// Phase 3: Edit one leaf package symbol (ethtool) and re-run PlanBuild(GRAPH) to prove
	// warm ToolRootVerifier reuse and BuildConfigPins 215-unchanged / 1-changed ReuseKey parity.
	wsV2 := ws.CloneVT()
	wsV2.DraftRevision = 2
	leafEditedCfg := toggleLeafSymbolInConfig(boardCfg)
	leafSum := sha256.Sum256(leafEditedCfg)
	wsV2.BuildrootConfigDigest = hex.EncodeToString(leafSum[:])
	wsV2.OverrideFragments = []*os_workspace.WorkspaceOverrideFragment{
		{Path: "buildroot/override", Content: string(leafEditedCfg)},
	}
	saveProductionWorkspace(t, ctx, parentEngine, wsKey, wsV2)
	warmStart := time.Now()
	graphResp2, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/thumper-builder",
		PreviousRunId:   graphSnap.GetRunId(),
		RequiredOutputs: []string{"bzImage", "rootfs.cpio"},
		PromoteTargets:  []string{wsKey + "/images"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(BUILD_MODE_GRAPH leaf edit) failed: %v", err)
	}
	warmGraphDur := time.Since(warmStart)
	verifyLeafEditReuseKeys(t, baseReuseKeys, graphResp2.GetSnapshot().GetPreview().GetNodes(), warmGraphDur)

	// Optionally run StartBuild and verify outputs only when explicitly opted in.
	if !paths.runStart {
		// Restore original workspace rev and cancel planned runs cleanly so child workers drain.
		cancelPlannedRun(t, ctx, client, graphResp2.GetSnapshot().GetRunId())
		cancelPlannedRun(t, ctx, client, graphSnap.GetRunId())
		cancelPlannedRun(t, ctx, client, wholeSnap.GetRunId())
		t.Logf("planner validation complete (set SW_OS_PRODUCTION_BOARD_RUN_START=1 to run StartBuild)")
		return
	}

	// Restore rev 1 before starting the chosen mode and verify terminal outputs.
	saveProductionWorkspace(t, ctx, parentEngine, wsKey, ws)
	cancelPlannedRun(t, ctx, client, graphResp2.GetSnapshot().GetRunId())
	targetSnap := wholeSnap
	if paths.startMode == "graph" {
		cancelPlannedRun(t, ctx, client, wholeSnap.GetRunId())
		targetSnap = graphSnap
	} else {
		cancelPlannedRun(t, ctx, client, graphSnap.GetRunId())
	}
	runProductionStartAndVerify(t, ctx, client, parentWS, targetSnap, wsKey+"/images")
}

// resolveProductionBoardPaths validates read-only reference and private scratch paths.
func resolveProductionBoardPaths(t *testing.T) productionBoardPaths {
	// Resolve defaults under $HOME/build without ever allowing scratch to overlap refDir.
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	refDir := strings.TrimSpace(os.Getenv("SW_OS_PRODUCTION_BOARD_REF"))
	if refDir == "" {
		refDir = filepath.Join(home, "build", "skiffos-full-01ma72")
	}
	scratchDir := strings.TrimSpace(os.Getenv("SW_OS_PRODUCTION_BOARD_SCRATCH"))
	if scratchDir == "" {
		scratchDir = filepath.Join(home, "build", "skiffos-service-01ma72")
	}
	refClean := filepath.Clean(refDir)
	scratchClean := filepath.Clean(scratchDir)
	if !filepath.IsAbs(refClean) || !filepath.IsAbs(scratchClean) || scratchClean == "/" {
		t.Fatalf("invalid ref=%q or scratch=%q", refClean, scratchClean)
	}
	if scratchClean == refClean || strings.HasPrefix(scratchClean, refClean+string(filepath.Separator)) {
		t.Fatalf("private scratch %q must never overlap read-only reference %q", scratchClean, refClean)
	}

	// Confirm every required read-only reference input exists before booting Spacewave.
	p := productionBoardPaths{
		refDir:       refClean,
		scratchDir:   scratchClean,
		toolRootDir:  filepath.Join(refClean, "toolroot"),
		skiffDir:     filepath.Join(refClean, "detached", "skiffos"),
		dlDir:        filepath.Join(refClean, "detached", "dl"),
		refCfgPath:   filepath.Join(refClean, "detached", "reference.config"),
		refShowPath:  filepath.Join(refClean, "detached", "show-info.json"),
		runStart:     strings.TrimSpace(os.Getenv("SW_OS_PRODUCTION_BOARD_RUN_START")) == "1",
		startMode:    strings.TrimSpace(os.Getenv("SW_OS_PRODUCTION_BOARD_START_MODE")),
		cachedDigest: strings.TrimSpace(os.Getenv("SW_OS_PRODUCTION_BOARD_TOOLROOT_DIGEST")),
	}
	for _, check := range []string{p.toolRootDir, p.skiffDir, p.dlDir, p.refCfgPath, p.refShowPath} {
		if _, err := os.Stat(check); err != nil {
			t.Fatalf("missing read-only reference path %s: %v", check, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(p.scratchDir, "tmp"), 0o755); err != nil {
		t.Fatalf("create private scratch tmp: %v", err)
	}
	return p
}

// loadReferenceShowInfoPackages parses the sorted package names from refShowPath.
func loadReferenceShowInfoPackages(t *testing.T, refShowPath string) []string {
	// Decode the reference Buildroot show-info JSON map and return sorted package names.
	t.Helper()
	raw, err := os.ReadFile(refShowPath)
	if err != nil {
		t.Fatalf("read reference show-info %s: %v", refShowPath, err)
	}

	// Only top-level keys identify packages. Leave the package metadata in place.
	var parser fastjson.Parser
	root, err := parser.ParseBytes(raw)
	if err != nil {
		t.Fatalf("parse reference show-info %s: %v", refShowPath, err)
	}
	packages, err := root.Object()
	if err != nil {
		t.Fatalf("reference show-info %s must be an object: %v", refShowPath, err)
	}

	// Copy the keys out of the parser before sorting.
	pkgs := make([]string, 0, packages.Len())
	packages.Visit(func(name []byte, _ *fastjson.Value) {
		pkgs = append(pkgs, string(name))
	})
	slices.Sort(pkgs)
	if len(pkgs) != 216 {
		t.Fatalf("expected 216 reference packages in %s, got %d", refShowPath, len(pkgs))
	}
	return pkgs
}

// rewriteReferenceBoardConfig rewrites host-local SkiffOS paths embedded in
// detached/reference.config to sandbox-internal /tmp/in/skiffos and /tmp/work/ccache.
func rewriteReferenceBoardConfig(raw []byte) []byte {
	// Infer the host SkiffOS prefix from BR2_EXTERNAL_SKIFFOS_PATH.
	var prefix string
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimSpace(line)
		if val, ok := strings.CutPrefix(trimmed, `BR2_EXTERNAL_SKIFFOS_PATH="`); ok {
			val = strings.TrimSuffix(val, `"`)
			if idx := strings.Index(val, "/configs-base/pre/buildroot_ext"); idx > 0 {
				prefix = val[:idx]
				break
			}
		}
	}

	// Rewrite embedded host prefix and ccache directory to sandbox-internal paths.
	var out strings.Builder
	out.Grow(len(raw))
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(trimmed, "BR2_CCACHE_DIR=") {
			out.WriteString(`BR2_CCACHE_DIR="/tmp/work/ccache"` + "\n")
			continue
		}
		if prefix != "" {
			trimmed = strings.ReplaceAll(trimmed, prefix, "/tmp/in/skiffos")
		}
		trimmed = strings.ReplaceAll(trimmed, "/workspaces/.config_skiffos//", "/workspaces/.config_skiffos/")
		out.WriteString(trimmed)
		out.WriteByte('\n')
	}
	return []byte(out.String())
}

// toggleLeafSymbolInConfig flips one leaf package sub-option
// (BR2_PACKAGE_ETHTOOL_PRETTY_PRINT) to verify BuildConfigPins preserves all
// other 215 package reuse keys after real Buildroot olddefconfig.
func toggleLeafSymbolInConfig(cfg []byte) []byte {
	// Toggle BR2_PACKAGE_ETHTOOL_PRETTY_PRINT in place without touching any global symbol.
	if bytes.Contains(cfg, []byte("BR2_PACKAGE_ETHTOOL_PRETTY_PRINT=y")) {
		return bytes.Replace(cfg, []byte("BR2_PACKAGE_ETHTOOL_PRETTY_PRINT=y"), []byte("# BR2_PACKAGE_ETHTOOL_PRETTY_PRINT is not set"), 1)
	}
	return append(slices.Clone(cfg), []byte("BR2_PACKAGE_ETHTOOL_PRETTY_PRINT=y\n")...)
}

// mountProductionBoardService mounts Space 01ma72avpxsrv258dne8q9nbqb on
// provider_local and registers the real production OSBuildService with zero
// test-only overrides.
func mountProductionBoardService(
	t *testing.T,
	ctx context.Context,
	tb *testbed.Testbed,
	toolRoot *os_build.ToolRoot,
) (space.SpaceSharedObjectBody, os_build_service.SRPCOSBuildServiceClient) {
	// Register Spacewave provider_local and space sobject controllers on tb.Bus.
	t.Helper()
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world_optypes.NewFactory(tb.Bus))
	_, provRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
	}), nil)
	if err != nil {
		t.Fatalf("start provider_local: %v", err)
	}
	t.Cleanup(provRef.Release)
	_, bodyRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		t.Fatalf("start space_sobject: %v", err)
	}
	t.Cleanup(bodyRef.Release)

	// Create and mount Space 01ma72avpxsrv258dne8q9nbqb under a fresh local account.
	accID := "prod-board-acc-" + ulid.NewULID()
	provAcc, relAcc, err := provider.ExCreateProviderAccount(ctx, tb.Bus, "local", accID, false, nil)
	if err != nil {
		t.Fatalf("ExCreateProviderAccount: %v", err)
	}
	t.Cleanup(relAcc)
	soFeat, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		t.Fatalf("GetSharedObjectProviderAccountFeature: %v", err)
	}
	meta, err := space.NewSharedObjectMeta("skiffos-prod-board")
	if err != nil {
		t.Fatalf("NewSharedObjectMeta: %v", err)
	}
	parentRef, err := soFeat.CreateSharedObject(ctx, productionBoardSkiffOSSpaceID, meta, sobject.OwnerTypeAccount, accID)
	if err != nil {
		t.Fatalf("CreateSharedObject(%s): %v", productionBoardSkiffOSSpaceID, err)
	}
	mountedParent, relParent, err := space.ExMountSpaceSoBody(ctx, tb.Bus, parentRef, false, nil)
	if err != nil {
		t.Fatalf("ExMountSpaceSoBody(%s): %v", productionBoardSkiffOSSpaceID, err)
	}
	t.Cleanup(relParent.Release)

	// Register the real production OSBuildService using trusted system bwrap and DevicePolicyGate.
	policy := &device_policy.DevicePolicy{
		ServedSpace: []*device_policy.ServedSpace{{SpaceId: productionBoardSkiffOSSpaceID}},
	}
	consent := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy { return policy },
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	bwrapRT := sandbox_bwrap.NewRuntime("", consent)
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               bwrapRT,
			Consent:               consent,
			ToolRoot:              toolRoot,
			DefaultBuildEnvDigest: toolRoot.Digest,
		}),
	)
	t.Cleanup(unreg)

	// Construct the SpaceResource mux and SRPC client bound to the mounted Space.
	parentBody := mountedParent.GetSharedObjectBody()
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, parentBody, tb.Volume.GetPeerID().String())
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))))
	return parentBody, client
}

// importSkiffOSDirIntoWorld streams a SkiffOS checkout directory into a Space
// World UnixFS object preserving validated root_overlay/ guest symlinks
// (including systemd /dev/null masks) and safe relative links without following
// host symlinks.
func importSkiffOSDirIntoWorld(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	objKey string,
	diskDir string,
) string {
	// Import the SkiffOS directory via StoreSkiffOSSourceDirAsUnixFS.
	t.Helper()
	start := time.Now()
	ts := time.Unix(1700000000, 0).UTC()
	ref, err := os_build.StoreSkiffOSSourceDirAsUnixFS(ctx, eng, objKey, diskDir, ts)
	if err != nil {
		t.Fatalf("import skiffos %s -> %s: %v", diskDir, objKey, err)
	}
	rootStr := ref.MarshalString()
	t.Logf("imported %s into %s (ref=%s) in %s", diskDir, objKey, rootStr[:16], time.Since(start).Round(time.Millisecond))
	return rootStr
}

// importDiskDirIntoWorld streams diskDir into a Space World UnixFS object using
// strict relative symlink transport and returns its canonical immutable BlockRef string.
func importDiskDirIntoWorld(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	objKey string,
	diskDir string,
) string {
	// Stream diskDir via StoreDirAsUnixFS (preserving safe relative links).
	t.Helper()
	start := time.Now()
	ts := time.Unix(1700000000, 0).UTC()
	ref, err := os_build.StoreDirAsUnixFS(ctx, eng, objKey, diskDir, ts)
	if err != nil {
		t.Fatalf("import %s -> %s: %v", diskDir, objKey, err)
	}
	rootStr := ref.MarshalString()
	t.Logf("imported %s into %s (ref=%s) in %s", diskDir, objKey, rootStr[:16], time.Since(start).Round(time.Millisecond))
	return rootStr
}

// importMapFSIntoWorld stores an in-memory MapFS into a Space World UnixFS object.
func importMapFSIntoWorld(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	objKey string,
	fsys fstest.MapFS,
) string {
	// Store the MapFS tree and tag its World object type in one transaction.
	t.Helper()
	var rootStr string
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, ref, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
			return unixfs_block.CreateFromFS(ctx, bcs, fsys, timestamp.New(time.Unix(1700000000, 0).UTC()))
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, ws, objKey, unixfs_world.FSNodeTypeID); err != nil {
			return err
		}
		rootStr = ref.GetRootRef().MarshalString()
		return nil
	})
	if err != nil {
		t.Fatalf("import MapFS -> %s: %v", objKey, err)
	}
	return rootStr
}

// seedProductionBuilderDevice stores an approved bwrap Forge Worker Device in parentEngine.
func seedProductionBuilderDevice(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	peerID string,
	devKey string,
	workerKey string,
) {
	// Persist the approved Device advertising 4000 mCPU / 16 GiB bwrap capacity.
	t.Helper()
	dev := &s4wave_device.Device{
		PeerId:     peerID,
		Label:      "thumper-prod-builder",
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
					MemoryBytes:     16 << 30,
					Backends:        []string{forge_sandbox.BackendBwrap},
				},
			},
		},
	}
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, devKey, func(bcs *block.Cursor) error {
			bcs.SetBlock(dev, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, devKey, s4wave_device.DeviceTypeID)
	})
	if err != nil {
		t.Fatalf("seed device %s: %v", devKey, err)
	}
}

// saveProductionWorkspace persists ws at wsKey in parentEngine.
func saveProductionWorkspace(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	wsKey string,
	ws *os_workspace.SkiffOSWorkspace,
) {
	// Create or replace the SkiffOSWorkspace World object with canonical BaseRevisionDigest.
	t.Helper()
	next := ws.CloneVT()
	next.BaseRevisionDigest = next.CanonicalDigest()
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, w world.WorldState) error {
		existing, exists, err := w.GetObject(ctx, wsKey)
		world.ReleaseObjectState(existing)
		if err != nil {
			return err
		}
		if !exists {
			obj, _, err := world.CreateWorldObject(ctx, w, wsKey, func(bcs *block.Cursor) error {
				bcs.SetBlock(next, true)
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
			bcs.SetBlock(next, true)
			return nil
		})
		return err
	})
	if err != nil {
		t.Fatalf("save workspace %s: %v", wsKey, err)
	}
}

// verifyWholePlanInChildSpace opens the disposable child Space and validates the
// whole-build BuildRunRecord and materialized inputs (skiffos, dl, pkg-tree-0, cfg).
func verifyWholePlanInChildSpace(
	t *testing.T,
	ctx context.Context,
	tb *testbed.Testbed,
	parentEngineID string,
	snap *os_build_service.BuildRunSnapshot,
) {
	// Assert RUN_PHASE_PLANNED and isolated disposable child Space identity.
	t.Helper()
	if snap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_PLANNED {
		t.Fatalf("whole plan phase=%s, want RUN_PHASE_PLANNED", snap.GetPhase())
	}
	if snap.GetChildSpaceId() == "" || snap.GetChildSpaceId() == productionBoardSkiffOSSpaceID {
		t.Fatalf("invalid disposable child space ID %q", snap.GetChildSpaceId())
	}

	// Open child Space read-only and verify BuildRunRecord steps and materialized inputs.
	childWS := openProductionChildWorldState(t, ctx, tb, parentEngineID, snap.GetChildSpaceId())
	rec := loadProductionBuildRunRecord(t, ctx, childWS, snap.GetRunId())
	stepNames := make([]string, 0, len(rec.GetSteps()))
	for _, s := range rec.GetSteps() {
		stepNames = append(stepNames, s.GetName())
	}
	if !slices.Equal(stepNames, []string{"solve", "compile", "assemble"}) {
		t.Fatalf("whole steps=%v, want [solve compile assemble]", stepNames)
	}
	for _, objKey := range []string{"os-build/input/skiffos", "os-build/input/dl", "os-build/input/pkg-tree-0", "os-build/input/cfg"} {
		assertChildObjectExists(t, ctx, childWS, objKey)
	}

	// Inspect composed buildroot.config and record any cross-team cfg-compose findings.
	cfgBytes := readChildUnixFSFile(t, ctx, childWS, "os-build/input/cfg", "buildroot.config")
	if strings.Contains(string(cfgBytes), "/home/") {
		t.Fatalf("composed child buildroot.config leaked host /home/ path")
	}
	if !strings.Contains(string(cfgBytes), `BR2_EXTERNAL_SKIFFOS_PATH="/tmp/in/skiffos/configs-base/pre/buildroot_ext"`) {
		t.Fatalf("composed child buildroot.config missing sandbox BR2_EXTERNAL_SKIFFOS_PATH")
	}
	if hasChildUnixFSFile(ctx, childWS, "os-build/input/cfg", "linux.config") && !hasChildUnixFSFile(ctx, childWS, "os-build/input/cfg", "linux.fragment") {
		t.Logf("NOTE (cross-team PP4 in cfg-compose.go): child cfg contains linux.config instead of linux.fragment")
	}
}

// verifyGraphPlanMatchesReference verifies the 216-package show-info match,
// BuildRunRecord step count (217), materialized cfg-resolved, and per-package
// sliced pkg-dl UnixFS objects inside the disposable child Space.
func verifyGraphPlanMatchesReference(
	t *testing.T,
	ctx context.Context,
	tb *testbed.Testbed,
	parentEngineID string,
	snap *os_build_service.BuildRunSnapshot,
	refPkgs []string,
) map[string]string {
	// Verify every package name in Preview.Nodes matches the 216-package reference exactly.
	t.Helper()
	if snap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_PLANNED {
		t.Fatalf("graph plan phase=%s, want RUN_PHASE_PLANNED", snap.GetPhase())
	}
	nodes := snap.GetPreview().GetNodes()
	gotPkgs := make([]string, 0, len(nodes))
	reuseKeys := make(map[string]string, len(nodes))
	for _, n := range nodes {
		gotPkgs = append(gotPkgs, n.GetName())
		if n.GetReuseKey() == "" {
			t.Fatalf("package %q missing ReuseKey in PreviewNode", n.GetName())
		}
		reuseKeys[n.GetName()] = n.GetReuseKey()
	}
	slices.Sort(gotPkgs)
	if !slices.Equal(gotPkgs, refPkgs) {
		t.Fatalf("graph packages count=%d (want %d): diff=%s", len(gotPkgs), len(refPkgs), diffSortedSlices(refPkgs, gotPkgs))
	}
	if int(snap.GetPreview().GetBuildCount()) != len(refPkgs) || snap.GetPreview().GetReuseCount() != 0 {
		t.Fatalf("cold graph preview build=%d reuse=%d, want %d/0", snap.GetPreview().GetBuildCount(), snap.GetPreview().GetReuseCount(), len(refPkgs))
	}

	// Verify BuildRunRecord has all 216 package steps + assemble, cfg-resolved, and pkg-dl slices.
	childWS := openProductionChildWorldState(t, ctx, tb, parentEngineID, snap.GetChildSpaceId())
	rec := loadProductionBuildRunRecord(t, ctx, childWS, snap.GetRunId())
	if len(rec.GetSteps()) != len(refPkgs)+1 {
		t.Fatalf("graph BuildRunRecord steps=%d, want %d", len(rec.GetSteps()), len(refPkgs)+1)
	}
	assertChildObjectExists(t, ctx, childWS, "os-build/input/cfg-resolved")
	resolvedCfg := readChildUnixFSFile(t, ctx, childWS, "os-build/input/cfg-resolved", "buildroot.config")
	if !strings.Contains(string(resolvedCfg), "BR2_PER_PACKAGE_DIRECTORIES=y") {
		t.Fatalf("expected olddefconfig resolved.config in graph mode to enable BR2_PER_PACKAGE_DIRECTORIES=y")
	}
	if strings.Contains(string(resolvedCfg), "/home/") {
		t.Fatalf("resolved.config in graph mode leaked host /home/ path")
	}
	if !strings.Contains(string(resolvedCfg), `BR2_EXTERNAL_SKIFFOS_PATH="/tmp/in/skiffos/configs-base/pre/buildroot_ext"`) {
		t.Fatalf("resolved.config in graph mode missing sandbox BR2_EXTERNAL_SKIFFOS_PATH")
	}
	if !strings.Contains(string(resolvedCfg), `BR2_CCACHE_DIR="/tmp/work/ccache"`) {
		t.Fatalf("resolved.config in graph mode missing BR2_CCACHE_DIR=/tmp/work/ccache")
	}

	// Count materialized per-package pkg-dl slices and confirm each slice is tightly scoped.
	var pkgDLKeys []string
	iter := childWS.IterateObjects(ctx, "os-build/input/pkg-dl/", false)
	for iter.Next() {
		pkgDLKeys = append(pkgDLKeys, iter.Key())
	}
	iterErr := iter.Err()
	iter.Close()
	if iterErr != nil {
		t.Fatalf("iterate pkg-dl keys: %v", iterErr)
	}
	if len(pkgDLKeys) < 150 {
		t.Fatalf("expected per-package sliced dl objects (>=150 unique archive sets), got %d", len(pkgDLKeys))
	}
	sampleFiles := listChildUnixFSFiles(t, ctx, childWS, pkgDLKeys[0])
	if len(sampleFiles) == 0 || len(sampleFiles) > 5 {
		t.Fatalf("expected tightly scoped per-package dl slice at %s, got %d files: %v", pkgDLKeys[0], len(sampleFiles), sampleFiles)
	}
	t.Logf("verified %d per-package sliced pkg-dl UnixFS trees (sample %s -> %v)", len(pkgDLKeys), pkgDLKeys[0], sampleFiles)
	return reuseKeys
}

// verifyLeafEditReuseKeys confirms toggling one leaf package symbol changes only
// that package's ReuseKey while preserving the other 215 packages' ReuseKeys.
func verifyLeafEditReuseKeys(
	t *testing.T,
	baseReuseKeys map[string]string,
	nodes []*os_build_service.PreviewNode,
	warmDur time.Duration,
) {
	// Compare ReuseKey per package against the cold baseline.
	t.Helper()
	var changed []string
	for _, n := range nodes {
		if baseReuseKeys[n.GetName()] != n.GetReuseKey() {
			changed = append(changed, n.GetName())
		}
	}
	slices.Sort(changed)
	t.Logf("GRAPH PlanBuild (warm leaf edit) passed in %s: changed_pkgs=%v unchanged=%d", warmDur.Round(time.Millisecond), changed, len(nodes)-len(changed))
	if !slices.Equal(changed, []string{"ethtool"}) {
		t.Fatalf("expected only [ethtool] ReuseKey to change on BR2_PACKAGE_ETHTOOL_PRETTY_PRINT edit, got %v", changed)
	}
}

// cancelPlannedRun cancels an unstarted planned run cleanly so child Space workers release.
func cancelPlannedRun(
	t *testing.T,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	runID string,
) {
	t.Helper()
	if _, err := client.CancelBuildRun(ctx, &os_build_service.CancelBuildRunRequest{
		RunId:  runID,
		Reason: "planner validation complete",
	}); err != nil {
		t.Fatalf("CancelBuildRun(%s): %v", runID, err)
	}
}

// runProductionStartAndVerify starts the selected planned run, watches it to
// terminal RUN_PHASE_SUCCEEDED, verifies artifacts, and promotes to promoteTarget.
func runProductionStartAndVerify(
	t *testing.T,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	parentWS world.WorldState,
	snap *os_build_service.BuildRunSnapshot,
	promoteTarget string,
) {
	// Submit the frozen plan and stream WatchBuildRun until terminal state.
	t.Helper()
	start := time.Now()
	if _, err := client.StartBuild(ctx, &os_build_service.StartBuildRequest{
		RunId:      snap.GetRunId(),
		PlanDigest: snap.GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(%s): %v", snap.GetRunId(), err)
	}
	term := drainWatchToTerminal(t, ctx, client, &os_build_service.WatchBuildRunRequest{RunId: snap.GetRunId()})
	t.Logf("StartBuild(%s) finished in %s: phase=%s verified=%v reason=%s",
		snap.GetRunId(),
		time.Since(start).Round(time.Second),
		term.GetPhase(),
		term.GetOutputsVerified(),
		term.GetFailureReason(),
	)
	if term.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !term.GetOutputsVerified() {
		t.Fatalf("production StartBuild failed: phase=%s verified=%v reason=%s", term.GetPhase(), term.GetOutputsVerified(), term.GetFailureReason())
	}

	// Inspect and promote the verified images tree into parent Space.
	inspect, err := client.InspectArtifactTree(ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        snap.GetRunId(),
		ChildSpaceId: snap.GetChildSpaceId(),
		ArtifactName: "images",
	})
	if err != nil || !inspect.GetVerified() {
		t.Fatalf("InspectArtifactTree(images): verified=%v err=%v", inspect.GetVerified(), err)
	}
	if _, err := client.PromoteArtifact(ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           snap.GetRunId(),
		ChildSpaceId:    snap.GetChildSpaceId(),
		ArtifactName:    "images",
		TargetObjectKey: promoteTarget,
	}); err != nil {
		t.Fatalf("PromoteArtifact(%s): %v", promoteTarget, err)
	}
	assertChildObjectExists(t, ctx, parentWS, promoteTarget)
}

// openProductionChildWorldState mounts childSpaceID read-only via SpacewaveSubSpaceProvisioner.
func openProductionChildWorldState(
	t *testing.T,
	ctx context.Context,
	tb *testbed.Testbed,
	parentEngineID string,
	childSpaceID string,
) world.WorldState {
	t.Helper()
	prov := os_build_service.NewSpacewaveSubSpaceProvisioner(tb.Logger, tb.Bus, parentEngineID, nil, nil)
	child, release, err := prov.OpenRunSpace(ctx, childSpaceID)
	if err != nil {
		t.Fatalf("OpenRunSpace(%s): %v", childSpaceID, err)
	}
	t.Cleanup(release)
	return child.WorldState
}

// loadProductionBuildRunRecord unmarshals BuildRunRecord from childWS.
func loadProductionBuildRunRecord(
	t *testing.T,
	ctx context.Context,
	childWS world.WorldState,
	runID string,
) *os_build_service.BuildRunRecord {
	t.Helper()
	obj, exists, err := childWS.GetObject(ctx, "os/build/run/"+runID)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("GetObject(os/build/run/%s): exists=%v err=%v", runID, exists, err)
	}
	var rec *os_build_service.BuildRunRecord
	if _, _, err := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		rec, uerr = block.UnmarshalBlock[os_build_service.BuildRunRecord](ctx, bcs)
		return uerr
	}); err != nil {
		t.Fatalf("UnmarshalBlock(BuildRunRecord): %v", err)
	}
	return rec
}

// assertChildObjectExists verifies objKey exists in ws.
func assertChildObjectExists(t *testing.T, ctx context.Context, ws world.WorldState, objKey string) {
	t.Helper()
	obj, exists, err := ws.GetObject(ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("expected World object %q: exists=%v err=%v", objKey, exists, err)
	}
}

// readChildUnixFSFile reads relPath from UnixFS World object objKey.
func readChildUnixFSFile(t *testing.T, ctx context.Context, ws world.WorldState, objKey, relPath string) []byte {
	t.Helper()
	data, ok, err := tryReadChildUnixFSFile(ctx, ws, objKey, relPath)
	if err != nil || !ok {
		t.Fatalf("read %s:%s failed: ok=%v err=%v", objKey, relPath, ok, err)
	}
	return data
}

// hasChildUnixFSFile reports whether relPath exists inside UnixFS World object objKey.
func hasChildUnixFSFile(ctx context.Context, ws world.WorldState, objKey, relPath string) bool {
	_, ok, err := tryReadChildUnixFSFile(ctx, ws, objKey, relPath)
	return err == nil && ok
}

// tryReadChildUnixFSFile reads relPath from a UnixFS World object if present.
func tryReadChildUnixFSFile(ctx context.Context, ws world.WorldState, objKey, relPath string) ([]byte, bool, error) {
	// Resolve the UnixFS object root ref and open relPath via unixfs_iofs.
	obj, exists, err := ws.GetObject(ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		return nil, false, err
	}
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, false, err
	}
	var out []byte
	var found bool
	err = ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		inCs := cs.Clone()
		inCs.SetRootRef(rootRef.GetRootRef())
		fsCursor := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, inCs, nil)
		handle, herr := unixfs.NewFSHandle(fsCursor)
		if herr != nil {
			fsCursor.Release()
			return herr
		}
		defer handle.Release()
		data, rerr := fs.ReadFile(unixfs_iofs.NewFS(ctx, handle), relPath)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				return nil
			}
			return rerr
		}
		out = data
		found = true
		return nil
	})
	return out, found, err
}

// listChildUnixFSFiles returns sorted relative file paths inside UnixFS World object objKey.
func listChildUnixFSFiles(t *testing.T, ctx context.Context, ws world.WorldState, objKey string) []string {
	// Walk the UnixFS directory tree read-only via unixfs_iofs.
	t.Helper()
	obj, exists, err := ws.GetObject(ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("GetObject(%s): exists=%v err=%v", objKey, exists, err)
	}
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("GetRootRef(%s): %v", objKey, err)
	}
	var files []string
	err = ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		inCs := cs.Clone()
		inCs.SetRootRef(rootRef.GetRootRef())
		fsCursor := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, inCs, nil)
		handle, herr := unixfs.NewFSHandle(fsCursor)
		if herr != nil {
			fsCursor.Release()
			return herr
		}
		defer handle.Release()
		return fs.WalkDir(unixfs_iofs.NewFS(ctx, handle), ".", func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return werr
			}
			files = append(files, p)
			return nil
		})
	})
	if err != nil {
		t.Fatalf("listChildUnixFSFiles(%s): %v", objKey, err)
	}
	slices.Sort(files)
	return files
}

// diffSortedSlices formats missing and extra entries between want and got.
func diffSortedSlices(want, got []string) string {
	// Partition sorted sets into missing and extra elements for diagnostics.
	wantSet := make(map[string]struct{}, len(want))
	for _, w := range want {
		wantSet[w] = struct{}{}
	}
	gotSet := make(map[string]struct{}, len(got))
	for _, g := range got {
		gotSet[g] = struct{}{}
	}
	var missing, extra []string
	for _, w := range want {
		if _, ok := gotSet[w]; !ok {
			missing = append(missing, w)
		}
	}
	for _, g := range got {
		if _, ok := wantSet[g]; !ok {
			extra = append(extra, g)
		}
	}
	return "missing=" + strings.Join(missing, ",") + " extra=" + strings.Join(extra, ",")
}
