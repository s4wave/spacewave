package provider_spacewave

import (
	"context"

	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/s4wave/spacewave/core/provider/spacewave/accountstatus"
	"github.com/s4wave/spacewave/core/session"
	"golang.org/x/sync/errgroup"
)

const selfRejoinSweepConcurrency = 8

// selfRejoinSweepState captures the meaningful sweep inputs so the routine only
// reruns when bootstrap/mutation eligibility is met and one of the underlying
// cloud/session triggers materially changes.
type selfRejoinSweepState struct {
	// fetchedEpoch is the last successfully fetched cloud epoch.
	fetchedEpoch uint64
	// generation increments on new local session registration and WS reconnect.
	generation uint64
	// keypairs is the last fetched entity keypair snapshot.
	keypairs []*session.EntityKeypair
}

func equalSelfRejoinSweepState(
	v1, v2 *selfRejoinSweepState,
) bool {
	if v1 == nil || v2 == nil {
		return v1 == v2
	}
	return v1.fetchedEpoch == v2.fetchedEpoch &&
		v1.generation == v2.generation &&
		protobuf_go_lite.IsEqualVTSlice(v1.keypairs, v2.keypairs)
}

// buildSelfRejoinSweepStateLocked builds the desired sweep state.
// Must be called within an accountBcast HoldLock scope.
func (a *ProviderAccount) buildSelfRejoinSweepStateLocked() *selfRejoinSweepState {
	// Wait until bootstrap and self-enrollment allow a sweep.
	if !a.state.accountBootstrapFetched || a.state.selfRejoinSweepGeneration == 0 {
		return nil
	}
	if !accountstatus.CanSelfEnrollCloudObjects(a.state.status, a.state.info) {
		return nil
	}

	// Require a live session signer before starting the sweep.
	cli := a.sessionClient
	if !cli.GetSessionSigner().CanSign() || cli.GetPeerID() == "" {
		return nil
	}

	// Capture the fetched epoch, trigger generation and entity keys.
	return &selfRejoinSweepState{
		fetchedEpoch: a.state.lastFetchedEpoch,
		generation:   a.state.selfRejoinSweepGeneration,
		keypairs:     cloneEntityKeypairs(a.KeypairsSnapshot()),
	}
}

// setSelfRejoinSweepState updates the desired sweep target.
func (a *ProviderAccount) setSelfRejoinSweepState(state *selfRejoinSweepState) {
	if a.selfRejoinSweep == nil {
		return
	}
	a.setSelfRejoinSweepRunning(state != nil)
	_, _, _, running := a.selfRejoinSweep.SetState(state)
	if !running {
		a.setSelfRejoinSweepRunning(false)
	}
}

// GetSelfRejoinSweepRunning returns true while automatic post-login rejoin is active.
// Must be called within an accountBcast HoldLock scope.
func (a *ProviderAccount) GetSelfRejoinSweepRunning() bool {
	return a.state.selfRejoinSweepRunning
}

func (a *ProviderAccount) setSelfRejoinSweepRunning(running bool) {
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if a.state.selfRejoinSweepRunning == running {
			return
		}
		a.state.selfRejoinSweepRunning = running
		broadcast()
	})
}

// refreshSelfRejoinSweepState rebuilds the desired sweep target from current
// cached account/session state.
func (a *ProviderAccount) refreshSelfRejoinSweepState() {
	var state *selfRejoinSweepState
	a.accountBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		state = a.buildSelfRejoinSweepStateLocked()
	})
	a.setSelfRejoinSweepState(state)
}

// bumpSelfRejoinSweepGeneration records a new sweep-worthy trigger and updates
// the desired sweep target.
func (a *ProviderAccount) bumpSelfRejoinSweepGeneration() {
	var state *selfRejoinSweepState
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.state.selfRejoinSweepGeneration++
		state = a.buildSelfRejoinSweepStateLocked()
		broadcast()
	})
	a.setSelfRejoinSweepState(state)
}

func (a *ProviderAccount) primeSelfRejoinSweepFromUnlockedEntityKeys() {
	if store := a.GetEntityKeyStore(); store == nil || store.GetUnlockedCount() == 0 {
		return
	}
	a.bumpSelfRejoinSweepGeneration()
}

// runSelfRejoinSweep opportunistically mounts all accessible SOs so the
// mount-time recovery path can repair missing same-entity peers ahead of UI
// navigation.
func (a *ProviderAccount) runSelfRejoinSweep(
	ctx context.Context,
	state *selfRejoinSweepState,
) error {
	// Publish the running flag for the whole sweep.
	a.setSelfRejoinSweepRunning(true)
	defer a.setSelfRejoinSweepRunning(false)

	// Sweep only when the account can self-enroll.
	if state == nil || !a.canSelfEnrollCloudObjects() {
		return nil
	}

	// Load the account's shared object list.
	if err := a.EnsureSharedObjectListLoaded(ctx); err != nil {
		return err
	}

	// Snapshot the list to sweep.
	list := a.soListCtr.GetValue()
	if list == nil {
		return nil
	}

	// Mount each listed object with bounded concurrency.
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(selfRejoinSweepConcurrency)
	for _, entry := range list.GetSharedObjects() {
		if err := ctx.Err(); err != nil {
			return err
		}
		ref := entry.GetRef()
		if ref == nil {
			continue
		}
		soID := ref.GetProviderResourceRef().GetId()
		id := soID
		group.Go(func() error {
			if err := a.processPendingMailboxEntries(groupCtx, id); err != nil {
				if groupCtx.Err() != nil {
					return groupCtx.Err()
				}
				a.le.WithError(err).
					WithField("sobject-id", id).
					Debug("self-rejoin sweep mailbox processing skipped shared object")
			}
			return nil
		})
	}
	return group.Wait()
}

func cloneEntityKeypairs(
	keypairs []*session.EntityKeypair,
) []*session.EntityKeypair {
	if len(keypairs) == 0 {
		return nil
	}
	next := make([]*session.EntityKeypair, len(keypairs))
	for i, keypair := range keypairs {
		if keypair != nil {
			next[i] = keypair.CloneVT()
		}
	}
	return next
}
