package space_world

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	"github.com/s4wave/spacewave/net/peer"
)

// writerEpoch is an owner's snapshot one step ahead of or level with replay.
type writerEpoch struct {
	*ownedSnapshot
	// epoch is the latest epoch visible to the writer.
	epoch uint64
}

// GetKeyEpoch returns the epoch before replay observes it.
func (s *writerEpoch) GetKeyEpoch(context.Context) (uint64, error) { return s.epoch, nil }

// GetParticipantConfig returns the owner as the local writer.
func (s *writerEpoch) GetParticipantConfig(ctx context.Context) (*sobject.SOParticipantConfig, error) {
	cfg, err := s.GetConfig(ctx)
	return cfg.GetParticipants()[0], err
}

// epochAdapter serves a nonempty World with a queue the test controls.
func epochAdapter(t *testing.T, epoch uint64) *Adapter {
	// Give the writer an owner identity and a stable root hash.
	t.Helper()
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	root, err := block.BuildBlockRef([]byte("base"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Begin at a nonzero generation so a missing capture cannot pass.
	snap := &writerEpoch{ownedSnapshot: &ownedSnapshot{owner: p.GetPeerID().String()}, epoch: epoch}
	a := &Adapter{so: &advancedSpace{peerID: p.GetPeerID(), latest: snap}, replayState: replayCaughtUp}
	a.queue = &opQueue{}
	a.worldGen, a.engineGen = 3, 3
	a.headState = &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: root}}}
	a.head.Root = root
	a.writer = a.head
	a.blockKeys.enabled = true
	return a
}

// TestBlockKeyAdmission fences a removal during admission and a completed
// engine replacement between Begin and Admit, even at an equal root hash.
func TestBlockKeyAdmission(t *testing.T) {
	for _, when := range []string{"due at gate", "switched at gate", "replaced before admit"} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Start a candidate on the old engine.
				ctx := t.Context()
				a := epochAdapter(t, 0)
				turn, err := a.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer turn.Release()
				tx, err := world_block_tx.NewTxObjectIncRev("document/a")
				if err != nil {
					t.Fatal(err)
				}
				data, err := tx.MarshalVT()
				if err != nil {
					t.Fatal(err)
				}

				// Hold admission at the replay gate, past the epoch read.
				done := make(chan error, 1)
				admit := func() {
					_, err := turn.Admit(ctx, world.Candidate{Root: turn.Base().Root, Operation: data})
					done <- err
				}
				if when != "replaced before admit" {
					a.replayState = newReplayOpening()
					go admit()
					synctest.Wait()
				}

				// Install the switch without moving the root. In the last case even
				// the replacement engine already serves before Admit starts.
				a.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
					a.blockKeys.epoch = 1
					if when != "due at gate" {
						a.blockKeys.headEpoch = 1
						a.worldGen++
						a.headState = a.headState.CloneVT()
						a.headState.GetHeadRef().TransformConfId = 2
					}
					if when == "replaced before admit" {
						a.engineGen = a.worldGen
					}
					a.replayState = replayCaughtUp
					wake()
				})
				if when == "replaced before admit" {
					admit()
				}

				// Supersession must precede retention and queueing.
				if err := <-done; !errors.Is(err, world.ErrSuperseded) || len(a.pending) != 0 || len(a.queue.drain()) != 0 {
					t.Fatalf("admission after %s: %v, pending %d", when, err, len(a.pending))
				}
			})
		})
	}
}

// TestWriteOpObservesEpoch requires a switch before a direct metadata write
// when the SharedObject has advanced but replay has not noticed yet.
func TestWriteOpObservesEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start a write with no queue driver to complete the switch.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := epochAdapter(t, 1)
		done := make(chan error, 1)
		go func() {
			done <- a.writeOp(ctx, &WorldOp{Body: &WorldOp_SetRetainedRoot{SetRetainedRoot: &SetRetainedRootOp{Name: "backup"}}})
		}()
		synctest.Wait()

		// The operation itself must not have entered the queue.
		waiting := a.queue.drain()
		cancel()
		if err := <-done; err == nil || len(waiting) != 1 || waiting[0] != a.blockKeys.switching {
			t.Fatalf("write returned %v, queued %d operations, want only the switch", err, len(waiting))
		}
	})
}
