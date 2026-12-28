package s4wave_flowgraph

import (
	"context"
	"strconv"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
)

// NodeCapacityHolderKey identifies one standing node copy's grant on its Device.
// Quoted components keep graph and node identities distinct.
func NodeCapacityHolderKey(graphKey, nodeID, deviceKey string) string {
	return "flowgraph-node/" + strconv.Quote(graphKey) + "/" + strconv.Quote(nodeID) + "/" + strconv.Quote(deviceKey)
}

// ReleaseNodeCapacity releases a standing grant in the transaction removing its
// placement. An explicitly placed node has no grant. Execution runtimes cannot
// be released through this path, and a terminal grant is an idempotent success.
func ReleaseNodeCapacity(ctx context.Context, ws world.WorldState, graphKey, nodeID, deviceKey string) error {
	// Look up only this node's deterministic reservation in Forge's shared ledger.
	holder := NodeCapacityHolderKey(graphKey, nodeID, deviceKey)
	reservation, err := forge_runtime.LookupReservation(ctx, ws, forge_runtime.BuildReservationObjectKey(holder))
	if errors.Is(err, forge_runtime.ErrReservationNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if reservation.GetPlacement().SizeVT() == 0 {
		return nil
	}

	// Credit the same ledger entry as the placement edge disappears.
	_, err = forge_runtime.NewTxAdmission(time.Now).ReleaseInTx(
		ctx, ws, reservation.ObjectKey(), holder, "", reservation.Generation, true,
		forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
	)
	return err
}

// MatchesLabels reports whether labels hold every selector key with its value.
func (r *FlowgraphRequirements) MatchesLabels(labels map[string]string) bool {
	for key, value := range r.GetMatchLabels() {
		if actual, ok := labels[key]; !ok || actual != value {
			return false
		}
	}
	return true
}

// CapacityRequest is the Worker request for one copy of a node. Requirements
// that leave the backend open take the Worker's first declared backend.
func (r *FlowgraphRequirements) CapacityRequest(capacity *forge_runtime.WorkerCapacity) *forge_runtime.ResourceRequest {
	backend := r.GetRuntimeBackend()
	if backend == "" && len(capacity.GetBackends()) != 0 {
		backend = capacity.GetBackends()[0]
	}
	return &forge_runtime.ResourceRequest{
		MilliCpu:    r.GetMilliCpu(),
		MemoryBytes: r.GetMemoryBytes(),
		Backend:     backend,
		Cards:       r.GetCards(),
	}
}

// ReplicaCount returns the desired copy count, defaulting an unset count to one.
func (r *FlowgraphRequirements) ReplicaCount() uint32 { return max(1, r.GetReplicas()) }
