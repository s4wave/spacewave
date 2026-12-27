package space_world

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// replayHandlerWait is replay's state while it waits for a handler.
var replayHandlerWait = &sobject.SOReplayState{State: &sobject.SOReplayState_Waiting{Waiting: &sobject.SOReplayWait{
	OpTypeId: "test/op",
	State:    &sobject.SOReplayWait_Handler{Handler: &sobject.SOReplayWaitHandler{}},
}}}

// replayCaughtUp is replay's state at the end of its order.
var replayCaughtUp = &sobject.SOReplayState{State: &sobject.SOReplayState_CaughtUp{CaughtUp: &sobject.SOReplayCaughtUp{}}}

// TestWriteWaitsWhileReplayOpens holds a write at the gate of a real Adapter
// while replay opens, then moves replay through ObserveReplay, as the driver
// does: the write is admitted once replay is caught up, refused with the
// typed wait when replay enters a wait instead, and ends with its context
// otherwise. A refused or ended write is never admitted.
func TestWriteWaitsWhileReplayOpens(t *testing.T) {
	cases := []struct {
		name string
		// next moves replay, or cancels the write's context.
		next func(a *Adapter, cancel context.CancelFunc)
		// admitted reports whether the write is admitted.
		admitted bool
		// want matches the write's error, nil when admitted.
		want error
	}{
		{"caught up", func(a *Adapter, _ context.CancelFunc) { a.ObserveReplay(replayCaughtUp) }, true, nil},
		{"enters a wait", func(a *Adapter, _ context.CancelFunc) { a.ObserveReplay(replayHandlerWait) }, false, sobject.ErrReplayWaits},
		{"context ends", func(_ *Adapter, cancel context.CancelFunc) { cancel() }, false, context.Canceled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Start a write while replay opens.
			a, _ := newVolumeAdapter(t, 1<<20, time.Hour)
			a.replay = &spaceReplay{a: a}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			adm := a.newAdmission(world.Candidate{}, []byte("op"), nil, nil)
			done := make(chan error, 1)
			go func() { done <- a.admitWrite(ctx, adm, nil) }()

			// The write waits.
			select {
			case err := <-done:
				t.Fatalf("a write while replay opens returned %v, want it held", err)
			case <-time.After(50 * time.Millisecond):
			}

			// Move replay: the write ends as the next state decides.
			c.next(a, cancel)
			var err error
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the held write never ended")
			}
			if (c.want == nil) != (err == nil) || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("write = %v, want %v", err, c.want)
			}
			var pending int
			a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { pending = len(a.pending) })
			if admitted := pending == 1; admitted != c.admitted {
				t.Fatalf("write admitted = %v, want %v", admitted, c.admitted)
			}
		})
	}
}

// TestHandlerWatchFollowsReplayState checks that the handler watch lasts only
// while the replay state waits for a handler: a move to any other state ends
// it, and a handler or approval wait keeps it.
func TestHandlerWatchFollowsReplayState(t *testing.T) {
	a, _ := newVolumeAdapter(t, 1<<20, time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.handlerWait = &handlerWait{opTypeID: "test/op", cancel: cancel}

	// A handler wait keeps the watch.
	a.ObserveReplay(replayHandlerWait)
	if a.handlerWait == nil || ctx.Err() != nil {
		t.Fatal("a handler wait ended the handler watch")
	}

	// A gap ends the handler watch.
	gap := &sobject.SOReplayState{State: &sobject.SOReplayState_Waiting{Waiting: &sobject.SOReplayWait{
		State: &sobject.SOReplayWait_Gap{Gap: &sobject.SOReplayWaitGap{}},
	}}}
	a.ObserveReplay(gap)
	if a.handlerWait != nil || ctx.Err() == nil {
		t.Fatal("the handler watch outlived the handler wait")
	}
}

// ownedSnapshot is an empty SharedObject state that owner owns.
type ownedSnapshot struct {
	sobject.SharedObjectStateSnapshot
	// owner is the owning peer ID.
	owner string
}

// GetConfig returns a config with owner as its only participant.
func (s *ownedSnapshot) GetConfig(context.Context) (*sobject.SharedObjectConfig, error) {
	return &sobject.SharedObjectConfig{Participants: []*sobject.SOParticipantConfig{{
		PeerId: s.owner,
		Role:   sobject.SOParticipantRole_SOParticipantRole_OWNER,
	}}}, nil
}

// GetCheckpoint returns the empty checkpoint.
func (s *ownedSnapshot) GetCheckpoint(context.Context) (*sobject.SOCheckpointInner, error) {
	return &sobject.SOCheckpointInner{}, nil
}

// GetOperationSet returns an empty operation set.
func (s *ownedSnapshot) GetOperationSet(context.Context) (*sobject.SOOperationSet, error) {
	return sobject.NewSOOperationSet("so", nil), nil
}

// GetOwnership returns owner's settled ownership.
func (s *ownedSnapshot) GetOwnership(ctx context.Context) (*sobject.SOOwnership, error) {
	cfg, err := s.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	return sobject.DeriveSOOwnership(cfg, nil)
}

// TestServeHoldsInitWhileReplayWaits runs serve as the owner of a World that
// replay of the opening order left empty. While replay waits on an operation,
// such as one whose grant does not open yet, serve queues no init, because
// the held operation may initialize or fill the World. Once replay is caught
// up and the World is still empty, serve queues the init.
func TestServeHoldsInitWhileReplayWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Serve an empty World as its owner while replay waits to retry.
		p, err := peer.NewPeer(nil)
		if err != nil {
			t.Fatal(err)
		}
		retry := &sobject.SOReplayState{State: &sobject.SOReplayState_Waiting{Waiting: &sobject.SOReplayWait{
			State: &sobject.SOReplayWait_Retry{Retry: &sobject.SOReplayWaitRetry{}},
		}}}
		a := &Adapter{
			turnPipeline: turnPipeline{queue: &opQueue{}},
			headTable:    headTable{headState: &InnerState{}},
			le:           logrus.NewEntry(logrus.New()),
			so:           &advancedSpace{peerID: p.GetPeerID(), latest: &ownedSnapshot{owner: p.GetPeerID().String()}},
			installed:    true,
			replayState:  retry,
		}
		a.replay = &spaceReplay{a: a}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := a.serve(ctx)
			done <- err
		}()

		// Nothing is queued while replay waits.
		synctest.Wait()
		if queued := a.queue.drain(); len(queued) != 0 {
			t.Fatalf("serve queued %d operations while replay waits, want none", len(queued))
		}

		// Caught up on a still empty World, serve queues the init.
		a.ObserveReplay(replayCaughtUp)
		synctest.Wait()
		queued := a.queue.drain()
		if len(queued) != 1 {
			t.Fatalf("serve queued %d operations once replay caught up, want the init", len(queued))
		}
		op := &WorldOp{}
		if err := op.UnmarshalVT(queued[0].op); err != nil || op.GetInitWorld() == nil {
			t.Fatalf("serve queued %v, %v, want the init", op, err)
		}

		// The World stays unserved until the init applies.
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("serve = %v, want context.Canceled", err)
		}
	})
}
