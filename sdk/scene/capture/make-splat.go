package s4wave_scene_capture

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// Defaults a MakeSplatOp takes for the fields it leaves zero.
const (
	// DefaultFramesPerSecond takes four frames from each second of video.
	DefaultFramesPerSecond = 4
	// DefaultTrainSteps trains for Brush's default 30,000 steps.
	DefaultTrainSteps = 30000
)

// Validate requires the name, the file and the Device.
func (o *MakeSplatOp) Validate() error {
	// Require a name that is one key segment, then the other keys.
	if name := o.GetName(); name == "" || strings.Contains(name, "/") {
		return errors.Errorf("splat name %q is not one object key segment", name)
	}
	if o.GetDriveKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "drive")
	}
	if strings.Trim(o.GetPath(), "/") == "" {
		return errors.New("source path is empty")
	}
	if o.GetDeviceKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "device")
	}
	return nil
}

// Splat returns the action the op describes, with every key derived from its
// name and each Step running images. Its ClusterKey is the op's, which may
// be empty.
func (o *MakeSplatOp) Splat(images Images) *Splat {
	// Fill the zero fields with their defaults.
	fps, steps := o.GetFramesPerSecond(), o.GetTrainSteps()
	if fps == 0 {
		fps = DefaultFramesPerSecond
	}
	if steps == 0 {
		steps = DefaultTrainSteps
	}

	// Derive every key from the name.
	name := o.GetName()
	return &Splat{
		Capture: Capture{
			Images:          images,
			SourceKey:       "scene/" + name + "/source",
			SourceFile:      SourceFile(o.GetPath()),
			SplatKey:        "scene/" + name + "/splat",
			DeviceKey:       o.GetDeviceKey(),
			FramesPerSecond: fps,
			TrainSteps:      steps,
		},
		DriveKey:     o.GetDriveKey(),
		Path:         o.GetPath(),
		FlowgraphKey: "flowgraph/" + name,
		RunKey:       "flowgraph-run/" + name,
		ClusterKey:   o.GetClusterKey(),
	}
}

// ApplyWorldOp stores the file, creates the capture Flowgraph and starts its
// run as sender, refusing a name whose objects exist.
func (o *MakeSplatOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Refuse a taken name before writing anything.
	if err := o.Validate(); err != nil {
		return false, err
	}
	splat := o.Splat(DefaultImages)
	for _, key := range []string{splat.Capture.SourceKey, splat.Capture.SplatKey, splat.FlowgraphKey, splat.RunKey} {
		obj, found, err := ws.GetObject(ctx, key)
		world.ReleaseObjectState(obj)
		if err != nil {
			return true, err
		}
		if found {
			return false, world.NewOpRefusedError(errors.Errorf("splat name %q is taken: %s exists", o.GetName(), key))
		}
	}

	// Find the Cluster of the Device's Worker, then start.
	if splat.ClusterKey == "" {
		splat.ClusterKey, err = DeviceCluster(ctx, ws, o.GetDeviceKey())
		if err != nil {
			return !world.IsOpRefusedError(err), err
		}
	}
	if err := splat.Start(ctx, ws, sender); err != nil {
		return !world.IsOpRefusedError(err), err
	}
	return false, nil
}

// AuthenticatedOperation marks the op as run by the Device that applies it,
// so the run's Job names that Device's peer, on replay too.
func (*MakeSplatOp) AuthenticatedOperation() {}

// DeviceCluster returns the one Cluster linked to the Forge Worker that the
// Device deviceKey offers, refusing a Device with no Worker or a Worker in
// no Cluster or several.
func DeviceCluster(ctx context.Context, ws world.WorldState, deviceKey string) (string, error) {
	// Read the Device's selectable Forge Worker.
	if err := world_types.CheckObjectType(ctx, ws, deviceKey, s4wave_device.DeviceTypeID); err != nil {
		return "", err
	}
	obj, err := world.MustGetObject(ctx, ws, deviceKey)
	if err != nil {
		return "", err
	}
	defer world.ReleaseObjectState(obj)
	device, err := s4wave_world.ReadWorldBlock[s4wave_device.Device](ctx, obj)
	if err != nil {
		return "", err
	}
	worker := device.FindSelectableForgeWorker()
	if worker == nil {
		return "", world.NewOpRefusedError(errors.Errorf("device %q offers no Forge Worker", deviceKey))
	}

	// Require exactly one Cluster for it.
	workerKey := worker.GetLink().GetObjectKey()
	clusters, err := forge_cluster.ListWorkerClusters(ctx, ws, workerKey)
	if err != nil {
		return "", err
	}
	if len(clusters) != 1 {
		return "", world.NewOpRefusedError(errors.Errorf("forge worker %q is in %d clusters, not one", workerKey, len(clusters)))
	}
	return clusters[0], nil
}

// _ is a type assertion
var _ world.AuthenticatedOperation = (*MakeSplatOp)(nil)
