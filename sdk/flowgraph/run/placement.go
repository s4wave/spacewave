package flowgraph_run

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// stepPlacement returns the Forge placement of a Step's next activation. A
// Step with a Device placement edge runs on that Device's Forge Worker. Any
// other Step runs where the run's Job is placed, unless the Step requires a
// fill-eligible Device, in which case a fill-eligible Space Device is selected
// dynamically. When the Device cannot take work, the returned reason pauses the
// branch at the Step so a resume retries once the Device is ready.
func (r *runner) stepPlacement(ctx context.Context, nodeID string, step *s4wave_flowgraph.FlowgraphStep) (*forge_worker.Placement, string, error) {
	// Follow the Step's Device edge when present; otherwise inherit Job placement
	// or resolve a fill-eligible Device dynamically when required by step.
	edge := r.run.GetPlacements()[nodeID].First()
	if edge.GetKind() != s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE {
		if step.GetRequireFillEligibleDevice() {
			return r.fillEligiblePlacement(ctx)
		}
		job, err := forge_job.LookupJobBody(ctx, r.ws, r.run.GetJobKey())
		if err != nil {
			return nil, "", err
		}
		return job.GetPlacement(), "", nil
	}

	// Resolve the pinned Device and enforce FillEligible when required by step.
	deviceKey := edge.GetObjectKey()
	dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, r.ws, deviceKey)
	if errors.Is(err, world.ErrObjectNotFound) {
		return nil, "step device " + deviceKey + " does not exist", nil
	}
	if err != nil {
		return nil, "", err
	}
	if step.GetRequireFillEligibleDevice() {
		if ok, reason := dev.FillEligible(); !ok {
			return nil, "step device " + deviceKey + " is not fill-eligible: " + reason, nil
		}
	}
	placement, err := forge_runtime.DeviceWorkerPlacement(ctx, r.ws, dev)
	if err != nil {
		return nil, "step device " + deviceKey + ": " + err.Error(), nil
	}
	return placement, "", nil
}

// fillEligiblePlacement resolves one fill-eligible Space Device Worker placement
// and memoizes the selection for the remainder of the current advance call.
func (r *runner) fillEligiblePlacement(ctx context.Context) (*forge_worker.Placement, string, error) {
	// Reuse the memoized placement decision within this advance call.
	if r.fillDeviceChecked {
		return r.fillDevicePlacement, r.fillDeviceReason, nil
	}
	job, err := forge_job.LookupJobBody(ctx, r.ws, r.run.GetJobKey())
	if err != nil {
		return nil, "", err
	}
	preferredPeer := strings.TrimSpace(job.GetPlacement().GetPeerId())

	// List all enrolled Space Devices and batch-read their bodies.
	deviceKeys, err := world_types.ListObjectsWithType(ctx, r.ws, s4wave_device.DeviceTypeID)
	if err != nil {
		return nil, "", err
	}
	lookedUp, err := world.LookupObjectBodies[s4wave_device.Device](ctx, r.ws, deviceKeys)
	if err != nil {
		return nil, "", err
	}

	// Choose the preferred Job peer when eligible, else the lowest-queue eligible Device.
	type candidate struct {
		key       string
		queue     uint32
		preferred bool
		placement *forge_worker.Placement
	}
	var eligible []candidate
	for _, item := range lookedUp {
		if !item.Exists {
			continue
		}
		if ok, _ := item.Body.FillEligible(); !ok {
			continue
		}
		placement, placeErr := forge_runtime.DeviceWorkerPlacement(ctx, r.ws, item.Body)
		if placeErr != nil {
			continue
		}
		eligible = append(eligible, candidate{
			key:       item.ObjectKey,
			queue:     item.Body.GetLastStatus().GetFillReadiness().GetActiveWorkerQueueDepth(),
			preferred: preferredPeer != "" && item.Body.GetPeerId() == preferredPeer,
			placement: placement,
		})
	}
	r.fillDeviceChecked = true
	if len(eligible) == 0 {
		r.fillDeviceReason = "no fill-eligible device available"
		return nil, r.fillDeviceReason, nil
	}
	slices.SortFunc(eligible, func(a, b candidate) int {
		prefA, prefB := 1, 1
		if a.preferred {
			prefA = 0
		}
		if b.preferred {
			prefB = 0
		}
		return cmp.Or(
			cmp.Compare(prefA, prefB),
			cmp.Compare(a.queue, b.queue),
			cmp.Compare(a.key, b.key),
		)
	})
	r.fillDevicePlacement = eligible[0].placement
	return r.fillDevicePlacement, "", nil
}
