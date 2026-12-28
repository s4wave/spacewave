package sobject

import (
	"context"

	"github.com/pkg/errors"
)

// FoldResult is the state of a shared object folded without a Body, after
// replaying its operation set from the checkpoint.
type FoldResult struct {
	// StateData is the decoded state after the last placed operation.
	StateData []byte
	// Outcomes are the placed operations in replay order.
	Outcomes []FoldOutcome
}

// Outcome returns the outcome of peerID's operation with localID, or nil
// while replay has not placed it.
func (r *FoldResult) Outcome(peerID, localID string) *FoldOutcome {
	for i := range r.Outcomes {
		inner := r.Outcomes[i].Inner
		if inner.GetPeerId() == peerID && inner.GetLocalId() == localID {
			return &r.Outcomes[i]
		}
	}
	return nil
}

// apply replays one operation onto r.StateData. It returns the reason the
// operation was not applied, or an error when replay cannot continue.
func (r *FoldResult) apply(
	ctx context.Context,
	snap SharedObjectStateSnapshot,
	set *SOOperationSet,
	cfg *SharedObjectConfig,
	h []byte,
	inner *SOOperationInner,
	process ProcessOpsFunc,
) (string, error) {
	// Authorize and decode the operation as every member does. An
	// acknowledgment applies nothing.
	if reason := ReplayRefusal(set, cfg, h, inner); reason != "" {
		return reason, nil
	}
	if inner.IsAcknowledgment() {
		return "", nil
	}
	_, opData, reason, err := PrepareReplayOp(ctx, snap, inner)
	if err != nil || reason != "" {
		return reason, err
	}

	// Run the processor on the decoded operation.
	decoded := inner.CloneVT()
	decoded.OpData = opData
	next, results, err := process(ctx, snap, r.StateData, []*SOOperationInner{decoded})
	if err != nil {
		return "", errors.Wrap(err, "process operation")
	}
	for _, result := range results {
		if !result.GetSuccess() {
			return result.GetErrorDetails().GetErrorMsg(), nil
		}
	}
	if next != nil {
		r.StateData = *next
	}
	return "", nil
}

// ReasonRemoved is the outcome of an operation whose author was removed from
// the shared object before the operation reached the removing owner.
const ReasonRemoved = "its author was removed from the shared object"

// ReasonEquivocated is the outcome of an operation whose author signed another
// operation at the same sequence.
const ReasonEquivocated = "its author signed another operation at the same sequence"
