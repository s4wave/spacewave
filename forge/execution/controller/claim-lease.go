package execution_controller

import (
	"context"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_transaction "github.com/s4wave/spacewave/forge/execution/tx"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	uuid "github.com/satori/go.uuid"
)

// reclaimableClaim is a claim this controller cannot run under, observed on
// behalf of peerID: another controller's claim, or its own lapsed or ended one.
type reclaimableClaim struct {
	// peerID is the peer the observer reclaims the Execution as.
	peerID peer.ID
	// claim is the observed claim, including its lease.
	claim *forge_execution.Claim
}

// compareReclaimableClaim reports whether two observed claims are identical.
func compareReclaimableClaim(a, b *reclaimableClaim) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.peerID == b.peerID && a.claim.EqualVT(b.claim)
}

// reclaimExpiredClaim waits for the lease of the observed claim to expire, then
// reclaims the Execution. A renewal or a competing reclaim changes the observed
// claim, which restarts the routine with the new state.
func (c *Controller) reclaimExpiredClaim(ctx context.Context, rc *reclaimableClaim) error {
	// Wait for the known lease deadline and this controller's delay after it. The
	// watch replaces renewed claims.
	delay := reclaimDelay(c.claimID, c.conf.GetObjectKey(), rc.claim.GetEpoch(), c.claimLease)
	if !waitDeadline(ctx, rc.claim.GetLeaseExpiresAt().AsTime().Add(delay)) {
		return context.Canceled
	}

	// Wait for one of the Worker's reclaim slots. A claim that changes meanwhile
	// cancels ctx, so a reclaim it made needless leaves the queue.
	worker, releaseWorker := c.acquireClaimWorker()
	defer releaseWorker()
	releaseReclaim, err := worker.admitReclaim(ctx)
	if err != nil {
		return context.Canceled
	}
	defer releaseReclaim()

	// Leave a claim that already changed without queuing for the World's writer.
	// The watch reports the change.
	current, err := world.LookupObjectBody[forge_execution.Execution](ctx, c.ws, c.conf.GetObjectKey())
	if errors.Is(err, world.ErrObjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.IsComplete() || !current.GetClaim().EqualVT(rc.claim) {
		c.le.Debug("execution claim changed before reclaim")
		return nil
	}

	// Replace the expired claim. The epoch advances once, so a late write from the
	// previous holder and a competing reclaim are both rejected.
	now := time.Now()
	c.le.
		WithField("claim-id", rc.claim.GetClaimId()).
		WithField("claim-epoch", rc.claim.GetEpoch()).
		Info("execution claim lease expired, reclaiming")
	var placement *forge_worker.Placement
	if c.conf.GetWorkerObjectKey() != "" {
		placement = &forge_worker.Placement{
			WorkerObjectKey: c.conf.GetWorkerObjectKey(),
			PeerId:          rc.peerID.String(),
		}
	}
	txd := execution_transaction.NewTxReclaim(
		c.conf.GetObjectKey(),
		rc.peerID,
		newGrantID(c.claimID),
		rc.claim.GetEpoch(),
		now,
		now.Add(c.claimLease),
		placement,
	)

	// Let the World transaction decide whether custody still needs transfer.
	_, _, err = c.ws.ApplyWorldOp(ctx, txd, rc.peerID)
	var liveErr *execution_transaction.ClaimLiveError
	if execution_transaction.IsClaimFenced(err) || errors.As(err, &liveErr) {
		// Another controller renewed or reclaimed first. The watch reports the
		// renewal or reclaim.
		c.le.WithError(err).Debug("execution claim changed before reclaim")
		return nil
	}
	return err
}

// newGrantID returns a new claim id for one grant to the controller with
// claimID. An Execution created again under the key of a removed one counts its
// epochs from one again, so only the id tells a write of the earlier attempt
// from a write of the later one.
func newGrantID(claimID string) string {
	return claimID + "/" + uuid.NewV4().String()
}

// ownsClaim reports whether claim was granted to a controller with claimID. An
// earlier release stored claimID itself as the id.
func ownsClaim(claimID string, claim *forge_execution.Claim) bool {
	return claim.GetClaimId() == claimID || strings.HasPrefix(claim.GetClaimId(), claimID+"/")
}

// acquireClaimWorker references the claimWorker this controller shares with the
// other Execution controllers of its Worker.
func (c *Controller) acquireClaimWorker() (*claimWorker, func()) {
	return c.claimWorkers.acquire(c.le, claimWorkerKey{
		engineID:        c.conf.GetEngineId(),
		workerObjectKey: c.conf.GetWorkerObjectKey(),
		peerID:          c.conf.GetPeerId(),
	})
}
