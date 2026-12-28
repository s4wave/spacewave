package provider_local

import (
	"context"
	"errors"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// LocalSOHost publishes the local participant's view of a shared object and
// adds the local participant's operations to it.
type LocalSOHost struct {
	// le is the logger.
	le *logrus.Entry
	// privKey signs local operations.
	privKey crypto.PrivKey
	// peerID identifies the local participant.
	peerID peer.ID
	// sharedObjectID is the shared object id.
	sharedObjectID string
	// sfs builds the block transforms of key epochs.
	sfs *block_transform.StepFactorySet
	// soHost owns the shared object state.
	soHost *sobject.SOHost
	// stateBcast guards ended and stateSnap and wakes waiting state watchers.
	stateBcast broadcast.Broadcast
	// ended is set by end. No snapshot is published after end, and waits return
	// sobject.ErrMountEnded. Guarded by stateBcast.
	ended bool
	// stateSnap holds the snapshot of the latest committed host state, and nil
	// before the first publish or once the host has ended. Guarded by
	// stateBcast.
	stateSnap sobject.SharedObjectStateSnapshot
	// publishedConfigCtr holds the config of the latest published snapshot.
	publishedConfigCtr *ccontainer.CContainer[*sobject.SharedObjectConfig]
	// lifetime ends when the mount that runs Execute stops. A commit that
	// started ends with it.
	lifetime context.Context
	// reload stops the mount's writes and restarts it without blocking, which
	// ends lifetime.
	reload func()
}

// NewLocalSOHost constructs a new LocalSOHost. lifetime is the context its
// owner runs Execute under, and reload stops the writes of that owner's mount
// and restarts it without blocking.
func NewLocalSOHost(
	lifetime context.Context,
	le *logrus.Entry,
	privKey crypto.PrivKey,
	soHost *sobject.SOHost,
	sharedObjectID string,
	sfs *block_transform.StepFactorySet,
	reload func(),
) (*LocalSOHost, error) {
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}
	return &LocalSOHost{
		le:                 le,
		privKey:            privKey,
		peerID:             peerID,
		sharedObjectID:     sharedObjectID,
		sfs:                sfs,
		soHost:             soHost,
		publishedConfigCtr: ccontainer.NewCContainer[*sobject.SharedObjectConfig](nil),
		lifetime:           lifetime,
		reload:             reload,
	}, nil
}

// Execute publishes a snapshot of every committed host state, and its config,
// until ctx is canceled.
func (l *LocalSOHost) Execute(ctx context.Context) error {
	// Watch the committed host state.
	stateCtr, relStateCtr, err := l.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		return err
	}
	defer relStateCtr()
	defer l.end()

	// Publish a snapshot and the config of each committed host state.
	var state *sobject.SOState
	for {
		state, err = stateCtr.WaitValueChange(ctx, state, nil)
		if err != nil {
			return err
		}
		l.publishSnapshot(l.buildSnapshot(state))
		l.publishedConfigCtr.SetValue(state.GetConfig().CloneVT())
	}
}

// publishSnapshot sets the state snapshot unless the host has ended.
func (l *LocalSOHost) publishSnapshot(snap sobject.SharedObjectStateSnapshot) {
	l.stateBcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		if l.ended || l.stateSnap == snap {
			return
		}
		l.stateSnap = snap
		wake()
	})
}

// end clears the state snapshot for good and terminates state waits with
// sobject.ErrMountEnded, so a holder of the state watchable stops seeing the
// state once the mount has ended without mistaking nil for empty state. The
// tracker calls it when it retires the mount's run, before a delete returns,
// and Execute calls it as it exits.
func (l *LocalSOHost) end() {
	l.stateBcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		if l.ended {
			return
		}
		l.ended = true
		l.stateSnap = nil
		wake()
	})
}

// stateWatch returns a Watchable over the host's state snapshot that ends waits
// with sobject.ErrMountEnded once end runs.
func (l *LocalSOHost) stateWatch() ccontainer.Watchable[sobject.SharedObjectStateSnapshot] {
	return localSOStateWatchable{host: l}
}

// localSOStateWatchable adapts LocalSOHost's state snapshot and ended flag to
// ccontainer.Watchable.
type localSOStateWatchable struct {
	// host owns the snapshot and ended state.
	host *LocalSOHost
}

// GetValue returns the latest published snapshot, or nil before the first
// publish or after the host ends.
func (w localSOStateWatchable) GetValue() sobject.SharedObjectStateSnapshot {
	var snap sobject.SharedObjectStateSnapshot
	w.host.stateBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		snap = w.host.stateSnap
	})
	return snap
}

// WaitValueWithValidator waits for a snapshot accepted by valid, or returns
// sobject.ErrMountEnded once the host ends.
func (w localSOStateWatchable) WaitValueWithValidator(
	ctx context.Context,
	valid func(sobject.SharedObjectStateSnapshot) (bool, error),
	errCh <-chan error,
) (sobject.SharedObjectStateSnapshot, error) {
	for {
		var snap sobject.SharedObjectStateSnapshot
		var ended bool
		var wake <-chan struct{}
		w.host.stateBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			snap = w.host.stateSnap
			ended = w.host.ended
			wake = getWaitCh()
		})
		if ended {
			return nil, sobject.ErrMountEnded
		}
		var ok bool
		var err error
		if valid != nil {
			ok, err = valid(snap)
		} else {
			ok = snap != nil
		}
		if err != nil {
			return nil, err
		}
		if ok {
			return snap, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err, ok := <-errCh:
			if !ok {
				return nil, context.Canceled
			}
			if err != nil {
				return nil, err
			}
		case <-wake:
		}
	}
}

// WaitValue waits for a non-nil snapshot, or returns sobject.ErrMountEnded once
// the host ends.
func (w localSOStateWatchable) WaitValue(
	ctx context.Context,
	errCh <-chan error,
) (sobject.SharedObjectStateSnapshot, error) {
	return w.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		return snap != nil, nil
	}, errCh)
}

// WaitValueChange waits for a snapshot different from old, or returns
// sobject.ErrMountEnded once the host ends.
func (w localSOStateWatchable) WaitValueChange(
	ctx context.Context,
	old sobject.SharedObjectStateSnapshot,
	errCh <-chan error,
) (sobject.SharedObjectStateSnapshot, error) {
	return w.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		return snap != old, nil
	}, errCh)
}

// WaitValueEmpty waits until the snapshot is nil, including when the host ends.
func (w localSOStateWatchable) WaitValueEmpty(
	ctx context.Context,
	errCh <-chan error,
) error {
	for {
		var empty bool
		var wake <-chan struct{}
		w.host.stateBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			empty = w.host.stateSnap == nil || w.host.ended
			wake = getWaitCh()
		})
		if empty {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-errCh:
			if !ok {
				return context.Canceled
			}
			if err != nil {
				return err
			}
		case <-wake:
		}
	}
}

// buildSnapshot returns the local participant's snapshot of state.
func (l *LocalSOHost) buildSnapshot(state *sobject.SOState) *sobject.SOStateParticipantHandle {
	return l.soHost.NewStateParticipantHandle(
		l.le,
		l.sfs,
		state,
		l.privKey,
		l.peerID,
	).WithConfigHistory(l.soHost.ReadConfigEntry)
}

// waitPublishedConfig waits until body readers can observe target or a verified descendant.
func (l *LocalSOHost) waitPublishedConfig(ctx context.Context, target *sobject.SharedObjectConfig) error {
	if target == nil {
		return errors.New("published SharedObject configuration is unavailable")
	}

	// Accept the target configuration or a descendant with verified history.
	_, err := l.publishedConfigCtr.WaitValueWithValidator(ctx, func(current *sobject.SharedObjectConfig) (bool, error) {
		// Wait for the target's sequence number, then accept the target itself.
		if current == nil || current.GetConfigChainSeqno() < target.GetConfigChainSeqno() {
			return false, nil
		}
		if current.EqualVT(target) {
			return true, nil
		}
		changes, err := l.soHost.ReadConfigHistory(ctx, target.GetConfigChainHash(), current.GetConfigChainHash())
		if err != nil {
			return false, err
		}
		if err := sobject.VerifyConfigChainSuffix(l.sharedObjectID, target, current, changes); err != nil {
			return false, err
		}
		return true, nil
	}, nil)
	return err
}

// AccessSharedObjectState adds a reference to the durable state and returns
// the state watchable. released is called once the host's lifetime ends. Once
// the host ends, GetValue returns nil and waits return sobject.ErrMountEnded.
func (l *LocalSOHost) AccessSharedObjectState(ctx context.Context, released func()) (ccontainer.Watchable[sobject.SharedObjectStateSnapshot], func(), error) {
	if released == nil {
		return l.stateWatch(), func() {}, nil
	}
	stop := context.AfterFunc(l.lifetime, released)
	return l.stateWatch(), func() { stop() }, nil
}

// detach returns ctx's values without its cancellation, ended when the host's
// lifetime ends. The caller must call cancel.
func (l *LocalSOHost) detach(ctx context.Context) (context.Context, context.CancelFunc) {
	detached, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(l.lifetime, cancel)
	return detached, func() {
		stop()
		cancel()
	}
}

// QueueOperation signs op as the local participant and adds it to the
// operation set. It returns the local operation id and position once the
// committed snapshot holds the operation, or a later checkpoint covers it.
func (l *LocalSOHost) QueueOperation(ctx context.Context, op []byte) (string, *sobject.SOOperationPosition, error) {
	return l.QueueOperationWithReceipt(ctx, op, nil)
}

// QueueOperations signs and writes ops with one state write, then waits for a
// snapshot holding the last one written, which holds every one before it.
func (l *LocalSOHost) QueueOperations(ctx context.Context, ops []*sobject.GroupedOperation) {
	// Sign and write the group.
	ctx, task := trace.NewTask(ctx, "alpha/local-so/queue-operations")
	defer task.End()
	l.soHost.AddLocalOperations(ctx, l.le, l.sfs, l.privKey, ops)
	var last *sobject.GroupedOperation
	for _, op := range ops {
		if op.Err == nil {
			last = op
		}
	}
	if last == nil {
		return
	}

	// Wait for the snapshot past ctx's cancellation, as
	// QueueOperationWithReceipt does.
	ctx, cancel := l.detach(ctx)
	defer cancel()
	if err := l.waitQueued(ctx, last.LocalID, last.Position); err != nil {
		for _, op := range ops {
			if op.Err == nil {
				op.Fail(err)
			}
		}
	}
}

// waitQueued waits for a snapshot holding the local operation localID at pos,
// or a checkpoint covering it. The state write already stored the operation, so
// a wait that ends first, as at the end of the host's lifetime, returns
// ErrStateWriteUnknown: the next mount shows the operation. That error stops the
// mount's later writes, so a snapshot that does not read reloads the mount.
func (l *LocalSOHost) waitQueued(ctx context.Context, localID string, pos *sobject.SOOperationPosition) error {
	peerID := l.peerID.String()
	_, err := l.stateWatch().WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		if snap == nil {
			return false, nil
		}
		set, err := snap.GetOperationSet(ctx)
		if err != nil {
			return false, err
		}
		return set.Find(peerID, localID) != nil || set.Covers(peerID, pos.GetNonce()), nil
	}, nil)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, sobject.ErrMountEnded) {
			l.reload()
		}
		return errors.Join(sobject.ErrStateWriteUnknown, err)
	}
	return nil
}

// QueueOperationWithReceipt exposes the signed position before the local
// host commits it, then waits for the same snapshot as QueueOperation.
func (l *LocalSOHost) QueueOperationWithReceipt(ctx context.Context, op []byte, receipt *sobject.SignedOperationReceipt) (string, *sobject.SOOperationPosition, error) {
	// Sign the operation and add it to the host state.
	ctx, task := trace.NewTask(ctx, "alpha/local-so/queue-operation")
	defer task.End()
	localID, pos, err := l.soHost.AddLocalOperationWithReceipt(ctx, l.le, l.sfs, l.privKey, op, receipt)
	if err != nil {
		return "", nil, err
	}

	// Wait for the snapshot that holds the operation. The state write
	// committed it, so the wait ignores ctx's cancellation and ends with the
	// host's lifetime.
	ctx, cancel := l.detach(ctx)
	defer cancel()
	if err := l.waitQueued(ctx, localID, pos); err != nil {
		return "", nil, err
	}
	return localID, pos, nil
}

// _ is a type assertion.
var _ ccontainer.Watchable[sobject.SharedObjectStateSnapshot] = localSOStateWatchable{}
