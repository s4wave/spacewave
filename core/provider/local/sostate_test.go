package provider_local

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/s4wave/spacewave/core/sobject"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// seedTestGenesisState returns the state, its genesis config change and the
// owner key.
func seedTestGenesisState(t *testing.T, store kvtx.Store) (*sobject.SOState, *sobject.SOConfigChange, crypto.PrivKey) {
	// Build the genesis state of a new owner.
	t.Helper()
	priv, _, err := crypto.GenerateKeyPair(crypto.KeyType_Ed25519, 0)
	if err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.New())
	state, genesis, err := sobject.BuildGenesisSOState(le, testStepFactorySet(), testSharedObjectID, priv, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Commit the state and its history.
	ctx := t.Context()
	if err := kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return store.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		if err := WriteSOConfigHistory(ctx, tx, testSharedObjectID, genesis.GetConfig(), state.GetConfig(), []*sobject.SOConfigChange{genesis}); err != nil {
			return err
		}
		return ReplaceSOState(ctx, tx, testSharedObjectID, state)
	}); err != nil {
		t.Fatal(err)
	}
	return state, genesis, priv
}

// storeTestStateData stores the encoded state data as id's state in the
// selected layout, as another writer would.
func storeTestStateData(ctx context.Context, tx kvtx.Tx, id string, data []byte) error {
	state := &sobject.SOState{}
	if err := state.UnmarshalVT(data); err != nil {
		return err
	}
	return ReplaceSOState(ctx, tx, id, state)
}

// newTestGenesisHost returns a host over store seeded with the genesis state
// of a shared object owned by a fresh key, and that key.
func newTestGenesisHost(t *testing.T, store kvtx.Store) (*sobject.SOHost, crypto.PrivKey) {
	// Seed a genesis store and host it.
	t.Helper()
	_, _, priv := seedTestGenesisState(t, store)
	watch, lock, syncFuncs := NewObjectStoreSOStateFuncs(t.Context(), store, "", &SOStateRuns{Reload: func() {}}, stateLayout)
	host := sobject.NewSOHost(t.Context(), watch, lock, testSharedObjectID, syncFuncs)
	t.Cleanup(host.ClearContext)
	return host, priv
}

// testStepFactorySet returns the step factories of the default block transform.
func testStepFactorySet() *block_transform.StepFactorySet {
	sfs := block_transform.NewStepFactorySet()
	sfs.AddStepFactory(transform_blockenc.NewStepFactory())
	return sfs
}

// TestStateLayoutConversionKeepsEveryOp converts a state with signed ops from
// the whole layout to the log and back, writing through a real host in each
// layout, and tries to make the conversion lose, duplicate or invent an op:
// a stray part an earlier lifetime left, a conversion that never commits, and
// a state the log cannot hold.
func TestStateLayoutConversionKeepsEveryOp(t *testing.T) {
	// Seed a genesis in the whole layout.
	ctx := t.Context()
	selected := stateLayout
	t.Cleanup(func() { stateLayout = selected })
	stateLayout = SOStateLayoutWhole
	store := store_kvtx_inmem.NewStore()
	_, _, priv := seedTestGenesisState(t, store)
	le := logrus.NewEntry(logrus.New())

	// run runs fn in one transaction, committing it only if commit is set.
	run := func(commit bool, fn func(tx kvtx.Tx) error) error {
		tx, err := store.NewTransaction(ctx, true)
		if err != nil {
			return err
		}
		defer tx.Discard()
		if err := fn(tx); err != nil || !commit {
			return err
		}
		return tx.Commit(ctx)
	}

	// write adds n signed ops through a host mounted in the selected layout
	// and returns the state it committed.
	write := func(n int) *sobject.SOState {
		t.Helper()
		hctx, cancel := context.WithCancel(ctx)
		defer cancel()
		watch, lock, syncFuncs := NewObjectStoreSOStateFuncs(hctx, store, "", &SOStateRuns{Reload: func() {}}, stateLayout)
		host := sobject.NewSOHost(hctx, watch, lock, testSharedObjectID, syncFuncs)
		defer host.ClearContext()
		for i := range n {
			if _, _, err := host.AddLocalOperation(ctx, le, testStepFactorySet(), priv, []byte{byte(i)}); err != nil {
				t.Fatal(err)
			}
		}
		state, err := host.GetHostState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	// stored loads the state from the selected layout and checks that the
	// other layout holds no key.
	stored := func() *sobject.SOState {
		t.Helper()
		var state *sobject.SOState
		err := run(false, func(tx kvtx.Tx) error {
			selected, other := stateLayout.layouts(testSharedObjectID)
			var found bool
			var err error
			if state, _, found, err = selected.load(ctx, tx); err == nil && !found {
				t.Fatal("no state in the selected layout")
			}
			if left, _, otherFound, _ := other.load(ctx, tx); otherFound {
				t.Fatalf("the other layout still holds a state of %d ops", len(left.GetOps()))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	// convert runs the conversion to the selected layout.
	convert := func(commit bool) error {
		return run(commit, func(tx kvtx.Tx) error {
			_, err := convertSOState(ctx, tx, testSharedObjectID)
			return err
		})
	}

	// Write ops in the whole layout, then plant a valid op under the log's
	// prefix, as a crashed earlier lifetime could leave.
	whole := write(3)
	stray := &sobject.SOOperation{Inner: []byte("stray")}
	strayData, err := stray.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	strayKey := append(SobjectObjectStorePrefix(testSharedObjectID), "state/op/"+hex.EncodeToString(stray.Hash())...)
	if err := run(true, func(tx kvtx.Tx) error { return tx.Set(ctx, strayKey, strayData) }); err != nil {
		t.Fatal(err)
	}

	// A conversion that never commits leaves the whole layout as it was.
	stateLayout = SOStateLayoutLog
	if err := convert(false); err != nil {
		t.Fatal(err)
	}
	stateLayout = SOStateLayoutWhole
	if got := stored(); !got.EqualVT(whole) {
		t.Fatal("an uncommitted conversion changed the stored state")
	}

	// Convert to the log: the same ops, and no stray op.
	stateLayout = SOStateLayoutLog
	if err := convert(true); err != nil {
		t.Fatal(err)
	}
	if got := stored(); !got.EqualVT(whole) {
		t.Fatalf("the log holds another state than the whole layout did:\n%v\n%v", got, whole)
	}

	// A build older than the log layout reads only the host key. It must find
	// a key it fails to decode, never no state, which would start a genesis.
	host := SobjectObjectStoreHostStateKey(testSharedObjectID)
	if err := run(false, func(tx kvtx.Tx) error {
		data, found, err := tx.Get(ctx, host)
		if err != nil || !found {
			t.Fatalf("the log layout left no host key: %v", err)
		}
		if (&sobject.SOState{}).UnmarshalVT(data) == nil {
			t.Fatal("an older build decodes the log layout's host key")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Write through the log, then convert back: no write is lost.
	logged := write(2)
	if len(logged.GetOps()) != len(whole.GetOps())+2 {
		t.Fatalf("want %d ops after two log writes, got %d", len(whole.GetOps())+2, len(logged.GetOps()))
	}
	if got := stored(); !got.EqualVT(logged) {
		t.Fatal("the log stores another state than its host committed")
	}
	stateLayout = SOStateLayoutWhole
	if err := convert(true); err != nil {
		t.Fatal(err)
	}
	if got := stored(); !got.EqualVT(logged) {
		t.Fatal("converting back changed the state")
	}

	// A state the log cannot hold, here one with a field it does not know,
	// fails the conversion and keeps the whole layout.
	extended := protowire.AppendVarint(protowire.AppendTag(nil, 99, protowire.VarintType), 1)
	if err := run(true, func(tx kvtx.Tx) error {
		data, _, err := tx.Get(ctx, host)
		if err != nil {
			return err
		}
		return tx.Set(ctx, host, append(bytes.Clone(data), extended...))
	}); err != nil {
		t.Fatal(err)
	}
	stateLayout = SOStateLayoutLog
	if err := run(true, func(tx kvtx.Tx) error {
		_, err := convertSOState(ctx, tx, testSharedObjectID)
		return err
	}); !errors.Is(err, errStateLayoutMismatch) {
		t.Fatalf("want errStateLayoutMismatch, got %v", err)
	}
	stateLayout = SOStateLayoutWhole
	if got := stored(); len(got.GetOps()) != len(logged.GetOps()) {
		t.Fatal("a failed conversion changed the stored state")
	}
}

// TestPeerPreparationComparesVersion keeps a prepared candidate from overwriting
// concurrent intent, revocation or a cancelled commit, using the real state store.
func TestPeerPreparationComparesVersion(t *testing.T) {
	// Seed an actual provider and capture its accepted version.
	ctx := t.Context()
	store := store_kvtx_inmem.NewStore()
	initial, _, owner := seedTestGenesisState(t, store)
	watch, lock, funcs := NewObjectStoreSOStateFuncs(ctx, store, "", &SOStateRuns{Reload: func() {}}, stateLayout)
	host := sobject.NewSOHost(ctx, watch, lock, testSharedObjectID, funcs)
	t.Cleanup(host.ClearContext)
	captured, err := funcs.Capture(ctx, testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer captured.Release()
	commit, err := funcs.PrepareCommit(ctx, testSharedObjectID, captured, initial.Clone(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Accept a local operation before the peer's stale result tries to commit.
	le := logrus.NewEntry(logrus.New())
	if _, _, err := host.AddLocalOperation(ctx, le, testStepFactorySet(), owner, []byte("concurrent intent")); err != nil {
		t.Fatal(err)
	}
	if err := commit(ctx); !errors.Is(err, sobject.ErrPreparedStateStale) {
		t.Fatalf("stale commit = %v", err)
	}
	current, err := host.GetHostState(ctx)
	if err != nil || len(current.GetOps()) != 1 {
		t.Fatalf("concurrent intent lost: %v", err)
	}

	// Prepare an accessible state, then commit a revocation under another writer.
	other, _, err := crypto.GenerateKeyPair(crypto.KeyType_Ed25519, 0)
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := peer.IDFromPrivateKey(other)
	if err != nil {
		t.Fatal(err)
	}
	config := current.Config.CloneVT()
	config.Participants = append(config.Participants, &sobject.SOParticipantConfig{PeerId: otherID.String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER})
	add, err := sobject.BuildSOConfigChange(testSharedObjectID, current.Config, config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ApplyConfigChange(ctx, add, nil); err != nil {
		t.Fatal(err)
	}
	current, err = host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	captured2, err := funcs.Capture(ctx, testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer captured2.Release()
	commit2, err := funcs.PrepareCommit(ctx, testSharedObjectID, captured2, current.Clone(), nil)
	if err != nil {
		t.Fatal(err)
	}
	localID, err := peer.IDFromPrivateKey(owner)
	if err != nil {
		t.Fatal(err)
	}
	removed := current.Clone()

	removed.Config.Participants = slices.DeleteFunc(removed.Config.Participants, func(p *sobject.SOParticipantConfig) bool { return p.GetPeerId() == localID.String() })
	remove, err := sobject.BuildSOConfigChange(testSharedObjectID, current.Config, removed.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT, other, nil)
	if err != nil {
		t.Fatal(err)
	}
	removed.Config, err = sobject.VerifyConfigChange(testSharedObjectID, current.Config, remove)
	if err != nil {
		t.Fatal(err)
	}

	if err := host.ImportPeerSnapshot(ctx, removed, []*sobject.SOConfigChange{remove}, localID, func(context.Context, *sobject.SOState) error {
		t.Error("revocation attempted to decrypt new content")
		return nil
	}); !errors.Is(err, sobject.ErrParticipantRevoked) {
		t.Fatalf("revocation = %v", err)
	}

	if err := commit2(ctx); !errors.Is(err, sobject.ErrPreparedStateStale) {
		t.Fatalf("commit after revocation = %v", err)
	}
	revoked, err := host.GetHostState(ctx)
	if err != nil || len(revoked.GetOps()) != 0 || len(revoked.GetKeyEpochs()) != 0 {
		t.Fatalf("revocation lost: %v", err)
	}

	// A cancelled prepared commit leaves both the watched and stored head unchanged.
	capture3, err := funcs.Capture(ctx, testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer capture3.Release()
	commit3, err := funcs.PrepareCommit(ctx, testSharedObjectID, capture3, revoked.Clone(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := commit3(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled commit = %v", err)
	}
	final, err := host.GetHostState(ctx)
	if err != nil || !final.EqualVT(revoked) {
		t.Fatalf("cancelled commit changed state: %v", err)
	}
}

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

// TestPeerImportStarvedByLocalWrites commits a local operation during every
// preparation, so each attempt goes stale. The import stops at the bound with
// the retryable starvation error and stores nothing, and each local write
// commits while preparation is still running.
func TestPeerImportStarvedByLocalWrites(t *testing.T) {
	// Mount a real state store and count the prepared commits.
	ctx := t.Context()
	store := store_kvtx_inmem.NewStore()
	initial, _, owner := seedTestGenesisState(t, store)
	watch, lock, funcs := NewObjectStoreSOStateFuncs(ctx, store, "", &SOStateRuns{Reload: func() {}}, stateLayout)
	var attempts int
	originalPrepare := funcs.PrepareCommit
	funcs.PrepareCommit = func(ctx context.Context, id string, capture *sobject.SOStateCapture, next *sobject.SOState, changes []*sobject.SOConfigChange) (func(context.Context) error, error) {
		attempts++
		return originalPrepare(ctx, id, capture, next, changes)
	}
	host := sobject.NewSOHost(ctx, watch, lock, testSharedObjectID, funcs)
	t.Cleanup(host.ClearContext)
	pid, err := peer.IDFromPrivateKey(owner)
	if err != nil {
		t.Fatal(err)
	}

	// Commit one local write inside each access check until limit, failing
	// instead of hanging if the write waited on the import.
	var writes int
	limit := 3
	validate := func(context.Context, *sobject.SOState) error {
		if writes == limit {
			return nil
		}
		done := make(chan error, 1)
		go func() {
			_, _, err := host.AddLocalOperation(ctx, logrus.NewEntry(logrus.New()), testStepFactorySet(), owner, nil)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				return err
			}
			writes++
			return nil
		case <-time.After(5 * time.Second):
			t.Fatal("local write waited on the peer import")
			return nil
		}
	}
	err = host.ImportPeerSnapshot(ctx, initial.Clone(), nil, pid, validate)
	if !errors.Is(err, sobject.ErrPeerImportStarved) {
		t.Fatalf("import = %v", err)
	}
	if attempts != 3 || writes != 3 {
		t.Fatalf("attempts=%d writes=%d, want 3 each", attempts, writes)
	}
	current, err := host.GetHostState(ctx)
	if err != nil || len(current.GetOps()) != writes {
		t.Fatalf("local writes lost or candidate stored: ops=%d err=%v", len(current.GetOps()), err)
	}

	// A user-initiated import backs off through starvation and completes on
	// the first attempt after the writes stop.
	attempts, writes, limit = 0, 0, 4
	if err := sobject.RetryStarvedImport(ctx, func(ctx context.Context) error {
		return host.ImportPeerSnapshot(ctx, initial.Clone(), nil, pid, validate)
	}); err != nil {
		t.Fatalf("retried import = %v", err)
	}
	if attempts != 5 || writes != 4 {
		t.Fatalf("retried attempts=%d writes=%d, want 5 and 4", attempts, writes)
	}
	current, err = host.GetHostState(ctx)
	if err != nil || len(current.GetOps()) != 7 {
		t.Fatalf("local writes lost: ops=%d err=%v", len(current.GetOps()), err)
	}
}
