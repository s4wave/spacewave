package provider_local

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/ulid"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/refscan"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/net/peer"
)

type replicaDestination struct {
	sobject.SharedObject
	store *BlockStore
}

func (r *replicaDestination) GetBlockStore() bstore.BlockStore {
	return r.store
}

// TestAccountReplicaCopyFollowsParticipantGrants resumes an incomplete graph
// when the existing peer grants access without publishing another World.
func TestAccountReplicaCopyFollowsParticipantGrants(t *testing.T) {
	// Retain both authenticated providers and their existing DEX stream.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	peers := newDEXRolePeers(t, ctx)
	owner, replica := peers.objects[0], peers.objects[1]
	requester := peers.sessions[1].GetPeerId().String()

	// Revoke only the Session, leaving the replica's storage grant to sync state.
	removed, err := sobject.RemoveSOParticipant(ctx, owner.soHost, requester, owner.GetPrivKey(), nil)
	if err != nil || !removed {
		t.Fatalf("remove requester = %v/%v", removed, err)
	}
	states, releaseStates, err := replica.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseStates()
	if _, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return !slices.ContainsFunc(state.GetConfig().GetParticipants(), func(p *sobject.SOParticipantConfig) bool {
			return p.GetPeerId() == requester
		}), nil
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Publish a graph that the revoked requester cannot fetch yet.
	entries := peers.accounts[0].soListCtr.GetValue().GetSharedObjects()
	i := slices.IndexFunc(entries, func(entry *sobject.SharedObjectListEntry) bool {
		return entry.GetRef().GetProviderResourceRef().GetId() == owner.GetSharedObjectID()
	})
	if i == -1 {
		t.Fatal("source object is absent from account")
	}
	leaf, payload := seedProviderReplicaPayload(ctx, t, peers.accounts[0], peers.accounts[0], entries[i].GetRef())
	state := &copyProgressBoard{}
	done := make(chan error, 1)
	go func() {
		done <- peers.accounts[1].runAccountReplicaCopy(ctx, replica, state, peers.exchanges[1])
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Observe the completed denied walk before restoring its authority.
	denied := waitReplicaCopyProgress(ctx, t, state, replica.GetSharedObjectID(), false)
	starts := peers.exchanges[1].GetSessionStarts()

	// Restore the same Session's grant on the same published graph and stream.
	var requesterBundle *peer.PeerKeyBundle
	if bpk, ok := peers.sessions[1].GetPrivKey().(peer.BundlePrivKey); ok {
		requesterBundle = bpk.GetKeyBundle()
	}
	if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, owner.soHost, owner.GetSharedObjectID(), owner.GetPrivKey(), owner.GetPeerID().String(), requester, peers.sessions[1].GetPrivKey().GetPublic(), requesterBundle, sobject.SOParticipantRole_SOParticipantRole_WRITER, "", "", nil); err != nil {
		t.Fatal(err)
	}
	completed := waitReplicaCopyProgress(ctx, t, state, replica.GetSharedObjectID(), true)
	if !denied.GetHead().EqualVT(completed.GetHead()) || peers.exchanges[1].GetSessionStarts() != starts {
		t.Fatal("copy required another World or DEX session")
	}
	data, found, err := replica.GetBlockStore().GetBlock(ctx, leaf)
	if err != nil || !found || string(data) != string(payload) {
		t.Fatalf("replica leaf after grant: found=%v err=%v", found, err)
	}
}

// TestAccountReplicaCopyRereadsHolesOnSessionStart copies a graph whose leaf
// no peer holds, then returns the leaf to the owner and restarts the owner's
// transport. The replica's new peer session alone must read the known-absent
// hole again and complete the copy of the same head.
func TestAccountReplicaCopyRereadsHolesOnSessionStart(t *testing.T) {
	// Seed the owner's graph and evict its leaf from both peers' Volumes,
	// keeping the bytes. The owner goes first so the replica cannot fetch
	// the leaf back. A bucket's RmBlock only releases its hold.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	peers := newDEXRolePeers(t, ctx)
	owner, replica := peers.objects[0], peers.objects[1]
	entries := peers.accounts[0].soListCtr.GetValue().GetSharedObjects()
	i := slices.IndexFunc(entries, func(entry *sobject.SharedObjectListEntry) bool {
		return entry.GetRef().GetProviderResourceRef().GetId() == owner.GetSharedObjectID()
	})
	if i == -1 {
		t.Fatal("source object is absent from account")
	}
	leaf, payload := seedProviderReplicaPayload(ctx, t, peers.accounts[0], peers.accounts[0], entries[i].GetRef())
	ownerStore := owner.GetBlockStore()
	for _, account := range peers.accounts {
		if err := account.vol.RmBlock(ctx, leaf); err != nil {
			t.Fatal(err)
		}
	}

	// Copy until the walk records the leaf as a hole.
	state := &copyProgressBoard{}
	done := make(chan error, 1)
	go func() {
		done <- peers.accounts[1].runAccountReplicaCopy(ctx, replica, state, peers.exchanges[1])
	}()
	defer func() {
		cancel()
		<-done
	}()
	holed := waitReplicaCopyProgress(ctx, t, state, replica.GetSharedObjectID(), false)
	starts := peers.exchanges[1].GetSessionStarts()

	// Return the leaf to the owner, then restart the owner's transport so a
	// new peer session starts at the replica.
	ref, _, err := ownerStore.PutBlock(ctx, payload, &block.PutOpts{RefsKnown: true})
	if err != nil || !ref.EqualVT(leaf) {
		t.Fatalf("restore leaf = %v/%v, want %v", ref, err, leaf)
	}
	peers.accounts[0].StopP2PSync()
	peers.accounts[0].StopSessionTransport()
	if err := peers.accounts[0].EnsureConfiguredSessionTransport(ctx, peers.sessions[0].GetPrivKey()); err != nil {
		t.Fatal(err)
	}
	if err := peers.accounts[0].StartPersistentP2PSync(ctx, peers.accounts[0].GetSessionTransport()); err != nil {
		t.Fatal(err)
	}

	// The session start completes the copy of the same head.
	completed := waitReplicaCopyProgress(ctx, t, state, replica.GetSharedObjectID(), true)
	if !holed.GetHead().EqualVT(completed.GetHead()) {
		t.Fatal("copy required another World")
	}
	if peers.exchanges[1].GetSessionStarts() == starts {
		t.Fatal("copy completed without a peer session start")
	}
	data, found, err := replica.GetBlockStore().GetBlock(ctx, leaf)
	if err != nil || !found || string(data) != string(payload) {
		t.Fatalf("replica leaf after session start: found=%v err=%v", found, err)
	}
}

// waitReplicaCopyProgress waits until the copy of id publishes a completed
// walk, or a failed one when complete is false, and returns its progress.
func waitReplicaCopyProgress(ctx context.Context, t *testing.T, state *copyProgressBoard, id string, complete bool) *AccountReplicaCopyState {
	t.Helper()
	for {
		// Read progress and subscribe to its next change under one lock.
		var progress *AccountReplicaCopyState
		var wait <-chan struct{}
		state.bcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			progress = state.progress[id].CloneVT()
			wait = getWait()
		})

		// Finish only after the walk publishes the requested outcome.
		if progress != nil && (complete && progress.GetComplete() || !complete && progress.GetError() != "") {
			return progress
		}

		// Await a real progress transition or the test's failure deadline.
		select {
		case <-ctx.Done():
			t.Fatalf("wait for copy complete=%v: %v; progress=%v", complete, ctx.Err(), progress)
		case <-wait:
		}
	}
}

// TestAccountReplicaCopyRetainsCompletedSubtrees copies a complete graph from a
// separate source into an empty volume and holds it under the account World
// root. Durable completion proofs skip the unchanged graph on a later copy.
func TestAccountReplicaCopyRetainsCompletedSubtrees(t *testing.T) {
	// Mount a seeded source Space and an empty destination Space.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, so, head, leaf, payload := mountSeededReplicaSource(ctx, t)
	dstSO, _ := mountEmptyReplicaDestination(ctx, t)

	// Copying twice copies the graph once.
	local := dstSO.GetBlockStore()
	destination := &replicaDestination{SharedObject: so, store: &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("destination", local), ReadStore: so.GetBlockStore()},
	}}
	for i := range 2 {
		progress := &AccountReplicaCopyState{Head: head}
		if err := account.copyAccountWorld(ctx, destination, progress, &knownAbsent{}, func() {}, linkedCopy{}); err != nil {
			t.Fatal(err)
		}
		if i == 0 && progress.GetBlocks() == 0 {
			t.Fatal("copy did not visit the source graph")
		}
		if i == 1 && progress.GetBlocks() != 0 {
			t.Fatalf("completed immutable graph was copied again: %d blocks", progress.GetBlocks())
		}
	}

	// The account World root holds the head, and the local store holds the
	// leaf.
	held, err := local.GetRoot(ctx, AccountWorldRoot)
	if err != nil || !held.EqualsRef(head.GetRootRef()) {
		t.Fatalf("account World root after copy: %v, %v", held, err)
	}
	data, found, err := local.GetBlock(ctx, leaf)
	if err != nil || !found || string(data) != string(payload) {
		t.Fatalf("local leaf after copy: found=%v err=%v", found, err)
	}
}

// TestAccountReplicaCopyBatchesProofReads copies a complete graph into a
// separate volume that holds none of it. The copy checks each level of the
// graph for completion proofs, so it reads one batch of proofs per level, not
// one per reference.
func TestAccountReplicaCopyBatchesProofReads(t *testing.T) {
	// Mount a seeded source Space.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, so, head, leaf, payload := mountSeededReplicaSource(ctx, t)

	// Mount an empty destination Space in a separate volume.
	dstSO, _ := mountEmptyReplicaDestination(ctx, t)

	// Copy the source graph into the destination, counting proof reads.
	counted := &proofCountingStore{Store: block_store.NewStore("destination", dstSO.GetBlockStore())}
	destination := &replicaDestination{SharedObject: so, store: &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: counted, ReadStore: so.GetBlockStore()},
	}}
	progress := &AccountReplicaCopyState{Head: head}
	if err := account.copyAccountWorld(ctx, destination, progress, &knownAbsent{}, func() {}, linkedCopy{}); err != nil {
		t.Fatal(err)
	}

	// The destination holds the leaf, and the proofs came in fewer reads
	// than the copy visited blocks.
	data, found, err := dstSO.GetBlockStore().GetBlock(ctx, leaf)
	if err != nil || !found || string(data) != string(payload) {
		t.Fatalf("destination leaf after copy: found=%v err=%v", found, err)
	}
	reads := counted.reads.Load()
	t.Logf("copied %d blocks with %d proof reads", progress.GetBlocks(), reads)
	if reads == 0 || uint64(reads) >= progress.GetBlocks() {
		t.Fatalf("copy of %d blocks made %d proof reads", progress.GetBlocks(), reads)
	}
}

// TestAccountReplicaCopySkipsHeldSubtree copies a graph into a volume that
// already holds a complete subtree of it. The copy holds that subtree under
// its stage and skips it, so it visits only the blocks no sibling subtree
// shares with it.
func TestAccountReplicaCopySkipsHeldSubtree(t *testing.T) {
	// Mount a seeded source Space and an empty destination Space.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, so, head, _, _ := mountSeededReplicaSource(ctx, t)
	dstSO, _ := mountEmptyReplicaDestination(ctx, t)

	// Hold back the first child of the head root.
	source := so.GetBlockStore()
	root, err := source.GetStoredBlock(ctx, head.GetRootRef())
	if err != nil || len(root.Refs) == 0 {
		t.Fatalf("head root children: %d, %v", len(root.GetRefs()), err)
	}
	subtree := root.Refs[0]
	total := countGraphBlocks(ctx, t, source, head.GetRootRef(), nil)
	want := countGraphBlocks(ctx, t, source, head.GetRootRef(), subtree)

	// Store the subtree in the destination with its completion proof.
	if err := block.CopyGraph(ctx, source, dstSO.GetBlockStore(), subtree, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := dstSO.GetBlockStore().Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := block.MarkRootComplete(ctx, dstSO.GetBlockStore(), subtree); err != nil {
		t.Fatal(err)
	}

	// Copy the graph, counting the blocks it visits.
	destination := &replicaDestination{SharedObject: so, store: &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("destination", dstSO.GetBlockStore()), ReadStore: source},
	}}
	progress := &AccountReplicaCopyState{Head: head}
	if err := account.copyAccountWorld(ctx, destination, progress, &knownAbsent{}, func() {}, linkedCopy{}); err != nil {
		t.Fatal(err)
	}
	t.Logf("copied %d of %d blocks", progress.GetBlocks(), total)
	if progress.GetBlocks() != uint64(want) {
		t.Fatalf("copy visited %d blocks, want %d of %d outside the held subtree", progress.GetBlocks(), want, total)
	}
}

// countGraphBlocks counts the blocks a copy of the graph under root visits
// when it skips the subtree under skip, if set.
func countGraphBlocks(ctx context.Context, t *testing.T, src block.StoreOps, root, skip *block.BlockRef) int {
	// Count visited blocks, treating the skipped subtree as already copied.
	t.Helper()
	var n int
	opts := &block.GraphCopyOptions{
		Visited: func(*block.BlockRef, []byte) { n++ },
		Known: func(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
			known := make([]bool, len(refs))
			for i, ref := range refs {
				known[i] = skip != nil && ref.EqualVT(skip)
			}
			return known, nil
		},
	}

	// Copy into a scratch store.
	if err := block.CopyGraph(ctx, src, newBatchForwardTestStore(), root, opts); err != nil {
		t.Fatal(err)
	}
	return n
}

// mountEmptyReplicaDestination mounts an empty Space in its own volume, and
// returns it with its account.
func mountEmptyReplicaDestination(ctx context.Context, t *testing.T) (sobject.SharedObject, *ProviderAccount) {
	// Start a provider account and create a Space.
	t.Helper()
	_, _, account, _, release := setupProviderAndSessionInternal(ctx, t)
	t.Cleanup(release)
	ref, err := account.CreateSharedObject(ctx, ulid.NewULID(), &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Mount it.
	so, releaseSO, err := account.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSO)
	return so, account
}

// TestAccountReplicaCopyWaitsOnUnknownRefs copies from a source that holds
// every block without its refs. Retrying the same head cannot succeed, so the
// copy makes one attempt and waits: a newer head does not end the wait, and a
// reset, as on a config change, returns control for the caller to copy the
// newest head.
func TestAccountReplicaCopyWaitsOnUnknownRefs(t *testing.T) {
	// Mount a seeded source Space.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, so, head, _, _ := mountSeededReplicaSource(ctx, t)

	// Read the source through a store that drops every block's refs.
	source := &refsUnknownStore{StoreOps: so.GetBlockStore()}
	destination := &replicaDestination{SharedObject: so, store: &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: newBatchForwardTestStore()},
		copyStore:       source,
	}}
	local, releaseLocal, err := so.AccessLocalStateStore(ctx, "account-replica-copy-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLocal()

	// Without a peer exchange, the copy waits through a newer head until a
	// reset.
	cur := &replicaHead{head: head}
	latest := ccontainer.NewCContainer(cur)
	absent := &knownAbsent{}
	done := make(chan error, 1)
	go func() {
		done <- account.copyAccountWorldHead(ctx, destination, &copyProgressBoard{}, local, latest, cur, absent, nil)
	}()
	latest.SetValue(&replicaHead{head: head.CloneVT()})
	select {
	case err := <-done:
		t.Fatalf("copy returned %v on a newer head", err)
	case <-time.After(500 * time.Millisecond):
	}
	absent.reset()
	if err := <-done; err != nil {
		t.Fatalf("copy returned %v after the reset", err)
	}
	if reads := source.reads.Load(); reads != 1 {
		t.Fatalf("copy read the source %d times, want one attempt", reads)
	}
}

// TestAccountReplicaCopyKeepsProofsAroundHoles copies from a source missing one
// block, or whose peers all refuse it. The walk finishes and records the block,
// and the next walk of the same head reads only the path to it. The block is
// then known absent: the next walk records it without reading it, until a
// reset, as on a peer session start, after which the probe reads it once.
func TestAccountReplicaCopyKeepsProofsAroundHoles(t *testing.T) {
	for name, holeErr := range map[string]error{
		"missing": block.ErrNotFound,
		"refused": fmt.Errorf("%w: no peer served block: shared object block access denied", block.ErrUnavailable),
	} {
		t.Run(name, func(t *testing.T) {
			// Mount a seeded source Space that cannot serve its leaf payload.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			account, so, head, leaf, _ := mountSeededReplicaSource(ctx, t)
			dstSO, _ := mountEmptyReplicaDestination(ctx, t)
			source := &holeStore{StoreOps: so.GetBlockStore(), hole: leaf, err: holeErr}
			destination := &replicaDestination{SharedObject: so, store: &BlockStore{
				ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("destination", dstSO.GetBlockStore())},
				copyStore:       source,
			}}

			// Each walk finishes and records the leaf.
			absent := &knownAbsent{}
			walk := func() int32 {
				// Copy the head, counting the source reads.
				t.Helper()
				source.reads.Store(0)
				progress := &AccountReplicaCopyState{ObjectId: so.GetSharedObjectID(), Head: head}
				err := account.copyAccountWorld(ctx, destination, progress, absent, func() {}, linkedCopy{})
				var holes *worldHolesError
				if !errors.As(err, &holes) || !errors.Is(err, block.ErrNotFound) {
					t.Fatalf("copy returned %v, want the leaf as a hole", err)
				}
				if len(holes.refs) != 1 || !holes.refs[0].EqualVT(leaf) {
					t.Fatalf("copy named holes %v, want the leaf", holes.refs)
				}
				return source.reads.Load()
			}
			first, second := walk(), walk()
			if second >= first {
				t.Fatalf("second walk read %d blocks, first read %d", second, first)
			}
			if got := source.holeReads.Load(); got != 1 {
				t.Fatalf("two walks read the hole %d times, want once", got)
			}

			// A peer session start resets the set. The probe reads
			// the hole once and the walk after the probe does not
			// read the hole at all.
			absent.reset()
			holes := &worldHolesError{refs: []*block.BlockRef{leaf}}
			if arrived, err := holes.probe(ctx, source, absent, absent.generation()); err != nil || arrived {
				t.Fatalf("probe returned arrived=%v err=%v, want the hole still absent", arrived, err)
			}
			walk()
			if got := source.holeReads.Load(); got != 2 {
				t.Fatalf("hole read %d times after one reset, want twice", got)
			}

			// A reset that lands while a walk reads the hole drops the walk's
			// holes, so the next walk reads the hole again.
			absent.reset()
			source.onHole = absent.reset
			walk()
			source.onHole = nil
			if absent.has(leaf) {
				t.Fatal("a walk begun before a reset left its hole in the set")
			}
			walk()
			if got := source.holeReads.Load(); got != 4 {
				t.Fatalf("hole read %d times after a reset during a walk, want four", got)
			}
		})
	}
}

// TestAccountReplicaCopyBlockedWaitsOutHeads blocks a copy on a hole and
// publishes newer heads, each a new root over the blocked World and a new
// leaf. The blocked copy must walk none of them, and once the hole is readable
// and a reset wakes it, it must complete at the newest head with every block
// of that head readable from the destination. A copy stopped while blocked,
// as by a process exit, must on its next start walk once, block again, and
// then walk none of the heads that follow.
func TestAccountReplicaCopyBlockedWaitsOutHeads(t *testing.T) {
	// Mount a source whose leaf payload is a hole, and an empty destination
	// whose probe reads through the source, as a Session's DEX does.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	account, so, head, leaf, _ := mountSeededReplicaSource(ctx, t)
	dstSO, dstAccount := mountEmptyReplicaDestination(ctx, t)
	unheld := unheldPuts(dstAccount.GetVolume())
	source := &holeStore{StoreOps: so.GetBlockStore(), hole: leaf, err: block.ErrNotFound}
	destination := &replicaDestination{SharedObject: so, store: &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("destination", dstSO.GetBlockStore()), ReadStore: block_store.NewStore("destination-read", source)},
		copyStore:       source,
	}}
	local, releaseLocal, err := so.AccessLocalStateStore(ctx, "account-replica-copy-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLocal()

	// newer publishes a head whose root, its span block, references the
	// blocked World and a new leaf.
	var heads int
	newer := func() *replicaHead {
		t.Helper()
		heads++
		fresh := []byte(fmt.Sprintf("newer leaf %d", heads))
		freshRef, err := block.BuildBlockRef(fresh, nil)
		if err != nil {
			t.Fatal(err)
		}
		refs := []*block.BlockRef{head.GetRootRef(), freshRef}
		data := []byte(fmt.Sprintf("newer root %d", heads))
		rootRef, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		span := &block.PutBatchEntry{Ref: rootRef, Data: data, Refs: refs, RefsKnown: true}
		if _, err := so.GetBlockStore().PutBlockBatch(ctx, []*block.PutBatchEntry{
			{Ref: freshRef, Data: fresh, RefsKnown: true}, span,
		}); err != nil {
			t.Fatal(err)
		}
		return &replicaHead{span: span, head: &bucket.ObjectRef{RootRef: rootRef}}
	}

	// run copies the heads in latest until stop is called, as one process
	// lifetime does.
	run := func(state *copyProgressBoard, latest *ccontainer.CContainer[*replicaHead], absent *knownAbsent) (stop func()) {
		runCtx, cancelRun := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- account.copyAccountWorldHeads(runCtx, destination, state, local, latest, absent, nil)
		}()
		return func() {
			cancelRun()
			<-done
		}
	}

	// waitsOut publishes three heads to a blocked copy and checks that it
	// walks none of them and still reports the blocked head.
	waitsOut := func(state *copyProgressBoard, latest *ccontainer.CContainer[*replicaHead], blocked *bucket.ObjectRef) {
		t.Helper()
		reads := source.reads.Load()
		for range 3 {
			latest.SetValue(newer())
		}
		time.Sleep(300 * time.Millisecond)
		if got := source.reads.Load(); got != reads {
			t.Fatalf("blocked copy read %d blocks across newer heads, want none", got-reads)
		}
		progress := waitReplicaCopyProgress(ctx, t, state, so.GetSharedObjectID(), false)
		if !progress.GetHead().EqualVT(blocked) {
			t.Fatalf("blocked copy reports head %v, want the blocked %v", progress.GetHead(), blocked)
		}
	}

	// The first start walks the head once, blocks on the hole, and waits out
	// the newer heads.
	id := so.GetSharedObjectID()
	latest := ccontainer.NewCContainer(&replicaHead{head: head})
	first := &copyProgressBoard{}
	stop := run(first, latest, &knownAbsent{})
	waitReplicaCopyProgress(ctx, t, first, id, false)
	waitsOut(first, latest, head)

	// Stopped while blocked, the next start walks the newest head once, blocks
	// again, and waits out the heads that follow.
	stop()
	restarted := latest.GetValue().head
	reads := source.reads.Load()
	second, absent := &copyProgressBoard{}, &knownAbsent{}
	stop = run(second, latest, absent)
	defer func() { stop() }()
	if blocked := waitReplicaCopyProgress(ctx, t, second, id, false); !blocked.GetHead().EqualVT(restarted) {
		t.Fatalf("restarted copy blocked on %v, want the newest head %v", blocked.GetHead(), restarted)
	}
	if source.reads.Load() == reads {
		t.Fatal("restarted copy walked nothing")
	}
	waitsOut(second, latest, restarted)

	// Once the hole is readable, a reset, as on a peer session start, wakes
	// the copy, which completes at the newest head.
	newest := latest.GetValue().head
	source.filled.Store(true)
	absent.reset()
	if completed := waitReplicaCopyProgress(ctx, t, second, id, true); !completed.GetHead().EqualVT(newest) {
		t.Fatalf("copy completed at %v, want the newest head %v", completed.GetHead(), newest)
	}
	dst := dstSO.GetBlockStore()
	held, err := dst.GetRoot(ctx, AccountWorldRoot)
	if err != nil || !held.EqualsRef(newest.GetRootRef()) {
		t.Fatalf("destination World root = %v/%v, want the newest head", held, err)
	}

	// Every block of the newest head reads from the destination alone.
	pending, blocks := []*block.BlockRef{newest.GetRootRef()}, 0
	for len(pending) != 0 {
		ref := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, found, err := dst.GetBlock(ctx, ref); err != nil || !found {
			t.Fatalf("destination block %s: found=%v err=%v", ref.MarshalString(), found, err)
		}
		stored, err := so.GetBlockStore().GetStoredBlock(ctx, ref)
		if err != nil || stored == nil {
			t.Fatalf("source block %s: %v", ref.MarshalString(), err)
		}
		pending = append(pending, stored.Refs...)
		blocks++
	}
	if blocks < 4 {
		t.Fatalf("newest head has %d blocks, want its root, new leaf and the World", blocks)
	}

	// The copy stored each head's span block, and every other block, held.
	if n := unheldPuts(dstAccount.GetVolume()) - unheld; n != 0 {
		t.Fatalf("the copy stored %d blocks nothing held", n)
	}
}

// holeStore serves its inner store's blocks except one.
type holeStore struct {
	block.StoreOps
	// hole is the block the store does not serve.
	hole *block.BlockRef
	// err is the error a read of hole returns.
	err error
	// reads counts the stored block reads.
	reads atomic.Int32
	// holeReads counts the reads of hole, stored or plain.
	holeReads atomic.Int32
	// onHole, when set, runs on each stored read of hole.
	onHole func()
	// filled, once set, serves hole like any other block.
	filled atomic.Bool
}

// isHole reports whether ref is the hole and the store does not serve it.
func (s *holeStore) isHole(ref *block.BlockRef) bool {
	return ref.EqualVT(s.hole) && !s.filled.Load()
}

// GetStoredBlock reads the inner block unless it is the hole.
func (s *holeStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	s.reads.Add(1)
	if s.isHole(ref) {
		s.holeReads.Add(1)
		if s.onHole != nil {
			s.onHole()
		}
		return nil, s.err
	}
	return s.StoreOps.GetStoredBlock(ctx, ref)
}

// GetBlock reads the inner block unless it is the hole, which a missing store
// reports as not found and a refusing one as its error.
func (s *holeStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	if !s.isHole(ref) {
		return s.StoreOps.GetBlock(ctx, ref)
	}
	s.holeReads.Add(1)
	if errors.Is(s.err, block.ErrNotFound) {
		return nil, false, nil
	}
	return nil, false, s.err
}

// refsUnknownStore serves its inner store's blocks without their refs.
type refsUnknownStore struct {
	block.StoreOps
	// reads counts the stored block reads.
	reads atomic.Int32
}

// GetStoredBlock reads the inner block and drops its refs.
func (s *refsUnknownStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	s.reads.Add(1)
	stored, err := s.StoreOps.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil {
		return stored, err
	}
	return &block.StoredBlock{Data: stored.Data}, nil
}

// mountSeededReplicaSource starts a provider account, seeds a Space with one
// leaf payload, mounts it, and returns its World head with the leaf.
func mountSeededReplicaSource(ctx context.Context, t *testing.T) (*ProviderAccount, sobject.SharedObject, *bucket.ObjectRef, *block.BlockRef, []byte) {
	// Start a provider account and create a seeded Space.
	t.Helper()
	_, _, account, _, release := setupProviderAndSessionInternal(ctx, t)
	t.Cleanup(release)
	ref, err := account.CreateSharedObject(ctx, ulid.NewULID(), &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	leaf, payload := seedAccountReplicaPayload(ctx, t, account, ref)

	// Mount it.
	so, releaseSO, err := account.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSO)
	states, releaseStates, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseStates()

	// Decode its World head.
	inner, err := states.GetValue().GetCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	head := &space_world.InnerState{}
	if err := head.UnmarshalVT(inner.GetStateData()); err != nil {
		t.Fatal(err)
	}
	return account, so, head.GetHeadRef(), leaf, payload
}

// TestSharedObjectBlockStoreRetainsRoots checks that the write-back layer
// exposes the volume's leased roots, so replacing a World head releases the
// superseded graph to the collector.
func TestSharedObjectBlockStoreRetainsRoots(t *testing.T) {
	// Start a provider account on a test volume.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _, account, _, release := setupProviderAndSessionInternal(ctx, t)
	defer release()

	// Create and mount a Space shared object.
	ref, err := account.CreateSharedObject(ctx, ulid.NewULID(), &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	so, releaseSO, err := account.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSO()

	// Its block store must reach the volume's leased roots.
	if !block.HoldsRoots(so.GetBlockStore()) {
		t.Fatal("shared object block store hides the volume's roots")
	}
}

// cancelStore answers every read the way the peer exchange answers one its
// caller cancelled: it ends the read's context first, then reports the block
// unavailable.
type cancelStore struct {
	block.StoreOps
	cancel context.CancelFunc
}

// GetBlock cancels the read and reports the block unavailable.
func (s *cancelStore) GetBlock(context.Context, *block.BlockRef) ([]byte, bool, error) {
	s.cancel()
	return nil, false, fmt.Errorf("%w: no peer served block: %w", block.ErrUnavailable, context.Canceled)
}

// TestWorldHolesProbeIgnoresCancelledRead checks that a probe whose wait a
// newer head cancels records nothing: the reset that woke it may have made the
// block servable, so the walk of the newer head must read it again.
func TestWorldHolesProbeIgnoresCancelledRead(t *testing.T) {
	ref, err := block.BuildBlockRef([]byte("hole"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	absent := &knownAbsent{}
	absent.reset()
	gen := absent.generation()
	holes := &worldHolesError{refs: []*block.BlockRef{ref}}
	arrived, err := holes.probe(ctx, &cancelStore{cancel: cancel}, absent, gen)
	if arrived || !errors.Is(err, context.Canceled) {
		t.Fatalf("probe = %v/%v, want false/%v", arrived, err, context.Canceled)
	}
	if absent.has(ref) {
		t.Fatal("cancelled read recorded the block as known absent")
	}
}

// stallStore answers each read the way readPeers answers one whose bound
// passed with nothing arriving, until stalls reads have stalled; later reads
// find the block.
type stallStore struct {
	block.StoreOps
	stalls int
	reads  atomic.Int32
}

// GetBlock stalls the first stalls reads and then finds the block.
func (s *stallStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	if int(s.reads.Add(1)) <= s.stalls {
		readCtx, cancel := context.WithCancel(ctx)
		cancel()
		return nil, false, peerReadErr(ctx, readCtx, ref, context.Canceled)
	}
	return []byte("hole"), true, nil
}

// GetStoredBlock reads through GetBlock.
func (s *stallStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	data, found, err := s.GetBlock(ctx, ref)
	if !found || err != nil {
		return nil, err
	}
	return &block.StoredBlock{Data: data}, nil
}

// TestWorldHolesProbeStallIsNotAbsent checks that a stalled peer read leaves
// the block out of the known-absent set and stops the probe there: a stall
// proves nothing about the block, and the next read on the same link would
// stall too.
func TestWorldHolesProbeStallIsNotAbsent(t *testing.T) {
	a, err := block.BuildBlockRef([]byte("a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := block.BuildBlockRef([]byte("b"), nil)
	if err != nil {
		t.Fatal(err)
	}
	absent := &knownAbsent{}
	gen := absent.generation()
	store := &stallStore{stalls: 2}
	holes := &worldHolesError{refs: []*block.BlockRef{a, b}}
	arrived, err := holes.probe(t.Context(), store, absent, gen)
	if arrived || err != nil {
		t.Fatalf("probe = %v/%v, want false/nil", arrived, err)
	}
	if absent.has(a) || absent.has(b) {
		t.Fatal("stalled read recorded a block as known absent")
	}
	if holes.stalled != 1 || store.reads.Load() != 1 {
		t.Fatalf("stalled %d after %d reads, want 1 after 1", holes.stalled, store.reads.Load())
	}

	// The walk's source keeps a stalled ref out of the set it replaces.
	stalled := &stalledRefs{}
	src := &absentSource{StoreOps: store, absent: absent, stalled: stalled}
	if _, err := src.GetStoredBlock(t.Context(), a); !errors.Is(err, errPeerStalled) {
		t.Fatalf("read = %v, want a stall", err)
	}
	known, n := stalled.split([]*block.BlockRef{a, b})
	if n != 1 || len(known) != 1 || !known[0].EqualsRef(b) {
		t.Fatalf("split = %v/%d, want [b]/1", known, n)
	}
}

// TestWaitWorldHolesRetriesStall checks that a wait on a hole whose peer read
// stalled ends once the block arrives, with no peer session start: a link can
// drop and recover under one open session.
func TestWaitWorldHolesRetriesStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ref, err := block.BuildBlockRef([]byte("hole"), nil)
		if err != nil {
			t.Fatal(err)
		}
		absent := &knownAbsent{}
		gen := absent.generation()
		store := &stallStore{stalls: 2}
		holes := &worldHolesError{refs: []*block.BlockRef{ref}, stalled: 1}
		start := time.Now()
		if err := waitWorldHoles(t.Context(), store, absent, gen, holes); err != nil {
			t.Fatal(err)
		}
		if got, want := time.Since(start), holeRetryMin+2*holeRetryMin+holeRetryMin*4; got != want {
			t.Fatalf("waited %v, want %v", got, want)
		}
	})
}

// TestLinkedAnswerPeersAdmitsOnlyWriters tries to get a linked answer honoured
// from a peer that could withhold a block it never had the power to remove: a
// reader, a revoked session of the account and a stranger. Only the account's
// live sessions and the Space's writers and owners are admitted, the linking
// Device among the writers.
func TestLinkedAnswerPeersAdmitsOnlyWriters(t *testing.T) {
	id := func(name string) peer.ID { return peer.ID(name) }
	settings := &account_settings.AccountSettings{Sessions: []*account_settings.AccountSession{
		{PeerId: id("session").String()},
		{PeerId: id("revoked").String(), Revoked: true},
	}}
	config := &sobject.SharedObjectConfig{Participants: []*sobject.SOParticipantConfig{
		{PeerId: id("owner").String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: id("device").String(), Role: sobject.SOParticipantRole_SOParticipantRole_WRITER},
		{PeerId: id("reader").String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER},
		{PeerId: id("revoked").String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER},
	}}
	for _, admits := range []func(peer.ID) bool{linkedAnswerPeers(settings, config), linkedAnswerPeers(nil, config)} {
		for name, want := range map[string]bool{"owner": true, "device": true, "reader": false, "revoked": false, "stranger": false} {
			if got := admits(id(name)); got != want {
				t.Fatalf("%s admitted = %v, want %v", name, got, want)
			}
		}
	}
	if !linkedAnswerPeers(settings, config)(id("session")) || linkedAnswerPeers(nil, config)(id("session")) {
		t.Fatal("want the live session admitted only through the account settings")
	}
}

// cutListStore serves its inner store's blocks with listed refs, as a peer
// does, and cuts the first child from the list of one block.
type cutListStore struct {
	block.StoreOps
	// cut is the block whose list loses its first child.
	cut *block.BlockRef
}

// GetStoredBlock reads the inner block and lists its refs, cutting one.
func (s *cutListStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	stored, err := s.StoreOps.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil {
		return stored, err
	}
	refs := stored.Refs
	if ref.EqualVT(s.cut) && len(refs) != 0 {
		refs = refs[1:]
	}
	return &block.StoredBlock{Data: stored.Data, Refs: refs, RefsSource: block.RefsListed}, nil
}

// GetStoredBlockBatch reads each block through GetStoredBlock.
func (s *cutListStore) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return block.GetStoredBlockEach(ctx, s, refs, fn)
}

// TestAccountReplicaCopyVerifiesListedRefs copies a World whose source lists
// its refs and cuts a held child from the head root's list. With sync
// verification on, the copy proves the root's refs from its bytes under the
// World's transform and records the cut child among them, so the child keeps
// its parent's hold. With it off, the root keeps the listed refs.
func TestAccountReplicaCopyVerifiesListedRefs(t *testing.T) {
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verify=%v", verify), func(t *testing.T) {
			// Mount a seeded source Space and an empty destination Space.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			account, so, head, _, _ := mountSeededReplicaSource(ctx, t)
			dstSO, _ := mountEmptyReplicaDestination(ctx, t)
			prev := refscan.SetCopyVerify(verify)
			t.Cleanup(func() { refscan.SetCopyVerify(prev) })

			// Hold the root's first child, complete, in the destination.
			source := so.GetBlockStore()
			root, err := source.GetStoredBlock(ctx, head.GetRootRef())
			if err != nil || len(root.Refs) == 0 {
				t.Fatalf("head root children: %d, %v", len(root.GetRefs()), err)
			}
			cut := root.Refs[0]
			local := dstSO.GetBlockStore()
			if err := block.CopyGraph(ctx, source, local, cut, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := local.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if err := block.MarkRootComplete(ctx, local, cut); err != nil {
				t.Fatal(err)
			}

			// Copy from a source that cuts that child from the root's list.
			listed := &cutListStore{StoreOps: source, cut: head.GetRootRef()}
			destination := &replicaDestination{SharedObject: so, store: &BlockStore{
				ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("destination", local), ReadStore: block_store.NewStore("source", listed)},
			}}
			progress := &AccountReplicaCopyState{Head: head}
			if err := account.copyAccountWorld(ctx, destination, progress, &knownAbsent{}, func() {}, linkedCopy{}); err != nil {
				t.Fatal(err)
			}

			// The destination's root names the cut child only when verified.
			got, err := local.GetStoredBlock(ctx, head.GetRootRef())
			if err != nil || got == nil {
				t.Fatalf("destination root: %v, %v", got, err)
			}
			named := slices.ContainsFunc(got.Refs, cut.EqualVT)
			t.Logf("root refs %d source %v names cut %v", len(got.Refs), got.RefsSource, named)
			if verify && (!named || !got.RefsSource.Asserted()) {
				t.Fatalf("verified root: %d refs, source %v, names cut %v", len(got.Refs), got.RefsSource, named)
			}
			if !verify && named {
				t.Fatal("unverified root names the child its list cut")
			}
		})
	}
}

// TestAccountFrontProverProvesWorld proves a Space's World root from its
// stored bytes with the prover the account offers its Volume's collector,
// which finds the World transform through the replay cursor the Space saved.
// A proof names a child the list cut, which the collector's rebuild adds as
// a child, and bytes that do not authenticate under the
// transform prove nothing.
func TestAccountFrontProverProvesWorld(t *testing.T) {
	// Mount a seeded Space and save its replay cursor at the World head.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, so, head, _, _ := mountSeededReplicaSource(ctx, t)
	cursor := &space_world.ReplayCursor{Base: &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: head}}}
	writeSoCursor(ctx, t, so, cursor)

	// Open the prover and read the World root.
	prove, err := account.openFrontProver(ctx)
	if err != nil || prove == nil {
		t.Fatalf("open front prover: %v, nil %v", err, prove == nil)
	}
	root, err := so.GetBlockStore().GetStoredBlock(ctx, head.GetRootRef())
	if err != nil || root == nil || len(root.Refs) == 0 {
		t.Fatalf("World root: %v, %v", root, err)
	}

	// Prove the root from its bytes with its first child cut from the list:
	// the bytes name the cut child and no listed one.
	named, ok, err := prove(ctx, head.GetRootRef(), root.Data, root.Refs[1:], true)
	if err != nil || !ok {
		t.Fatalf("prove World root: %v, %v", ok, err)
	}
	if !slices.ContainsFunc(named, root.Refs[0].EqualVT) {
		t.Fatalf("named hashes %d lack the cut child %s", len(named), root.Refs[0].MarshalString())
	}
	for _, child := range root.Refs[1:] {
		if slices.ContainsFunc(named, child.EqualVT) {
			t.Fatalf("named hashes repeat the listed child %s", child.MarshalString())
		}
	}

	// Bytes altered after the transform prove nothing.
	bad := slices.Clone(root.Data)
	bad[len(bad)-1] ^= 0xff
	if named, ok, err := prove(ctx, head.GetRootRef(), bad, root.Refs, true); err != nil || ok {
		t.Fatalf("prove altered bytes = %d named, %v, %v, want no proof", len(named), ok, err)
	}
}

// savedCursorKey is the key of the replay cursor in its local state store.
const savedCursorKey = "cursor"

// writeSoCursor saves cursor as the replay cursor in so's local state.
func writeSoCursor(ctx context.Context, t *testing.T, so sobject.SharedObject, cursor *space_world.ReplayCursor) {
	t.Helper()
	data, err := cursor.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	store, release, err := so.AccessLocalStateStore(ctx, space_world.ReplayCursorStoreID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Set(ctx, []byte(savedCursorKey), data); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestAccountReplicaCopyPreservesCompleteAcrossLocalHeadUpdate verifies that
// advancing the head of an already-complete Space whose blocks are already
// local does not publish an intermediate Complete=false snapshot.
func TestAccountReplicaCopyPreservesCompleteAcrossLocalHeadUpdate(t *testing.T) {
	// Mount a seeded source Space and complete its first head copy.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account, so, head1, _, _ := mountSeededReplicaSource(ctx, t)
	local, releaseLocal, err := so.AccessLocalStateStore(ctx, "account-replica-copy-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLocal()
	state := &copyProgressBoard{}
	absent := &knownAbsent{}
	if err := account.copyAndPersistAccountWorld(ctx, so, state, local, head1, absent); err != nil {
		t.Fatalf("first copyAndPersistAccountWorld: %v", err)
	}

	// Watch published progress snapshots while a second local head commits.
	sawIncomplete := false
	watchCtx, stopWatch := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for {
			items, waitCh := state.snapshot()
			for _, item := range items {
				if item.GetObjectId() == so.GetSharedObjectID() && !item.GetComplete() {
					sawIncomplete = true
				}
			}
			select {
			case <-watchCtx.Done():
				return
			case <-waitCh:
			}
		}
	}()

	// Copy a second head pointing at the same local blocks with a distinct ref.
	head2 := head1.CloneVT()
	head2.BucketId = "next-head"
	if err := account.copyAndPersistAccountWorld(ctx, so, state, local, head2, absent); err != nil {
		stopWatch()
		<-watchDone
		t.Fatalf("second copyAndPersistAccountWorld: %v", err)
	}
	stopWatch()
	<-watchDone

	// Confirm the Space never flickered to Complete=false and ended on head2.
	if sawIncomplete {
		t.Fatal("already-complete Space flickered to Complete=false during local head update")
	}
	items, _ := state.snapshot()
	if len(items) != 1 || !items[0].GetComplete() || !items[0].GetHead().EqualVT(head2) {
		t.Fatalf("final progress = %+v, want complete at head2", items)
	}
}
