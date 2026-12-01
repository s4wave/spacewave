package provider_spacewave

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx/hashmap"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// TestCloudPeerImportCommitsWithoutPublication proves cloud imports use durable
// local storage, reject failed writes and stale responses, and survive reopening.
func TestCloudPeerImportCommitsWithoutPublication(t *testing.T) {
	// Any HTTP request would violate the peer-import boundary.
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)

	// Sign a genesis state as the only owner.
	ctx := t.Context()
	priv, pid := generateTestKeypair(t)
	client := NewSessionClient(server.Client(), server.URL, DefaultSigningEnvPrefix, priv, pid.String())
	initial, genesis, err := sobject.BuildGenesisSOState(logrus.NewEntry(logrus.New()), testStepFactorySet(), testSharedObjectID, priv, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Build the verified cache for the genesis config.
	cache := &api.VerifiedSOStateCache{
		GenesisHash: initial.Config.ConfigChainHash, VerifiedConfigChainHash: initial.Config.ConfigChainHash,
		CurrentConfig: initial.Config,
	}

	// Persist the cache and its genesis entry.
	account := &ProviderAccount{objStore: hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]())}
	if err := account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, []*sobject.SOConfigChange{genesis}); err != nil {
		t.Fatal(err)
	}

	// Fail cache writes until released.
	failed := errors.New("injected cache write failure")
	var failWrite atomic.Bool
	failWrite.Store(true)
	persist := func(ctx context.Context, next *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		if failWrite.Load() {
			return failed
		}
		return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, next, changes)
	}

	// Open a host over the failing writes and the account's retained history.
	read := func(ctx context.Context, hash []byte) (*sobject.SOConfigChange, error) {
		return account.readVerifiedSOHistoryEntry(ctx, testSharedObjectID, hash)
	}
	open := func(cache *api.VerifiedSOStateCache) *cloudSOHost {
		host := newCloudSOHost(
			logrus.New().WithField("test", t.Name()),
			client,
			testSharedObjectID,
			"",
			nil,
			priv,
			pid,
			nil,
			cache,
			cloudSOHostHooks{
				persistVerifiedStateCache: persist,
				readRetainedConfigChange:  read,
			},
			nil,
		)
		if cache.GetPeerState() == nil {
			acceptTestState(host, initial)
		}
		host.soHost.SetContext(ctx)
		t.Cleanup(host.soHost.ClearContext)
		return host
	}
	host := open(cache)

	// Sign a newer checkpoint under an invite change.
	change, err := sobject.BuildSOConfigChange(testSharedObjectID, initial.Config, initial.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	candidate := initial.CloneVT()
	candidate.Config, err = sobject.VerifyConfigChange(testSharedObjectID, initial.Config, change)
	if err != nil {
		t.Fatal(err)
	}
	candidate = advanceTestCheckpoint(t, candidate, priv, "trusted checkpoint")

	// Failure leaves the held authority, watched state and saved cache unchanged.
	if err := host.soHost.ImportPeerSnapshot(ctx, candidate, []*sobject.SOConfigChange{change}, pid, nil); !errors.Is(err, failed) {
		t.Fatalf("failed import = %v", err)
	}
	saved, err := account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
	if err != nil || !saved.EqualVT(cache) || !host.stateCtr.GetValue().EqualVT(initial) {
		t.Fatalf("failed import changed accepted data: %v", err)
	}

	// An uncertain persist retires the old mount even when the test's callback
	// happened to store nothing. A replacement settles from the saved cache.
	if err := host.soHost.ImportPeerSnapshot(ctx, candidate, []*sobject.SOConfigChange{change}, pid, nil); !errors.Is(err, sobject.ErrMountReloading) {
		t.Fatalf("retired host import = %v", err)
	}
	host = open(saved)

	// Commit through the replacement mount and the real account store.
	failWrite.Store(false)
	if err := host.soHost.ImportPeerSnapshot(ctx, candidate, []*sobject.SOConfigChange{change}, pid, nil); err != nil {
		t.Fatal(err)
	}
	saved, err = account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}

	// Reopen without HTTP seeding.
	reopened := open(saved)

	got, err := reopened.soHost.GetHostState(ctx)
	if err != nil || !got.EqualVT(candidate) {
		t.Fatalf("reopened peer state mismatch: %v", err)
	}
	suffix, err := reopened.soHost.ReadConfigHistory(ctx, initial.Config.ConfigChainHash, candidate.Config.ConfigChainHash)
	if err != nil || len(suffix) != 1 || !suffix[0].EqualVT(change) {
		t.Fatalf("reopened peer history mismatch: %v", err)
	}

	// A cloud response prepared before the import cannot roll back its checkpoint or authority.
	stale := initial.CloneVT()
	stale.Config = candidate.Config.CloneVT()
	if err := reopened.handleStateDelta(ctx, &api.SOStateMessage{Seqno: 99, Content: &api.SOStateMessage_Snapshot{Snapshot: stale}}); err != nil {
		t.Fatal(err)
	}
	if !reopened.stateCtr.GetValue().EqualVT(candidate) {
		t.Fatal("stale cloud response changed accepted peer state")
	}

	// Hold peer persistence while a cloud completion tries to publish an older checkpoint.
	persisting, allowCommit := make(chan struct{}), make(chan struct{})
	var newer *sobject.SOState
	var blocked bool
	reopened.persistVerifiedStateCache = func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		if cache.GetPeerState().GetCheckpoint().EqualVT(newer.GetCheckpoint()) && !blocked {
			blocked = true
			close(persisting)
			select {
			case <-allowCommit:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return persist(ctx, cache, changes)
	}

	// Sign an older cloud checkpoint and a newer peer checkpoint after it.
	late := advanceTestCheckpoint(t, candidate, priv, "delayed cloud checkpoint")
	newer = advanceTestCheckpoint(t, late, priv, "newer peer checkpoint")

	// The peer import blocks in persistence before it becomes visible.
	peerDone, cloudDone := make(chan error, 1), make(chan error, 1)
	go func() { peerDone <- reopened.soHost.ImportPeerSnapshot(ctx, newer, nil, pid, nil) }()
	select {
	case <-persisting:
	case <-time.After(time.Second):
		t.Fatal("peer import did not enter persistence")
	}
	if !reopened.stateCtr.GetValue().EqualVT(candidate) {
		t.Fatal("peer state became visible before persistence")
	}

	// A cloud completion races the peer commit and loses.
	cloudStarted := make(chan struct{})
	go func() {
		close(cloudStarted)
		cloudDone <- reopened.handleStateDelta(ctx, &api.SOStateMessage{Seqno: 100, Content: &api.SOStateMessage_Snapshot{Snapshot: late}})
	}()
	<-cloudStarted
	close(allowCommit)
	if err := <-peerDone; err != nil {
		t.Fatal(err)
	}
	if err := <-cloudDone; err != nil {
		t.Fatal(err)
	}
	if !reopened.stateCtr.GetValue().EqualVT(newer) || reopened.pending != nil {
		t.Fatal("delayed cloud completion overwrote the peer winner or created a publication")
	}

	// Later valid cloud progress also advances the durable checkpoint used on restart.
	cloudNext := advanceTestCheckpoint(t, newer, priv, "latest cloud checkpoint")
	if err := reopened.handleStateDelta(ctx, &api.SOStateMessage{Seqno: 101, Content: &api.SOStateMessage_Snapshot{Snapshot: cloudNext}}); err != nil {
		t.Fatal(err)
	}
	saved, err = account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
	if err != nil || !saved.GetPeerState().EqualVT(cloudNext) {
		t.Fatalf("cloud progress did not update the durable peer snapshot: %v", err)
	}
	// Preparing a peer state must not resurrect a cloud obligation acknowledged
	// without changing the accepted SOState.
	release, err := reopened.lockAccept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pending := reopened.buildVerifiedStateCache()
	pending.PendingPublication = &api.PendingSOPublication{Checkpoint: cloudNext.GetCheckpoint()}
	if err := persist(ctx, pending, nil); err != nil {
		release()
		t.Fatal(err)
	}
	reopened.pending = pending.PendingPublication
	release()
	captured, err := reopened.capturePeerState(ctx, testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer captured.Release()
	prepared, err := reopened.preparePeerCommit(ctx, testSharedObjectID, captured, &sobject.SOHeld{State: cloudNext.Clone()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	release, err = reopened.lockAccept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	acknowledged := reopened.buildVerifiedStateCache()
	acknowledged.PendingPublication = nil
	if err := persist(ctx, acknowledged, nil); err != nil {
		release()
		t.Fatal(err)
	}
	reopened.pending = nil
	release()
	if err := prepared(ctx); !errors.Is(err, sobject.ErrPreparedStateStale) {
		t.Fatalf("acknowledged obligation overwritten: %v", err)
	}
	saved, err = account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
	if err != nil || saved.GetPendingPublication() != nil {
		t.Fatalf("acknowledgment lost: %v", err)
	}

	// A no-op commit writes nothing, so it leaves a concurrent capture fresh.
	first, err := reopened.capturePeerState(ctx, testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second, err := reopened.capturePeerState(ctx, testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	for _, capture := range []*sobject.SOStateCapture{first, second} {
		noop, err := reopened.preparePeerCommit(ctx, testSharedObjectID, capture, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := noop(ctx); err != nil {
			t.Fatalf("no-op commit after another no-op = %v", err)
		}
	}

	if requests.Load() != 0 {
		t.Fatalf("peer import made %d HTTP requests", requests.Load())
	}
}

// TestCloudAnchorOnlyPeerImport proves a host mounted from a verified anchor
// without content admits peer config and hydrates from a peer with the cloud
// down, never rolls its authority or checkpoint back to the cloud, takes a
// revocation on the anchor alone, and that without the anchor the cloud is
// still required.
func TestCloudAnchorOnlyPeerImport(t *testing.T) {
	// Serve the configured state and chain, and fail every other request.
	var requests atomic.Int32
	var stateBody, chainBody atomic.Pointer[[]byte]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body := stateBody.Load()
		if r.URL.Path == "/api/sobject/"+testSharedObjectID+"/config-chain" {
			body = chainBody.Load()
		}
		if body == nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(*body)
	}))
	t.Cleanup(server.Close)

	// Persist a genesis anchor without content.
	ctx := t.Context()
	priv, pid := generateTestKeypair(t)
	client := NewSessionClient(server.Client(), server.URL, DefaultSigningEnvPrefix, priv, pid.String())
	initial, genesis, err := sobject.BuildGenesisSOState(logrus.NewEntry(logrus.New()), testStepFactorySet(), testSharedObjectID, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	cache := &api.VerifiedSOStateCache{
		GenesisHash: initial.Config.ConfigChainHash, VerifiedConfigChainHash: initial.Config.ConfigChainHash,
		VerifiedConfigChainSeqno: initial.Config.ConfigChainSeqno, CurrentConfig: initial.Config, KeyEpochs: initial.KeyEpochs,
	}
	account := &ProviderAccount{objStore: hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]())}
	if err := account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, []*sobject.SOConfigChange{genesis}); err != nil {
		t.Fatal(err)
	}

	// Open hosts over the account store, trusting the anchor as the mount does.
	persist := func(ctx context.Context, next *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, next, changes)
	}
	read := func(ctx context.Context, hash []byte) (*sobject.SOConfigChange, error) {
		return account.readVerifiedSOHistoryEntry(ctx, testSharedObjectID, hash)
	}
	open := func(cache *api.VerifiedSOStateCache, bootstrap bool) *cloudSOHost {
		anchor := bootstrap && validateVerifiedAnchor(ctx, testSharedObjectID, cache, read) == nil
		if bootstrap && !anchor {
			t.Fatal("persisted anchor does not validate")
		}
		host := newCloudSOHost(
			logrus.New().WithField("test", t.Name()), client, testSharedObjectID, "", nil, priv, pid, nil, cache,
			cloudSOHostHooks{persistVerifiedStateCache: persist, readRetainedConfigChange: read, anchor: anchor},
			nil,
		)
		host.soHost.SetContext(ctx)
		t.Cleanup(host.soHost.ClearContext)
		return host
	}
	anchorOnly := func(host *cloudSOHost, seqno uint64) {
		t.Helper()
		held := host.heldCtr.GetValue()
		if held == nil || held.Phase != sobject.SOHeldAnchorOnly || host.stateCtr.GetValue() != nil {
			t.Fatalf("host does not hold the anchor alone: %+v", held)
		}
		if got := held.GetState().GetConfig().GetConfigChainSeqno(); got != seqno {
			t.Fatalf("held anchor at seqno %d, want %d", got, seqno)
		}
	}
	host := open(cache, true)
	anchorOnly(host, 0)

	// A peer's invite change advances the anchor without content.
	invite, err := sobject.BuildSOConfigChange(testSharedObjectID, initial.Config, initial.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if adopted, err := host.soHost.ImportPeerConfig(ctx, []*sobject.SOConfigChange{invite}, pid, nil); err != nil || adopted != 1 {
		t.Fatalf("anchor config import = %d, %v", adopted, err)
	}
	anchorOnly(host, 1)
	anchored, err := account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
	if err != nil || anchored.GetVerifiedConfigChainSeqno() != 1 || anchored.GetPeerState() != nil {
		t.Fatalf("anchor advance not persisted alone: %v", err)
	}

	// A remount reads the advanced anchor.
	host = open(anchored, true)
	anchorOnly(host, 1)

	// A cloud state behind the anchor is refused even with a valid chain.
	stateBody.Store(new(mustMarshalVT(t, &api.SOStateMessage{Seqno: 1, Content: &api.SOStateMessage_Snapshot{Snapshot: initial}})))
	chainBody.Store(new(mustMarshalVT(t, &sobject.SOConfigChainResponse{ConfigChanges: []*sobject.SOConfigChange{genesis}})))
	if err := host.pullState(ctx, SeedReasonColdSeed); err != nil {
		t.Fatal(err)
	}
	anchorOnly(host, 1)
	if host.verifiedConfigChainSeqno != 1 {
		t.Fatalf("cloud state rolled the verified head back to %d", host.verifiedConfigChainSeqno)
	}

	// The lagging cloud does not end the run: the seed retries until the
	// deadline, leaving the anchor open to peers.
	seedCtx, cancelSeed := context.WithTimeout(ctx, time.Second)
	err = host.awaitInitialState(seedCtx)
	cancelSeed()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("seed against a lagging cloud = %v, want the deadline", err)
	}
	anchorOnly(host, 1)

	// A config change off the held head is refused, though the anchor holds
	// no content to check it against.
	_, pid3 := generateTestKeypair(t)
	forked := initial.Config.CloneVT()
	forked.Participants = append(forked.Participants, &sobject.SOParticipantConfig{PeerId: pid3.String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER})
	fork, err := sobject.BuildSOConfigChange(testSharedObjectID, initial.Config, forked, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.acceptConfigMutation(ctx, fork, nil, nil, false); err == nil {
		t.Fatal("config change off the held anchor accepted")
	}
	if head := host.heldCtr.GetValue().GetState().GetConfig().GetConfigChainHash(); !bytes.Equal(head, anchored.GetVerifiedConfigChainHash()) {
		t.Fatal("config change off the held anchor replaced it")
	}

	// A snapshot carrying the anchor alone, with no signed checkpoint, does
	// not hydrate it: no signature backs its claim that the object is empty.
	bare := host.heldCtr.GetValue().GetState().CloneVT()
	if err := host.soHost.ImportPeerSnapshot(ctx, bare, nil, pid, nil); err == nil {
		t.Fatal("unsigned empty snapshot hydrated the anchor")
	}
	anchorOnly(host, 1)

	// A peer snapshot proven from the anchor hydrates the host with no cloud request.
	requests.Store(0)
	stateBody.Store(nil)
	chainBody.Store(nil)
	candidate := initial.CloneVT()
	candidate.Config = host.heldCtr.GetValue().GetState().GetConfig().CloneVT()
	late := advanceTestCheckpoint(t, candidate, priv, "delayed cloud checkpoint")
	newer := advanceTestCheckpoint(t, late, priv, "peer checkpoint")
	if err := host.soHost.ImportPeerSnapshot(ctx, newer, nil, pid, nil); err != nil {
		t.Fatal(err)
	}
	if held := host.heldCtr.GetValue(); !held.HasContent() || !host.stateCtr.GetValue().EqualVT(newer) {
		t.Fatal("peer snapshot did not hydrate the anchor")
	}
	if requests.Load() != 0 {
		t.Fatalf("anchor hydration made %d HTTP requests", requests.Load())
	}
	saved, err := account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
	if err != nil || !saved.GetPeerState().EqualVT(newer) {
		t.Fatalf("hydrated content not persisted: %v", err)
	}

	// An older cloud checkpoint arriving after the peer's does not roll it back.
	stateBody.Store(new(mustMarshalVT(t, &api.SOStateMessage{Seqno: 2, Content: &api.SOStateMessage_Snapshot{Snapshot: late}})))
	if err := host.pullState(ctx, SeedReasonColdSeed); err != nil {
		t.Fatal(err)
	}
	if got := host.stateCtr.GetValue(); got.GetCheckpoint() == nil || !got.GetCheckpoint().EqualVT(newer.GetCheckpoint()) {
		t.Fatal("older cloud checkpoint rolled back the peer checkpoint")
	}
	stateBody.Store(nil)
	requests.Store(0)

	// A second owner removes this peer; the anchor alone takes the revocation.
	if err := account.writeVerifiedSOStateCache(ctx, testSharedObjectID, anchored, nil); err != nil {
		t.Fatal(err)
	}
	revoked := open(anchored, true)
	priv2, pid2 := generateTestKeypair(t)
	config := anchored.GetCurrentConfig()
	added := config.CloneVT()
	added.Participants = append(added.Participants, &sobject.SOParticipantConfig{PeerId: pid2.String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER})
	add, err := sobject.BuildSOConfigChange(testSharedObjectID, config, added, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if config, err = sobject.VerifyConfigChange(testSharedObjectID, config, add); err != nil {
		t.Fatal(err)
	}
	removed := config.CloneVT()
	removed.Participants = removed.Participants[1:]
	remove, err := sobject.BuildSOConfigChange(testSharedObjectID, config, removed, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT, priv2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := revoked.soHost.ImportPeerConfig(ctx, []*sobject.SOConfigChange{add, remove}, pid, nil); !errors.Is(err, sobject.ErrParticipantRevoked) {
		t.Fatalf("anchor revocation = %v", err)
	}
	anchorOnly(revoked, 3)
	saved, err = account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
	if err != nil || saved.GetVerifiedConfigChainSeqno() != 3 || saved.GetPeerState() != nil {
		t.Fatalf("revocation not persisted on the anchor alone: %v", err)
	}
	for _, participant := range saved.GetCurrentConfig().GetParticipants() {
		if participant.GetPeerId() == pid.String() {
			t.Fatal("persisted config still holds the revoked peer")
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("anchor revocation made %d HTTP requests", requests.Load())
	}

	// Without anchor bootstrap the host holds nothing and needs the cloud.
	off := open(anchored, false)
	if held := off.heldCtr.GetValue(); held != nil {
		t.Fatalf("host without anchor bootstrap holds %+v", held)
	}
	offCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := off.soHost.ImportPeerConfig(offCtx, []*sobject.SOConfigChange{add}, pid, nil); err == nil {
		t.Fatal("config import without anchor bootstrap succeeded with the cloud down")
	}
	if requests.Load() == 0 {
		t.Fatal("config import without anchor bootstrap did not seed from the cloud")
	}
}

// advanceTestCheckpoint returns state advanced to the next checkpoint, signed
// with priv, holding data.
func advanceTestCheckpoint(t *testing.T, state *sobject.SOState, priv crypto.PrivKey, data string) *sobject.SOState {
	// Adopt the next checkpoint signed by priv.
	t.Helper()
	checkpoint, err := state.BuildNextCheckpoint(testSharedObjectID, priv, []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	next := state.CloneVT()
	if err := next.AdoptCheckpoint(testSharedObjectID, checkpoint); err != nil {
		t.Fatal(err)
	}
	return next
}
