package provider_local

import (
	"context"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
	store_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// configHistoryFaultStore injects the shared commit fault only in write transactions.
type configHistoryFaultStore struct {
	// backend serves reads without consuming the write fault.
	backend kvtx.Store
	// writes injects one retryable failure before committing the real transaction.
	writes *kvtest.FaultStore
}

// NewTransaction routes writes through the fault injector and reads to the backend.
func (s *configHistoryFaultStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	if write {
		return s.writes.NewTransaction(ctx, true)
	}
	return s.backend.NewTransaction(ctx, false)
}

// TestSOConfigHistoryRetainsHostChanges proves the real host persists signed
// lineage with configuration-only changes and reopens the committed state.
func TestSOConfigHistoryRetainsHostChanges(t *testing.T) {
	// Seed the genesis state in the real in-memory store.
	ctx := t.Context()
	backend := store_inmem.NewStore()
	initial, _, priv := seedTestGenesisState(t, backend)

	// Generate the reader key.
	readerKey, _, err := crypto.GenerateKeyPair(crypto.KeyType_Ed25519, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := peer.IDFromPrivateKey(readerKey)
	if err != nil {
		t.Fatal(err)
	}

	// Open a host over a store whose first commit fails.
	faults := kvtest.NewFaultStore(backend, kvtest.FaultBeforeCommit)
	store := &configHistoryFaultStore{backend: backend, writes: faults}
	watch, lock, syncFuncs := NewObjectStoreSOStateFuncs(ctx, store, "", &SOStateRuns{Reload: func() {}}, stateLayout)
	host := sobject.NewSOHost(ctx, watch, lock, testSharedObjectID, syncFuncs)
	t.Cleanup(host.ClearContext)

	// Add the reader through one retry.
	withReader := initial.GetConfig().CloneVT()
	withReader.Participants = append(withReader.Participants, &sobject.SOParticipantConfig{
		PeerId: reader.String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER,
	})
	entry, err := sobject.BuildSOConfigChange(testSharedObjectID, initial.GetConfig(), withReader, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ApplyConfigChange(ctx, entry, nil); err != nil {
		t.Fatal(err)
	}
	if faults.Opened() != 2 || faults.DelegatedCommits() != 1 {
		t.Fatalf("write attempts = %d, commits = %d", faults.Opened(), faults.DelegatedCommits())
	}

	// The config-only change keeps the signed checkpoint.
	accepted, err := host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.GetCheckpoint().EqualVT(initial.GetCheckpoint()) {
		t.Fatal("configuration-only mutation changed the signed checkpoint")
	}

	// Read state and its supporting entries from one committed snapshot.
	read, err := backend.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.Discard)
	checkpointData, found, err := read.Get(ctx, SOConfigHistoryCheckpointKey(testSharedObjectID))
	if err != nil || !found {
		t.Fatalf("checkpoint found = %v, error = %v", found, err)
	}
	checkpoint := &sobject.SharedObjectConfig{}
	if err := checkpoint.UnmarshalVT(checkpointData); err != nil {
		t.Fatal(err)
	}
	if !checkpoint.EqualVT(initial.GetConfig()) {
		t.Fatal("history checkpoint is not the genesis configuration")
	}

	// The retained entry is the signed change.
	entryData, found, err := read.Get(ctx, SOConfigHistoryEntryKey(testSharedObjectID, accepted.GetConfig().GetConfigChainHash()))
	if err != nil || !found {
		t.Fatalf("entry found = %v, error = %v", found, err)
	}
	retained := &sobject.SOConfigChange{}
	if err := retained.UnmarshalVT(entryData); err != nil {
		t.Fatal(err)
	}
	if !retained.EqualVT(entry) {
		t.Fatal("retained entry differs from the signed mutation")
	}
	read.Discard()

	// A fresh provider instance must recover exactly the committed host state.
	watchAgain, lockAgain, syncAgain := NewObjectStoreSOStateFuncs(ctx, backend, "", &SOStateRuns{Reload: func() {}}, stateLayout)
	reopened := sobject.NewSOHost(ctx, watchAgain, lockAgain, testSharedObjectID, syncAgain)
	t.Cleanup(reopened.ClearContext)
	got, err := reopened.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(accepted) {
		t.Fatal("reopened state differs from committed state")
	}

	// Reject callback configuration tampering before publishing state or history.
	next, err := sobject.BuildSOConfigChange(testSharedObjectID, accepted.GetConfig(), accepted.GetConfig(), sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ApplyConfigChange(ctx, next, func(state *sobject.SOState) error {
		state.Config.Participants[0].Role = sobject.SOParticipantRole_SOParticipantRole_READER
		return nil
	}); err == nil {
		t.Fatal("accepted state that did not match signed configuration history")
	}
	got, err = host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(accepted) {
		t.Fatal("failed write changed the visible host state")
	}

	// The next valid transition must extend retained history without replacing its checkpoint.
	if err := host.ApplyConfigChange(ctx, next, nil); err != nil {
		t.Fatal(err)
	}
	got, err = host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := sobject.VerifyConfigChainSuffix(testSharedObjectID, accepted.GetConfig(), got.GetConfig(), []*sobject.SOConfigChange{next}); err != nil {
		t.Fatal(err)
	}

	// The checkpoint is unchanged.
	read, err = backend.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.Discard)
	checkpointData, found, err = read.Get(ctx, SOConfigHistoryCheckpointKey(testSharedObjectID))
	if err != nil || !found {
		t.Fatalf("retained checkpoint found = %v, error = %v", found, err)
	}
	retainedCheckpoint := &sobject.SharedObjectConfig{}
	if err := retainedCheckpoint.UnmarshalVT(checkpointData); err != nil {
		t.Fatal(err)
	}
	if !retainedCheckpoint.EqualVT(checkpoint) {
		t.Fatal("later mutation replaced the history checkpoint")
	}

	// The new entry is retained.
	entryData, found, err = read.Get(ctx, SOConfigHistoryEntryKey(testSharedObjectID, got.GetConfig().GetConfigChainHash()))
	if err != nil || !found {
		t.Fatalf("later entry found = %v, error = %v", found, err)
	}
	retained = &sobject.SOConfigChange{}
	if err := retained.UnmarshalVT(entryData); err != nil {
		t.Fatal(err)
	}
	if !retained.EqualVT(next) {
		t.Fatal("later signed entry was not retained")
	}
	read.Discard()

	// Cloud projections may reorder membership without changing signed authority.
	ordered := got.GetConfig().CloneVT()
	projection, err := sobject.BuildSOConfigChange(testSharedObjectID, ordered, ordered, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ApplyConfigChange(ctx, projection, func(state *sobject.SOState) error {
		slices.Reverse(state.Config.Participants)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	projected, err := host.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := sobject.VerifyConfigChainSuffix(testSharedObjectID, ordered, projected.GetConfig(), []*sobject.SOConfigChange{projection}); err != nil {
		t.Fatal(err)
	}
}

// _ is a type assertion
var _ kvtx.Store = (*configHistoryFaultStore)(nil)

// TestSOConfigHistoryMergesOldHandover checks the retained history of a merge
// that absorbs a checkpoint handover for the second time, after the owner it
// named gave the checkpoints back. The merge leaves them with the checkpointer,
// and a host opened again serves a history from either branch that verifies.
func TestSOConfigHistoryMergesOldHandover(t *testing.T) {
	// Owner W is listed first but off the roster, so owner C checkpoints.
	ctx := t.Context()
	genesisState, genesis, first := seedTestGenesisState(t, store_inmem.NewStore())
	const w, c, o = 0, 1, 2
	keys, ids := []crypto.PrivKey{first, nil, nil}, make([]peer.ID, 3)
	config := genesisState.GetConfig().CloneVT()
	for i := range keys {
		// Add each new owner to the config.
		var err error
		if i != w {
			if keys[i], _, err = crypto.GenerateKeyPair(crypto.KeyType_Ed25519, 0); err != nil {
				t.Fatal(err)
			}
		}
		if ids[i], err = peer.IDFromPrivateKey(keys[i]); err != nil {
			t.Fatal(err)
		}
		if i != w {
			config.Participants = append(config.Participants, &sobject.SOParticipantConfig{
				PeerId: ids[i].String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER,
			})
		}
	}
	config.RosterDroppedPeerIds = []string{ids[w].String()}
	base, err := sobject.BuildSOConfigChange(testSharedObjectID, genesisState.GetConfig(), config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	state := genesisState.CloneVT()
	if state.Config, err = sobject.VerifyConfigChange(testSharedObjectID, state.GetConfig(), base); err != nil {
		t.Fatal(err)
	}
	fork := state.GetConfig().GetConfigChainHash()

	// Give each owner a store that holds this state and its history.
	open := func(store kvtx.Store, i int) *sobject.SOHost {
		watch, lock, syncFuncs := NewObjectStoreSOStateFuncs(ctx, store, ids[i], &SOStateRuns{Reload: func() {}}, stateLayout)
		syncFuncs.LocalAuthority = &sobject.SOLocalAuthority{PrivKey: keys[i], Lifetime: ctx}
		host := sobject.NewSOHost(ctx, watch, lock, testSharedObjectID, syncFuncs)
		t.Cleanup(host.ClearContext)
		return host
	}
	var stores [3]kvtx.Store
	var hosts [3]*sobject.SOHost
	for i := range hosts {
		stores[i] = store_inmem.NewStore()
		if err := kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
			return stores[i].NewTransaction(ctx, true)
		}, func(ctx context.Context, tx kvtx.Tx) error {
			if err := WriteSOConfigHistory(ctx, tx, testSharedObjectID, genesis.GetConfig(), state.GetConfig(), []*sobject.SOConfigChange{genesis, base}); err != nil {
				return err
			}
			return ReplaceSOState(ctx, tx, testSharedObjectID, state)
		}); err != nil {
			t.Fatal(err)
		}
		hosts[i] = open(stores[i], i)
	}

	// held reads a host's state. touch signs a change of no field.
	held := func(i int) *sobject.SOState {
		t.Helper()
		state, err := hosts[i].GetHostState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	touch := func(i int) {
		t.Helper()
		current := held(i).GetConfig()
		change, err := sobject.BuildSOConfigChange(testSharedObjectID, current, current, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, keys[i], nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := hosts[i].ApplyConfigChange(ctx, change, nil); err != nil {
			t.Fatal(err)
		}
	}

	// roster moves the checkpoints. adopt and merge take in another host's state.
	roster := func(i int, dropped ...string) {
		t.Helper()
		if _, err := sobject.SetSORoster(ctx, hosts[i], dropped, keys[i]); err != nil {
			t.Fatal(err)
		}
	}
	adopt := func(to, from int) {
		t.Helper()
		next := held(from)
		suffix, err := hosts[from].ReadConfigHistory(ctx, held(to).GetConfig().GetConfigChainHash(), next.GetConfig().GetConfigChainHash())
		if err != nil {
			t.Fatal(err)
		}
		if err := hosts[to].ImportPeerSnapshot(ctx, next, suffix, ids[to], nil); err != nil {
			t.Fatal(err)
		}
	}
	merge := func(to, from int) {
		t.Helper()
		next := held(from)
		branch, err := hosts[from].ReadConfigHistory(ctx, fork, next.GetConfig().GetConfigChainHash())
		if err != nil {
			t.Fatal(err)
		}
		if err := hosts[to].MergePeerBranch(ctx, next, fork, branch, keys[to], nil); err != nil {
			t.Fatal(err)
		}
	}

	// C hands the checkpoints to W, and O changes a setting on the handover. C
	// merges the handover onto W's longer chain, and W gives them back.
	roster(c)
	adopt(o, c)
	touch(o)
	stale := held(o).GetConfig()
	touch(w)
	touch(w)
	merge(c, w)
	adopt(w, c)
	roster(w, ids[w].String())
	adopt(c, w)

	// O merges its branch, which holds the handover, and is opened again.
	merge(o, c)
	hosts[o] = open(stores[o], o)
	merged := held(o).GetConfig()
	if merged.Checkpointer() != ids[c].String() {
		t.Fatalf("%s checkpoints after the merge; want C", merged.Checkpointer())
	}
	record, err := hosts[o].ReadConfigEntry(ctx, merged.GetConfigChainHash())
	if err != nil {
		t.Fatal(err)
	}
	if record.GetChangeType() != sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE {
		t.Fatalf("head of O is a %v; want its merge", record.GetChangeType())
	}

	// The history verifies from either branch, and the others adopt it.
	for _, from := range []*sobject.SharedObjectConfig{stale, held(c).GetConfig()} {
		suffix, err := hosts[o].ReadConfigHistory(ctx, from.GetConfigChainHash(), merged.GetConfigChainHash())
		if err != nil {
			t.Fatal(err)
		}
		if err := sobject.VerifyConfigChainSuffix(testSharedObjectID, from, merged, suffix); err != nil {
			t.Fatal(err)
		}
	}
	adopt(c, o)
	adopt(w, o)
	if !sobject.EqualSOConfigs(held(c).GetConfig(), merged) || !sobject.EqualSOConfigs(held(w).GetConfig(), merged) {
		t.Fatal("the owners hold different configs")
	}
}
