package resource_space

import (
	"cmp"
	"context"
	"io/fs"
	"slices"
	"strings"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_project_validate_check "github.com/s4wave/spacewave/bldr/project/validate/check"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/confparse"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	uuid "github.com/satori/go.uuid"
)

// pluginBuildTaskName identifies the single Task of a plugin build Job.
const pluginBuildTaskName = "build"

// BuildSpacePlugin queues a plugin build as a Forge Job in the Space World.
// The mounted session supplies the sender. When DeviceKey is set, that Device
// is validated; when DeviceKey is empty, Forge selects a capable Device Worker,
// routing non-block builds strictly to Workers advertising an active s4fs-ns or
// kvm-qemu sandbox runtime while allowing block-only builds on any Worker.
func (r *SpaceResource) BuildSpacePlugin(ctx context.Context, req *s4wave_space.BuildSpacePluginRequest) (*s4wave_space.BuildSpacePluginResponse, error) {
	// Open the transaction that commits the Job and its checks together.
	tx, err := r.space.GetWorldEngine().NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Resolve the authorized Device, the pinned source, platform, and Cluster.
	selection, err := r.selectImmutablePluginBuild(ctx, tx, req)
	if err != nil {
		return nil, err
	}

	// The Task retains the source snapshot and build request for the Worker.
	// The mounted Session holds the authority to install plugins in this Space,
	// so a successful build installs as that Session.
	configData, err := (&space_exec.PluginBuildConfig{
		ManifestId:      req.GetManifestId(),
		ConfigPath:      selection.configPath,
		PlatformId:      selection.platformID,
		MilliCpu:        req.GetMilliCpu(),
		MemoryBytes:     req.GetMemoryBytes(),
		InstallerPeerId: selection.sender.String(),
	}).MarshalJSON()
	if err != nil {
		return nil, err
	}
	target := &forge_target.Target{
		Inputs: []*forge_target.Input{{
			Name:      "source",
			InputType: forge_target.InputType_InputType_VALUE,
			Value:     forge_value.NewValueWithWorldObjectSnapshot("source", selection.source),
		}},
		Exec: &forge_target.Exec{
			Controller: &configset_proto.ControllerConfig{Id: space_exec.BuildPluginConfigID, Rev: 1, Config: configData},
		},
		Outputs: []*forge_target.Output{
			{Name: "source", OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: "source"},
			{Name: "manifest", OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: "manifest"},
			{Name: "build-result", OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: "build-result"},
		},
	}

	// Create the Job on the selected Worker and assign it to the Cluster, which
	// assigns its Task to the Cluster's peer.
	jobKey := "plugin-builds/" + uuid.NewV4().String()
	tasks := map[string]*forge_target.Target{pluginBuildTaskName: target}
	job, _, err := forge_job.CreateJobWithTasks(ctx, tx, selection.sender, jobKey, tasks, "", selection.placement, timestamppb.Now())
	world.ReleaseObjectState(job)
	if err != nil {
		return nil, err
	}
	if _, _, err := forge_cluster.AssignJobToCluster(ctx, tx, selection.clusterKey, jobKey, selection.sender); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &s4wave_space.BuildSpacePluginResponse{
		JobKey:  jobKey,
		TaskKey: forge_job.NewJobTaskKey(jobKey, pluginBuildTaskName),
	}, nil
}

// devicePlacement is the mounted Session and the Device Worker that runs its Job.
type devicePlacement struct {
	// sender is the mounted Session that submitted the Job.
	sender peer.ID
	// device is the selected Device.
	device *s4wave_device.Device
	// devicePeer is the Device's authenticated transport identity.
	devicePeer peer.ID
	// placement binds the Job to the Device's Forge Worker.
	placement *forge_worker.Placement
}

// selectDevicePlacement binds a Job from the mounted Session to the Forge
// Worker of the Device at deviceKey.
func (r *SpaceResource) selectDevicePlacement(ctx context.Context, tx world.Tx, deviceKey string) (*devicePlacement, error) {
	// Require the mounted Session as the sender.
	sender, err := r.requireSessionSender()
	if err != nil {
		return nil, err
	}

	// Select the Device with a linked Worker that the Session may place work on.
	device, err := lookupDevice(ctx, tx, deviceKey)
	if err != nil {
		return nil, err
	}
	return buildDevicePlacement(ctx, tx, sender, device)
}

// requireSessionSender parses the mounted Session peer ID for Forge writes.
func (r *SpaceResource) requireSessionSender() (peer.ID, error) {
	if r.sessionPeerID == "" {
		return "", errors.New("forge jobs require a mounted session identity")
	}
	return confparse.ParsePeerID(r.sessionPeerID)
}

// buildDevicePlacement resolves the Worker placement and peer identity for dev.
func buildDevicePlacement(ctx context.Context, tx world.WorldState, sender peer.ID, device *s4wave_device.Device) (*devicePlacement, error) {
	// Validate that the Device has a selectable linked Forge Worker.
	placement, err := forge_runtime.DeviceWorkerPlacement(ctx, tx, device)
	if err != nil {
		return nil, err
	}
	devicePeer, err := confparse.ParsePeerID(placement.GetPeerId())
	if err != nil {
		return nil, err
	}
	return &devicePlacement{sender: sender, device: device, devicePeer: devicePeer, placement: placement}, nil
}

// pluginBuildSelection is the authorized Device and pinned source of one build.
type pluginBuildSelection struct {
	devicePlacement
	// source is the exact Space UnixFS snapshot to build.
	source *forge_value.WorldObjectSnapshot
	// configPath is the Bldr project configuration path inside source.
	configPath string
	// platformID is the resolved build platform for immutable builds.
	platformID string
	// clusterKey is the resolved Forge Cluster for immutable builds.
	clusterKey string
}

// validateAndPinPluginBuildSource validates manifest and config fields, checks
// plugin-repository review state, and pins the Space UnixFS source snapshot.
func (r *SpaceResource) validateAndPinPluginBuildSource(
	ctx context.Context,
	tx world.Tx,
	req *s4wave_space.BuildSpacePluginRequest,
) (*forge_value.WorldObjectSnapshot, string, error) {
	// Validate the plugin identity and the project configuration path.
	if err := manifest.ValidateManifestID(req.GetManifestId(), false); err != nil {
		return nil, "", err
	}
	configPath := req.GetConfigPath()
	if configPath == "" {
		configPath = "bldr.yaml"
	}
	if !fs.ValidPath(configPath) {
		return nil, "", errors.New("config_path must be relative to the source tree")
	}

	// Build a plugin repository only at its reviewed, valid commit.
	if strings.HasPrefix(req.GetSourceKey(), pluginRepositoryKeyPrefix) {
		if err := r.checkPluginRepositoryBuild(ctx, tx, req); err != nil {
			return nil, "", err
		}
	}

	// Pin the source directory's current root.
	sourceObject, err := world.MustGetObject(ctx, tx, req.GetSourceKey())
	if err != nil {
		return nil, "", err
	}
	source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObject, tx)
	world.ReleaseObjectState(sourceObject)
	if err != nil {
		return nil, "", err
	}
	if source.GetObjectType() != unixfs_world.FSNodeTypeID {
		return nil, "", errors.New("plugin source must be a Space UnixFS directory")
	}
	return source, configPath, nil
}

// selectImmutablePluginBuild resolves the pinned source, target Device Worker,
// platform, Cluster, capacity, and sandbox capability policy for an immutable build.
func (r *SpaceResource) selectImmutablePluginBuild(
	ctx context.Context,
	tx world.Tx,
	req *s4wave_space.BuildSpacePluginRequest,
) (*pluginBuildSelection, error) {
	// Validate request fields, source pin, and explicit capacity before scheduling.
	source, configPath, err := r.validateAndPinPluginBuildSource(ctx, tx, req)
	if err != nil {
		return nil, err
	}
	if req.GetMilliCpu() == 0 || req.GetMemoryBytes() == 0 {
		return nil, errors.New("milli_cpu and memory_bytes must be set")
	}

	// Inspect once whether the pinned source qualifies for the block-only JS fast path.
	blockOnlyJS, err := isBlockOnlyJSSource(ctx, tx, source)
	if err != nil {
		return nil, err
	}

	// Validate an explicitly chosen Device or route automatically across enrolled Devices.
	if strings.TrimSpace(req.GetDeviceKey()) != "" {
		return r.selectExplicitImmutableBuild(ctx, tx, req, source, configPath, blockOnlyJS)
	}
	return r.routeImmutableBuild(ctx, tx, req, source, configPath, blockOnlyJS)
}

// selectExplicitImmutableBuild validates an explicitly targeted Device against
// platform, sandbox capability, Cluster, and capacity requirements.
func (r *SpaceResource) selectExplicitImmutableBuild(
	ctx context.Context,
	tx world.Tx,
	req *s4wave_space.BuildSpacePluginRequest,
	source *forge_value.WorldObjectSnapshot,
	configPath string,
	blockOnlyJS bool,
) (*pluginBuildSelection, error) {
	// Resolve the Device placement and target platform.
	placement, err := r.selectDevicePlacement(ctx, tx, req.GetDeviceKey())
	if err != nil {
		return nil, err
	}
	platformID, err := buildPlatformForDevice(placement.device, req.GetPlatformId())
	if err != nil {
		return nil, err
	}

	// Require an active sandbox capability for non-block builds; block-only JS
	// builds run on any native Worker (including macOS without a sandbox).
	workerKey := placement.placement.GetWorkerObjectKey()
	blockOnly := blockOnlyJS && platformID == bldr_platform.PlatformID_JS
	if !blockOnly {
		ok, err := workerSupportsPluginBuildSandbox(ctx, tx, placement.device, workerKey)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.Wrapf(
				space_exec.ErrSandboxRuntimeRequired,
				"device %s worker %s does not advertise an active s4fs-ns or kvm-qemu sandbox runtime",
				req.GetDeviceKey(),
				workerKey,
			)
		}
	}

	// Select the Cluster and verify the Worker can hold the capacity request.
	clusterKey, err := selectWorkerCluster(ctx, tx, workerKey, req.GetClusterKey())
	if err != nil {
		return nil, err
	}
	if err := checkPluginBuildCapacity(ctx, tx, workerKey, req.GetMilliCpu(), req.GetMemoryBytes()); err != nil {
		return nil, err
	}
	return &pluginBuildSelection{
		devicePlacement: *placement,
		source:          source,
		configPath:      configPath,
		platformID:      platformID,
		clusterKey:      clusterKey,
	}, nil
}

// routeImmutableBuild selects the best eligible Device Worker in the Space for
// an immutable plugin build, routing non-block builds strictly to sandbox-capable
// Workers while permitting block-only JS builds on any Worker.
func (r *SpaceResource) routeImmutableBuild(
	ctx context.Context,
	tx world.Tx,
	req *s4wave_space.BuildSpacePluginRequest,
	source *forge_value.WorldObjectSnapshot,
	configPath string,
	blockOnlyJS bool,
) (*pluginBuildSelection, error) {
	// Require a mounted Session and list all enrolled Devices in the Space.
	sender, err := r.requireSessionSender()
	if err != nil {
		return nil, err
	}
	devices, err := listEnrolledDevices(ctx, tx)
	if err != nil {
		return nil, err
	}

	// Filter Devices by placement, platform, sandbox capability, Cluster, and capacity.
	type candidate struct {
		key       string
		available bool
		queue     uint32
		selection *pluginBuildSelection
	}
	var (
		eligible            []candidate
		sawNonSandboxWorker bool
	)
	for _, item := range devices {
		placement, err := buildDevicePlacement(ctx, tx, sender, item.Body)
		if err != nil {
			continue
		}
		platformID, err := buildPlatformForDevice(placement.device, req.GetPlatformId())
		if err != nil {
			continue
		}
		workerKey := placement.placement.GetWorkerObjectKey()
		blockOnly := blockOnlyJS && platformID == bldr_platform.PlatformID_JS
		if !blockOnly {
			ok, err := workerSupportsPluginBuildSandbox(ctx, tx, placement.device, workerKey)
			if err != nil {
				return nil, err
			}
			if !ok {
				sawNonSandboxWorker = true
				continue
			}
		}
		clusterKey, err := selectWorkerCluster(ctx, tx, workerKey, req.GetClusterKey())
		if err != nil {
			continue
		}
		if err := checkPluginBuildCapacity(ctx, tx, workerKey, req.GetMilliCpu(), req.GetMemoryBytes()); err != nil {
			continue
		}
		avail, _, err := forge_runtime.LookupForgeWorkerAvailability(ctx, tx, item.ObjectKey, item.Body)
		if err != nil {
			return nil, err
		}
		queue, err := forge_runtime.ActiveWorkerQueueDepth(ctx, tx, workerKey)
		if err != nil {
			return nil, err
		}
		eligible = append(eligible, candidate{
			key:       item.ObjectKey,
			available: avail.State == forge_runtime.DeviceAvailable,
			queue:     queue,
			selection: &pluginBuildSelection{
				devicePlacement: *placement,
				source:          source,
				configPath:      configPath,
				platformID:      platformID,
				clusterKey:      clusterKey,
			},
		})
	}
	if len(eligible) == 0 {
		if sawNonSandboxWorker {
			return nil, errors.Wrap(
				space_exec.ErrSandboxRuntimeRequired,
				"no Forge worker with an active s4fs-ns or kvm-qemu sandbox runtime is available",
			)
		}
		return nil, errors.New("no eligible Forge worker device is available for plugin build")
	}

	// Prefer active Workers with the lowest queue depth, breaking ties by Device key.
	slices.SortFunc(eligible, func(a, b candidate) int {
		if a.available != b.available {
			if a.available {
				return -1
			}
			return 1
		}
		if q := cmp.Compare(a.queue, b.queue); q != 0 {
			return q
		}
		return cmp.Compare(a.key, b.key)
	})
	return eligible[0].selection, nil
}

// selectFrontendPluginBuild resolves the pinned source and a sandbox-capable
// Device Worker for a live plugin frontend authoring session.
func (r *SpaceResource) selectFrontendPluginBuild(
	ctx context.Context,
	tx world.Tx,
	req *s4wave_space.BuildSpacePluginRequest,
) (*pluginBuildSelection, error) {
	// Validate fields and pin the live source root before choosing a Worker.
	source, configPath, err := r.validateAndPinPluginBuildSource(ctx, tx, req)
	if err != nil {
		return nil, err
	}

	// Validate an explicitly chosen Device for live sandbox capability.
	if strings.TrimSpace(req.GetDeviceKey()) != "" {
		placement, err := r.selectDevicePlacement(ctx, tx, req.GetDeviceKey())
		if err != nil {
			return nil, err
		}
		workerKey := placement.placement.GetWorkerObjectKey()
		ok, err := workerSupportsPluginBuildSandbox(ctx, tx, placement.device, workerKey)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.Wrapf(
				space_exec.ErrSandboxRuntimeRequired,
				"device %s worker %s does not advertise an active s4fs-ns or kvm-qemu sandbox runtime for live frontend",
				req.GetDeviceKey(),
				workerKey,
			)
		}
		return &pluginBuildSelection{devicePlacement: *placement, source: source, configPath: configPath}, nil
	}

	// Otherwise route automatically to a sandbox-capable Device Worker.
	sender, err := r.requireSessionSender()
	if err != nil {
		return nil, err
	}
	devices, err := listEnrolledDevices(ctx, tx)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		key       string
		available bool
		queue     uint32
		selection *pluginBuildSelection
	}
	var (
		eligible            []candidate
		sawNonSandboxWorker bool
	)
	for _, item := range devices {
		placement, err := buildDevicePlacement(ctx, tx, sender, item.Body)
		if err != nil {
			continue
		}
		workerKey := placement.placement.GetWorkerObjectKey()
		ok, err := workerSupportsPluginBuildSandbox(ctx, tx, placement.device, workerKey)
		if err != nil {
			return nil, err
		}
		if !ok {
			sawNonSandboxWorker = true
			continue
		}
		avail, _, err := forge_runtime.LookupForgeWorkerAvailability(ctx, tx, item.ObjectKey, item.Body)
		if err != nil {
			return nil, err
		}
		queue, err := forge_runtime.ActiveWorkerQueueDepth(ctx, tx, workerKey)
		if err != nil {
			return nil, err
		}
		eligible = append(eligible, candidate{
			key:       item.ObjectKey,
			available: avail.State == forge_runtime.DeviceAvailable,
			queue:     queue,
			selection: &pluginBuildSelection{devicePlacement: *placement, source: source, configPath: configPath},
		})
	}
	if len(eligible) == 0 {
		if sawNonSandboxWorker {
			return nil, errors.Wrap(
				space_exec.ErrSandboxRuntimeRequired,
				"no Forge worker with an active s4fs-ns or kvm-qemu sandbox runtime is available for live frontend",
			)
		}
		return nil, errors.New("no eligible Forge worker device is available for live plugin frontend")
	}

	// Prefer active Workers with the lowest queue depth, breaking ties by Device key.
	slices.SortFunc(eligible, func(a, b candidate) int {
		if a.available != b.available {
			if a.available {
				return -1
			}
			return 1
		}
		if q := cmp.Compare(a.queue, b.queue); q != 0 {
			return q
		}
		return cmp.Compare(a.key, b.key)
	})
	return eligible[0].selection, nil
}

// listEnrolledDevices batch-reads every existing Device object in tx.
func listEnrolledDevices(ctx context.Context, tx world.WorldState) ([]*world.ObjectBodyResult[*s4wave_device.Device], error) {
	// List Device keys and batch-read their bodies in one pass.
	deviceKeys, err := world_types.ListObjectsWithType(ctx, tx, s4wave_device.DeviceTypeID)
	if err != nil {
		return nil, err
	}
	lookedUp, err := world.LookupObjectBodies[s4wave_device.Device](ctx, tx, deviceKeys)
	if err != nil {
		return nil, err
	}
	out := make([]*world.ObjectBodyResult[*s4wave_device.Device], 0, len(lookedUp))
	for _, item := range lookedUp {
		if item.Exists && item.Body != nil {
			out = append(out, item)
		}
	}
	return out, nil
}

// workerSupportsPluginBuildSandbox reports whether workerKey advertises
// host-verified sandboxed plugin-build capability in its observed
// WorkerCapacity, or declares an s4fs-ns or kvm-qemu backend before first
// observation. Observed Workers declaring raw s4fs-ns or kvm-qemu without
// CapabilityPluginBuildSandbox are refused because host readiness failed.
func workerSupportsPluginBuildSandbox(
	ctx context.Context,
	tx world.WorldState,
	dev *s4wave_device.Device,
	workerKey string,
) (bool, error) {
	// Require the live host-verified capability token once WorkerCapacity is observed.
	capacity, err := forge_runtime.LookupWorkerCapacity(ctx, tx, workerKey)
	if err == nil {
		return forge_sandbox.SupportsPluginBuildSandbox(capacity.GetBackends()), nil
	}
	if !errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
		return false, err
	}

	// Before first observe, allow only real declared s4fs-ns or kvm-qemu backends.
	workerCap := forge_runtime.SelectForgeWorkerCapability(dev)
	return forge_sandbox.DeclaresPluginBuildSandboxBackend(workerCap.GetWorkerDeclaration().GetBackends()), nil
}

// isBlockOnlyJSSource reports whether source qualifies for the zero-container
// block-only JS build paths (plugin-repos/* or two-file Space app folder)
// without writing to host disk.
func isBlockOnlyJSSource(
	ctx context.Context,
	tx world.WorldState,
	source *forge_value.WorldObjectSnapshot,
) (bool, error) {
	// Admitted plugin repositories always compile on the block-only JS fast path.
	if strings.HasPrefix(source.GetKey(), pluginRepositoryKeyPrefix) {
		return true, nil
	}

	// Inspect the pinned UnixFS directory directly from blocks for a two-file Space app.
	var isSpaceApp bool
	err := tx.AccessWorldState(ctx, source.GetRootRef(), func(cursor *bucket_lookup.Cursor) error {
		// Wrap the pinned directory as an io/fs and run the Space app detector.
		filesystem := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cursor.Clone(), nil)
		handle, err := unixfs.NewFSHandle(filesystem)
		if err != nil {
			filesystem.Release()
			return err
		}
		defer handle.Release()
		isSpaceApp, err = bldr_project_validate_check.IsSpaceAppFolder(unixfs_iofs.NewFS(ctx, handle))
		return err
	})
	return isSpaceApp, err
}

// lookupDevice reads the registered Device at key.
func lookupDevice(ctx context.Context, tx world.WorldState, key string) (*s4wave_device.Device, error) {
	// Require the object to be a Device.
	deviceType, err := world_types.GetObjectType(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if deviceType != s4wave_device.DeviceTypeID {
		return nil, errors.New("select a registered device")
	}

	// Read the Device block.
	device, object, err := world.LookupObject[s4wave_device.Device](ctx, tx, key)
	world.ReleaseObjectState(object)
	return device, err
}

// buildPlatformForDevice validates the requested platform against dev.
// An empty request selects the Device's native platform. js is always allowed.
func buildPlatformForDevice(dev *s4wave_device.Device, requested string) (string, error) {
	// An empty request selects the Device's native platform.
	native := dev.NativePlatformID()
	if requested == "" {
		requested = native
	}
	if requested == "" {
		return "", errors.New("device reports no native platform")
	}

	// Only js or the Device's platform can be built for this Device.
	if requested == bldr_platform.PlatformID_JS || requested == native {
		return requested, nil
	}
	return "", errors.Errorf("platform %q is neither js nor the device platform %q", requested, native)
}

// selectWorkerCluster finds the Cluster that will schedule a Job on the Worker.
// The Cluster must contain the Worker. If none is requested, the Worker must
// belong to exactly one Cluster.
func selectWorkerCluster(ctx context.Context, tx world.WorldState, workerKey, requested string) (string, error) {
	// List the Clusters that contain the Worker.
	clusters, err := forge_cluster.ListWorkerClusters(ctx, tx, workerKey)
	if err != nil {
		return "", err
	}

	// Use the requested Cluster or the Worker's only Cluster.
	if requested != "" {
		if !slices.Contains(clusters, requested) {
			return "", errors.Errorf("worker %s is not linked to cluster %s", workerKey, requested)
		}
		return requested, nil
	}
	if len(clusters) != 1 {
		return "", errors.Errorf("worker %s belongs to %d clusters; select one", workerKey, len(clusters))
	}
	return clusters[0], nil
}

// checkPluginBuildCapacity requires an explicit capacity request that the
// Worker's observed totals can hold. A Worker that has not reported totals yet
// admits the request. The Worker's own admission decides when the Job starts.
func checkPluginBuildCapacity(ctx context.Context, tx world.WorldState, workerKey string, milliCPU, memoryBytes uint64) error {
	// Require an explicit request.
	if milliCPU == 0 || memoryBytes == 0 {
		return errors.New("milli_cpu and memory_bytes must be set")
	}

	// Compare the request with the totals the Worker last reported.
	capacity, err := forge_runtime.LookupWorkerCapacity(ctx, tx, workerKey)
	if errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
		return nil
	}
	if err != nil {
		return err
	}
	if milliCPU > capacity.MilliCpuTotal || memoryBytes > capacity.MemoryBytesTotal {
		return errors.Errorf("worker %s cannot hold %d milli-cores and %d bytes", workerKey, milliCPU, memoryBytes)
	}
	return nil
}

// queuedPluginFrontend identifies the accepted execution and assigned device Session.
type queuedPluginFrontend struct {
	// key is the durable Forge execution object key.
	key string
	// peer is the device's authenticated transport identity.
	peer peer.ID
}

// queuePluginFrontend places one live compiler attachment on a sandbox-capable Device.
// The Execution is retained by the attaching Resource, not by a Job.
func (r *SpaceResource) queuePluginFrontend(
	ctx context.Context,
	req *s4wave_space.BuildSpacePluginRequest,
	config *space_exec.PluginBuildConfig,
) (*queuedPluginFrontend, error) {
	// Open the transaction and resolve a sandbox-capable Device and pinned source.
	tx, err := r.space.GetWorldEngine().NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	selection, err := r.selectFrontendPluginBuild(ctx, tx, req)
	if err != nil {
		return nil, err
	}

	// The Execution owns the input DAG and survives the submitting client's lifetime.
	key := "plugin-builds/" + uuid.NewV4().String()
	config.ManifestId = req.GetManifestId()
	config.ConfigPath = selection.configPath
	config.FrontendPeerId = selection.sender.String()
	configData, err := config.MarshalJSON()
	if err != nil {
		return nil, err
	}

	// Create the Execution on the Device's Worker and commit it.
	_, err = forge_execution.CreateExecutionWithTarget(ctx, tx, selection.sender, key, selection.devicePeer,
		&forge_target.ValueSet{
			Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", selection.source)},
		}, &forge_target.Target{
			Exec: &forge_target.Exec{
				Controller: &configset_proto.ControllerConfig{Id: space_exec.BuildPluginConfigID, Rev: 1, Config: configData},
			},
		}, selection.placement, timestamppb.Now())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &queuedPluginFrontend{key: key, peer: selection.devicePeer}, nil
}
