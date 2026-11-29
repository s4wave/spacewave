//go:build darwin || linux || windows

package provider_local

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestPeerPreparationWriterBudget measures a peer import and a concurrent local
// acknowledgment against a real file-backed provider. The candidate holds 128
// signed operations by another participant; access validation checks its state.
func TestPeerPreparationWriterBudget(t *testing.T) {
	// Mount an actual state store and establish a second participant.
	ctx := t.Context()
	store, err := s4db.Open(filepath.Join(t.TempDir(), "state.s4wave"), s4db.Options{CacheBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	initial, _, owner := seedTestGenesisState(t, store)
	other, _, err := crypto.GenerateKeyPair(crypto.KeyType_Ed25519, 0)
	if err != nil {
		t.Fatal(err)
	}
	participant, err := peer.IDFromPrivateKey(other)
	if err != nil {
		t.Fatal(err)
	}
	watch, lock, funcs := NewObjectStoreSOStateFuncs(ctx, store, "", &SOStateRuns{Reload: func() {}}, stateLayout)
	var held time.Duration
	var attempts int
	originalPrepare := funcs.PrepareCommit
	funcs.PrepareCommit = func(ctx context.Context, id string, capture *sobject.SOStateCapture, next *sobject.SOState, changes []*sobject.SOConfigChange) (func(context.Context) error, error) {
		attempts++
		commit, err := originalPrepare(ctx, id, capture, next, changes)
		return func(ctx context.Context) error {
			start := time.Now()
			err := commit(ctx)
			held += time.Since(start)
			return err
		}, err
	}
	host := sobject.NewSOHost(ctx, watch, lock, testSharedObjectID, funcs)
	t.Cleanup(host.ClearContext)
	config := initial.Config.CloneVT()
	config.Participants = append(config.Participants, &sobject.SOParticipantConfig{PeerId: participant.String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER})
	change, err := sobject.BuildSOConfigChange(testSharedObjectID, initial.Config, config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ApplyConfigChange(ctx, change, nil); err != nil {
		t.Fatal(err)
	}
	initial, err = host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Prepare the peer's independent operation chain before starting the clock.
	candidate := initial.Clone()
	for range 128 {
		set, err := candidate.OperationSet(testSharedObjectID)
		if err != nil {
			t.Fatal(err)
		}
		op, err := sobject.BuildSOOperation(testSharedObjectID, other, nil, candidate.NextOperationLink(set, participant.String()), sobject.NewSOOperationLocalID())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := candidate.AddOperation(testSharedObjectID, op); err != nil {
			t.Fatal(err)
		}
	}
	pid, err := peer.IDFromPrivateKey(owner)
	if err != nil {
		t.Fatal(err)
	}

	// Admit one local acknowledgment while access validation is still running.
	type localResult struct {
		elapsed time.Duration
		err     error
	}
	localDone := make(chan localResult, 1)
	started := false
	start := time.Now()
	err = host.ImportPeerSnapshot(ctx, candidate, nil, pid, func(_ context.Context, next *sobject.SOState) error {
		if !started {
			started = true
			entered := make(chan struct{})
			go func() {
				begin := time.Now()
				close(entered)
				_, _, err := host.AddLocalOperation(ctx, logrus.NewEntry(logrus.New()), testStepFactorySet(), owner, nil)
				localDone <- localResult{elapsed: time.Since(begin), err: err}
			}()
			<-entered
		}
		for range 8 {
			if err := next.Validate(testSharedObjectID); err != nil {
				return err
			}
		}
		return nil
	})
	elapsed := time.Since(start)
	local := <-localDone
	if err != nil || local.err != nil {
		t.Fatalf("peer=%v local=%v", err, local.err)
	}
	current, err := host.GetHostState(ctx)
	if err != nil || len(current.GetOps()) != 129 {
		t.Fatalf("concurrent operation lost: ops=%d err=%v", len(current.GetOps()), err)
	}
	t.Logf("C2 measurement: candidate_ops=%d attempts=%d preparation=%s writer_boundary=%s local_writer_wait_and_commit=%s total=%s", len(candidate.GetOps()), attempts, elapsed-held, held, local.elapsed, elapsed)
}
