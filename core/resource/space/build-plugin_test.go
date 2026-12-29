package resource_space

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	"github.com/s4wave/spacewave/core/sobject"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/s4wave/spacewave/testbed"
)

// TestQueueSpacePluginBuild checks the public RPC's Job, device binding, and immutable input.
func TestQueueSpacePluginBuild(t *testing.T) {
	// Start a testbed with a build device and pin its source root.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	peer := tb.Volume.GetPeerID()
	request := setupPluginBuildSource(t, tb, peer)
	root, _, err := world.LookupRootRef(ctx, tb.Engine, request.GetSourceKey())
	if err != nil {
		t.Fatal(err)
	}

	// Mount the Space Resource as the submitting Session and queue the build.
	body := &spaceResourceChatBody{engine: tb.Engine, engineID: tb.EngineID, bucketID: tb.EngineBucketID}
	resource := NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, peer.String())
	client := s4wave_space.NewSRPCSpaceResourceServiceClient(spaceResourceClient(t, resource.GetMux()))
	response, err := client.BuildSpacePlugin(ctx, request)
	if err != nil {
		t.Fatal(err)
	}

	// The Job carries the selected Worker and peer and belongs to the Cluster.
	job, err := forge_job.LookupJobBody(ctx, tb.WorldState, response.GetJobKey())
	if err != nil {
		t.Fatal(err)
	}
	if job.GetPlacement().GetWorkerObjectKey() != "workers/build" || job.GetPlacement().GetPeerId() != peer.String() {
		t.Fatal("queued job lost its selected device")
	}
	assigned, err := forge_cluster.CheckClusterHasJob(ctx, tb.WorldState, "clusters/build", response.GetJobKey())
	if err != nil || !assigned {
		t.Fatalf("job is not assigned to its cluster: %v", err)
	}

	// The single Task inherits the placement and pins the exact source.
	task, err := forge_task.LookupTaskBody(ctx, tb.WorldState, response.GetTaskKey())
	if err != nil {
		t.Fatal(err)
	}
	if !task.GetPlacement().EqualVT(job.GetPlacement()) {
		t.Fatal("queued task lost its selected device")
	}
	target, _, err := forge_task.LookupTaskTarget(ctx, tb.WorldState, response.GetTaskKey())
	if err != nil {
		t.Fatal(err)
	}
	input := target.GetInputs()[0].GetValue().GetWorldObjectSnapshot()
	if target.GetInputs()[0].GetName() != "source" || !input.GetRootRef().EqualVT(root) {
		t.Fatal("queued task did not pin the exact source")
	}

	// The Task config carries the requested platform and capacity.
	var config space_exec.PluginBuildConfig
	if err := config.UnmarshalJSON(target.GetExec().GetController().GetConfig()); err != nil {
		t.Fatal(err)
	}
	if config.GetPlatformId() != "desktop/linux/amd64" || config.GetMilliCpu() != 1000 || config.GetMemoryBytes() != 1<<30 {
		t.Fatalf("queued task config lost its platform or capacity: %v", &config)
	}

	// Invalid selections and anonymous submissions cannot enqueue executable work.
	assertPluginBuildRejected(t, client, request, "a non-device build target", func(bad *s4wave_space.BuildSpacePluginRequest) {
		bad.DeviceKey = request.SourceKey
	})
	assertPluginBuildRejected(t, client, request, "a platform the device cannot run", func(bad *s4wave_space.BuildSpacePluginRequest) {
		bad.PlatformId = "desktop/darwin/arm64"
	})
	assertPluginBuildRejected(t, client, request, "a build without an explicit capacity request", func(bad *s4wave_space.BuildSpacePluginRequest) {
		bad.MemoryBytes = 0
	})
	assertPluginBuildRejected(t, client, request, "a build the worker cannot hold", func(bad *s4wave_space.BuildSpacePluginRequest) {
		bad.MilliCpu = 1 << 40
	})
	assertPluginBuildRejected(t, client, request, "a cluster without the selected worker", func(bad *s4wave_space.BuildSpacePluginRequest) {
		bad.ClusterKey = "clusters/other"
	})
	anonymous := NewSpaceResource(tb.Logger, tb.Bus, body)
	if _, err := anonymous.BuildSpacePlugin(ctx, request); err == nil {
		t.Fatal("accepted an anonymous build")
	}
}

// assertPluginBuildRejected checks the RPC rejects a copy of request altered by mutate.
func assertPluginBuildRejected(t *testing.T, client s4wave_space.SRPCSpaceResourceServiceClient, request *s4wave_space.BuildSpacePluginRequest, what string, mutate func(*s4wave_space.BuildSpacePluginRequest)) {
	// Alter a copy so the shared request stays valid.
	t.Helper()
	bad := request.CloneVT()
	mutate(bad)

	// Submit it and require an error.
	if _, err := client.BuildSpacePlugin(t.Context(), bad); err == nil {
		t.Fatalf("accepted %s", what)
	}
}

// setupPluginBuildSource creates a source tree and a granted local build device.
func setupPluginBuildSource(t *testing.T, tb *testbed.Testbed, peer peer.ID) *s4wave_space.BuildSpacePluginRequest {
	// Create the empty source directory.
	t.Helper()
	ctx := t.Context()
	const sourceKey = "projects/colors"
	const deviceKey = "devices/build"
	const workerKey = "workers/build"
	const clusterKey = "clusters/build"
	_, _, err := unixfs_world.FsInit(ctx, tb.WorldState, peer, sourceKey,
		unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Register the Device, its Worker, and the Cluster that groups the Worker.
	createPluginBuildWorker(t, tb, peer, workerKey)
	writePluginBuildDevice(t, tb, peer, deviceKey, workerKey)
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, clusterKey, "build", peer, peer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, clusterKey, workerKey, peer); err != nil {
		t.Fatal(err)
	}

	// Observe the Worker's capacity for the submit-time check.
	admission := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, nil, 0, 0)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: deviceKey, ClaimID: "build"}
	claimed, err := admission.ClaimWorkerCapacity(ctx, workerKey, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.ObserveWorker(ctx, workerKey, ref, claimed.OwnerEpoch, 4000, 8<<30, []string{"docker", forge_sandbox.BackendS4fsNs, forge_sandbox.CapabilityPluginBuildSandbox}, nil); err != nil {
		t.Fatal(err)
	}
	return &s4wave_space.BuildSpacePluginRequest{
		SourceKey: sourceKey, DeviceKey: deviceKey, ManifestId: "space-colors",
		PlatformId: "desktop/linux/amd64", MilliCpu: 1000, MemoryBytes: 1 << 30,
	}
}

// createPluginBuildWorker creates a Forge Worker owned by the peer's keypair.
func createPluginBuildWorker(t *testing.T, tb *testbed.Testbed, peer peer.ID, workerKey string) {
	// Derive the keypair that owns the Worker's assignments.
	t.Helper()
	publicKey, err := peer.ExtractPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	keypair, err := identity.NewKeypair(publicKey, "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Create the Worker in the World.
	_, _, err = forge_worker.CreateWorker(t.Context(), tb.WorldState, workerKey, "build",
		[]*identity.Keypair{keypair}, peer)
	if err != nil {
		t.Fatal(err)
	}
}

// writePluginBuildDevice stores a linux/amd64 Device with an available Forge
// Worker capability linked to workerKey.
func writePluginBuildDevice(t *testing.T, tb *testbed.Testbed, peer peer.ID, deviceKey, workerKey string) {
	// Describe a ready Device whose Worker capability is enabled and granted.
	t.Helper()
	ctx := t.Context()
	device := &s4wave_device.Device{
		PeerId: peer.String(), Label: "Build device",
		Platform:   &s4wave_device.DevicePlatform{Os: "linux", Arch: "amd64"},
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{{
			Id: "worker", Kind: s4wave_device.DeviceCapabilityKindForgeWorker,
			State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			Link:  &s4wave_device.DeviceCapabilityLink{ObjectKey: workerKey, TypeId: forge_worker.WorkerTypeID},
			Policy: &s4wave_device.DeviceCapabilityPolicy{
				LocalPolicyRef: "build/worker", GrantPolicyRef: "space/build/worker",
				LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
				GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
			},
		}},
	}

	// Write the Device object and its type.
	_, _, err := world.AccessWorldObject(ctx, tb.WorldState, deviceKey, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(device, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tb.WorldState, deviceKey, s4wave_device.DeviceTypeID); err != nil {
		t.Fatal(err)
	}
}

// writePluginBuildDeviceWithPlatform stores a Device with custom OS/arch and
// Forge Worker declaration backends for scheduling policy tests.
func writePluginBuildDeviceWithPlatform(
	t *testing.T,
	tb *testbed.Testbed,
	peerID peer.ID,
	deviceKey, workerKey, goOS, goArch string,
	backends []string,
) {
	// Build a session-ready Device with an enabled, allowed Forge Worker capability.
	t.Helper()
	ctx := t.Context()
	device := &s4wave_device.Device{
		PeerId:     peerID.String(),
		Label:      deviceKey,
		Platform:   &s4wave_device.DevicePlatform{Os: goOS, Arch: goArch},
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{{
			Id:    "worker",
			Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
			State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			Link:  &s4wave_device.DeviceCapabilityLink{ObjectKey: workerKey, TypeId: forge_worker.WorkerTypeID},
			Policy: &s4wave_device.DeviceCapabilityPolicy{
				LocalPolicyRef: deviceKey + "/worker",
				GrantPolicyRef: "space/" + deviceKey + "/worker",
				LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
				GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
			},
			WorkerDeclaration: &s4wave_device.ForgeWorkerDeclaration{
				WorkerObjectKey: workerKey,
				MilliCpu:        4000,
				MemoryBytes:     8 << 30,
				Backends:        backends,
			},
		}},
	}
	_, _, err := world.AccessWorldObject(ctx, tb.WorldState, deviceKey, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(device, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tb.WorldState, deviceKey, s4wave_device.DeviceTypeID); err != nil {
		t.Fatal(err)
	}
}

// registerRoutingWorker creates a Worker, links it to clusterKey, registers its
// Device, and observes its WorkerCapacity with the given backends.
func registerRoutingWorker(
	t *testing.T,
	tb *testbed.Testbed,
	peerID peer.ID,
	clusterKey, deviceKey, workerKey, goOS, goArch string,
	backends []string,
) {
	// Create the Worker, Cluster link, and Device record.
	t.Helper()
	ctx := t.Context()
	createPluginBuildWorker(t, tb, peerID, workerKey)
	writePluginBuildDeviceWithPlatform(t, tb, peerID, deviceKey, workerKey, goOS, goArch, backends)
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, clusterKey, workerKey, peerID); err != nil {
		t.Fatal(err)
	}

	// Observe WorkerCapacity so scheduling sees live backend capabilities.
	admission := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, nil, 0, 0)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: deviceKey, ClaimID: workerKey}
	claimed, err := admission.ClaimWorkerCapacity(ctx, workerKey, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.ObserveWorker(ctx, workerKey, ref, claimed.OwnerEpoch, 4000, 8<<30, backends, nil); err != nil {
		t.Fatal(err)
	}
}

// seedTwoFileSpaceApp writes a valid two-file Space app folder at sourceKey.
func seedTwoFileSpaceApp(t *testing.T, tb *testbed.Testbed, sender peer.ID, sourceKey string) {
	// Initialize the directory and copy the two-file Space app sources.
	t.Helper()
	ctx := t.Context()
	if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, sender, sourceKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	obj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	for _, name := range []string{"app.ts", "view.tsx"} {
		data, err := os.ReadFile(filepath.Join("../../../plugin/colors", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := unixfs_world.FsMknodWithContent(ctx, tb.WorldState, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(data)), bytes.NewReader(data), 0o644, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestBuildSpacePluginRoutingAndSandboxPolicy verifies that Forge scheduling
// routes non-block builds and live frontends strictly to sandbox-capable Linux
// Workers, refuses pinning non-block work onto Workers without a sandbox
// runtime (such as macOS), and keeps block-only Space app builds runnable on
// macOS Workers without a sandbox runtime.
func TestBuildSpacePluginRoutingAndSandboxPolicy(t *testing.T) {
	// Start a mounted Space with a macOS (no-sandbox) Worker and a Linux sandbox Worker.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, existing, release := setupSecretSpaceResourceTest(ctx, t)
	defer release()
	ref := existing.space.GetSharedObjectRef()
	shared, mount, err := sobject.ExMountSharedObject(ctx, tb.Bus, ref, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mount.Release()
	sender := shared.GetPeerID()

	const clusterKey = "clusters/routing"
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, clusterKey, "routing", sender, sender); err != nil {
		t.Fatal(err)
	}
	// Register macOS and an unready Linux s4fs-ns Worker (observed without
	// CapabilityPluginBuildSandbox) lexicographically BEFORE devices/z-linux so
	// tie-breaking would pick either broken Worker if scheduling did not require
	// host-verified CapabilityPluginBuildSandbox.
	registerRoutingWorker(t, tb, sender, clusterKey, "devices/a-linux-unready", "workers/linux-unready", "linux", "amd64",
		[]string{"docker", forge_sandbox.BackendS4fsNs})
	registerRoutingWorker(t, tb, sender, clusterKey, "devices/a-macos", "workers/macos", "darwin", "arm64", []string{"docker"})
	registerRoutingWorker(t, tb, sender, clusterKey, "devices/z-linux", "workers/linux", "linux", "amd64",
		[]string{"docker", forge_sandbox.BackendS4fsNs, forge_sandbox.CapabilityPluginBuildSandbox})

	// Seed a non-block bldr.yaml source and a block-only two-file Space app source.
	const nonBlockKey = "projects/non-block"
	if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, sender, nonBlockKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	const spaceAppKey = "apps/colors"
	seedTwoFileSpaceApp(t, tb, sender, spaceAppKey)

	// Mount the SpaceResource client for BuildSpacePlugin and OpenPluginFrontend.
	body := space_sobject.NewSpaceBody(ref, tb.EngineID, tb.EngineBucketID, tb.EngineVolumeID, shared, tb.Engine)
	resource := NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	resources := newSpaceRecordingResourceClient(ctx)
	ctx = resource_server.WithResourceClientContext(ctx, resources)
	client := s4wave_space.NewSRPCSpaceResourceServiceClient(spaceResourceClient(t, resource.GetMux()))

	// 1. Auto-routed non-block JS build skips macOS and places on the Linux sandbox Worker.
	nonBlockJSResp, err := client.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, ManifestId: "space-colors", PlatformId: "js",
		MilliCpu: 1000, MemoryBytes: 1 << 30,
	})
	if err != nil {
		t.Fatalf("auto-routed non-block JS build: %v", err)
	}
	nonBlockJSJob, err := forge_job.LookupJobBody(ctx, tb.WorldState, nonBlockJSResp.GetJobKey())
	if err != nil {
		t.Fatal(err)
	}
	if got := nonBlockJSJob.GetPlacement().GetWorkerObjectKey(); got != "workers/linux" {
		t.Fatalf("non-block JS build routed to %q, want workers/linux", got)
	}

	// 2. Auto-routed native Go build selects the Linux sandbox Worker.
	nativeResp, err := client.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, ManifestId: "space-colors", PlatformId: "desktop/linux/amd64",
		MilliCpu: 1000, MemoryBytes: 1 << 30,
	})
	if err != nil {
		t.Fatalf("auto-routed native build: %v", err)
	}
	nativeJob, err := forge_job.LookupJobBody(ctx, tb.WorldState, nativeResp.GetJobKey())
	if err != nil {
		t.Fatal(err)
	}
	if got := nativeJob.GetPlacement().GetWorkerObjectKey(); got != "workers/linux" {
		t.Fatalf("native build routed to %q, want workers/linux", got)
	}

	// 3. Auto-routed live frontend skips macOS and places on the Linux sandbox Worker.
	feResp, err := client.OpenPluginFrontend(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, ManifestId: "space-colors",
	})
	if err != nil {
		t.Fatalf("auto-routed live frontend: %v", err)
	}
	t.Cleanup(func() { resources.ReleaseResource(feResp.GetResourceId()) })
	feExec, feObj, err := world.LookupObject[forge_execution.Execution](ctx, tb.WorldState, feResp.GetExecutionKey())
	world.ReleaseObjectState(feObj)
	if err != nil {
		t.Fatal(err)
	}
	if got := feExec.GetPlacement().GetWorkerObjectKey(); got != "workers/linux" {
		t.Fatalf("live frontend routed to %q, want workers/linux", got)
	}

	// 4. Explicit non-block build pinned to macOS fails closed with ErrSandboxRuntimeRequired.
	if _, err := client.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, DeviceKey: "devices/a-macos", ManifestId: "space-colors",
		PlatformId: "js", MilliCpu: 1000, MemoryBytes: 1 << 30,
	}); err == nil || !strings.Contains(err.Error(), space_exec.ErrSandboxRuntimeRequired.Error()) {
		t.Fatalf("non-block build on macOS error = %v, want %q", err, space_exec.ErrSandboxRuntimeRequired.Error())
	}

	// 5. Explicit live frontend pinned to macOS fails closed with ErrSandboxRuntimeRequired.
	if _, err := client.OpenPluginFrontend(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, DeviceKey: "devices/a-macos", ManifestId: "space-colors",
	}); err == nil || !strings.Contains(err.Error(), space_exec.ErrSandboxRuntimeRequired.Error()) {
		t.Fatalf("live frontend on macOS error = %v, want %q", err, space_exec.ErrSandboxRuntimeRequired.Error())
	}

	// 5b. Unready Linux Worker declaring raw s4fs-ns without CapabilityPluginBuildSandbox
	// is refused for both non-block builds and live frontends, while block-only builds pass.
	if _, err := client.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, DeviceKey: "devices/a-linux-unready", ManifestId: "space-colors",
		PlatformId: "js", MilliCpu: 1000, MemoryBytes: 1 << 30,
	}); err == nil || !strings.Contains(err.Error(), space_exec.ErrSandboxRuntimeRequired.Error()) {
		t.Fatalf("non-block build on unready Linux worker error = %v, want %q", err, space_exec.ErrSandboxRuntimeRequired.Error())
	}
	if _, err := client.OpenPluginFrontend(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, DeviceKey: "devices/a-linux-unready", ManifestId: "space-colors",
	}); err == nil || !strings.Contains(err.Error(), space_exec.ErrSandboxRuntimeRequired.Error()) {
		t.Fatalf("live frontend on unready Linux worker error = %v, want %q", err, space_exec.ErrSandboxRuntimeRequired.Error())
	}
	if _, err := client.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: spaceAppKey, DeviceKey: "devices/a-linux-unready", ManifestId: "space-colors",
		PlatformId: "js", MilliCpu: 1000, MemoryBytes: 1 << 30,
	}); err != nil {
		t.Fatalf("block-only Space app on unready Linux worker failed: %v", err)
	}

	// 6. Block-only two-file Space app pinned to macOS succeeds without a sandbox runtime.
	appResp, err := client.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: spaceAppKey, DeviceKey: "devices/a-macos", ManifestId: "space-colors",
		PlatformId: "js", MilliCpu: 1000, MemoryBytes: 1 << 30,
	})
	if err != nil {
		t.Fatalf("block-only Space app on macOS failed: %v", err)
	}
	appJob, err := forge_job.LookupJobBody(ctx, tb.WorldState, appResp.GetJobKey())
	if err != nil {
		t.Fatal(err)
	}
	if got := appJob.GetPlacement().GetWorkerObjectKey(); got != "workers/macos" {
		t.Fatalf("block-only Space app placed on %q, want workers/macos", got)
	}

	// 7. In a macOS-only Space, auto-routed non-block builds fail closed while
	// block-only Space apps still route to macOS.
	macOnlyTB, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer macOnlyTB.Release()
	macSender := macOnlyTB.Volume.GetPeerID()
	if _, _, err := forge_cluster.CreateCluster(ctx, macOnlyTB.WorldState, clusterKey, "routing", macSender, macSender); err != nil {
		t.Fatal(err)
	}
	registerRoutingWorker(t, macOnlyTB, macSender, clusterKey, "devices/a-macos", "workers/macos", "darwin", "arm64", []string{"docker"})
	if _, _, err := unixfs_world.FsInit(ctx, macOnlyTB.WorldState, macSender, nonBlockKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	seedTwoFileSpaceApp(t, macOnlyTB, macSender, spaceAppKey)
	macRes := NewSpaceResourceWithSessionPeerID(macOnlyTB.Logger, macOnlyTB.Bus,
		&spaceResourceChatBody{engine: macOnlyTB.Engine, engineID: macOnlyTB.EngineID, bucketID: macOnlyTB.EngineBucketID},
		macSender.String())
	_, err = macRes.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: nonBlockKey, ManifestId: "space-colors", PlatformId: "js",
		MilliCpu: 1000, MemoryBytes: 1 << 30,
	})
	if !errors.Is(err, space_exec.ErrSandboxRuntimeRequired) {
		t.Fatalf("macOS-only auto-routed non-block build err = %v, want ErrSandboxRuntimeRequired", err)
	}
	macAppResp, err := macRes.BuildSpacePlugin(ctx, &s4wave_space.BuildSpacePluginRequest{
		SourceKey: spaceAppKey, ManifestId: "space-colors", PlatformId: "js",
		MilliCpu: 1000, MemoryBytes: 1 << 30,
	})
	if err != nil {
		t.Fatalf("macOS-only auto-routed Space app failed: %v", err)
	}
	macAppJob, err := forge_job.LookupJobBody(ctx, macOnlyTB.WorldState, macAppResp.GetJobKey())
	if err != nil {
		t.Fatal(err)
	}
	if got := macAppJob.GetPlacement().GetWorkerObjectKey(); got != "workers/macos" {
		t.Fatalf("macOS-only Space app placed on %q, want workers/macos", got)
	}
}
