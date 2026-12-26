package space_world

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// flakyRootStore holds named roots in memory and fails the next fail root
// moves, and every move of the root named failOn. It is safe for a background
// trim and the test to use together.
type flakyRootStore struct {
	block.StoreOps
	// mtx guards the fields below.
	mtx sync.Mutex
	// roots are the held roots by name.
	roots map[string]*block.BlockRef
	// fail counts the root moves left to fail.
	fail int
	// failOn identifies a root whose every move fails, when set.
	failOn string
	// failed receives a value at each failed move without blocking, when
	// set.
	failed chan struct{}
	// moved records each root a move landed, as name and ref.
	moved []string
	// exists counts the GetBlockExists calls.
	exists int
}

// GetBlockExists counts the call and asks the inner store.
func (s *flakyRootStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	s.mtx.Lock()
	s.exists++
	s.mtx.Unlock()
	return s.StoreOps.GetBlockExists(ctx, ref)
}

// existsCalls returns the GetBlockExists calls so far.
func (s *flakyRootStore) existsCalls() int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.exists
}

// GetRoot returns the block name holds.
func (s *flakyRootStore) GetRoot(_ context.Context, name string) (*block.BlockRef, error) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.roots[name], nil
}

// held returns a copy of the held roots.
func (s *flakyRootStore) held() map[string]*block.BlockRef {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return maps.Clone(s.roots)
}

// set sets failOn.
func (s *flakyRootStore) set(failOn string) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.failOn = failOn
}

// SetRoots stores entries and moves the roots, unless a failure is due.
func (s *flakyRootStore) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	// Fail when a failure is due.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.fail > 0 || slices.ContainsFunc(roots, func(r block.NamedRoot) bool { return r.Name == s.failOn }) {
		if s.fail > 0 {
			s.fail--
		}
		if s.failed != nil {
			select {
			case s.failed <- struct{}{}:
			default:
			}
		}
		return errors.New("injected root move failure")
	}

	// Store the entries and move the roots.
	if _, err := s.PutBlockBatch(ctx, entries); err != nil {
		return err
	}
	for _, root := range roots {
		s.moved = append(s.moved, root.Name+"="+root.Ref.MarshalString())
		if root.Ref.GetEmpty() {
			delete(s.roots, root.Name)
			continue
		}
		s.roots[root.Name] = root.Ref
	}
	return nil
}

// advancedSpace is a SharedObject whose state has moved past the checkpoint
// a body installs, as when the provider publishes a later state mid-install.
type advancedSpace struct {
	sobject.SharedObject
	// peerID is the device's peer ID.
	peerID peer.ID
	// latest is the SharedObject's current state.
	latest sobject.SharedObjectStateSnapshot
}

// GetPeerID returns the device's peer ID.
func (s *advancedSpace) GetPeerID() peer.ID { return s.peerID }

// GetSharedObjectState returns the current state.
func (s *advancedSpace) GetSharedObjectState(context.Context) (sobject.SharedObjectStateSnapshot, error) {
	return s.latest, nil
}

// setSnapshot is a state whose operations above its checkpoint are set.
type setSnapshot struct {
	sobject.SharedObjectStateSnapshot
	// set holds the operations above the checkpoint.
	set *sobject.SOOperationSet
}

// GetOperationSet returns set.
func (s *setSnapshot) GetOperationSet(context.Context) (*sobject.SOOperationSet, error) {
	return s.set, nil
}

// trimNow runs a background trim of a and waits for it.
func trimNow(t *testing.T, a *Adapter) {
	t.Helper()
	if err := a.trimInBackground(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.waitBackground()
}

// TestInstallHeadRetriesRetainedHold checks that a head whose retained-root
// hold failed is held and made reportable by the next install, that
// its placed candidate is decided only then, as is one whose QueueOperation
// returns after the failed install with a position the installed checkpoint
// covers, that a later install of the same retained set reads and moves
// nothing, that a kept install forgets a missing operation the checkpoint
// covers but keeps one replay still applies, and that it judges which from
// the operations above the checkpoint it installs, not a later state's. A
// retained root no source serves waits without stopping replay
// (testRetainedRootWaits).
func TestInstallHeadRetriesRetainedHold(t *testing.T) {
	// Inject the queue and replay order around a second identical WorldOp.
	t.Run("signed replay identity", testInstallHeadSignedReplay)
	t.Run("a retained root no source serves waits", testRetainedRootWaits)

	t.Run("retained root wait is bounded", func(t *testing.T) {
		// Admit a retained-root operation while the SharedObject queue is stalled.
		t.Setenv("SPACEWAVE_WORLD_DURABILITY_TIMEOUT", "20ms")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		a := &Adapter{
			turnPipeline: turnPipeline{queue: &opQueue{}},
			rootLedger:   rootLedger{moves: newRootMoveQueue(false)},
			replayState: &sobject.SOReplayState{State: &sobject.SOReplayState_CaughtUp{
				CaughtUp: &sobject.SOReplayCaughtUp{},
			}},
		}
		op := WorldOp{Body: &WorldOp_SetRetainedRoot{SetRetainedRoot: &SetRetainedRootOp{Name: "kept"}}}

		// Expiry must not invent a refusal or remove the queued operation.
		err := a.writeOp(ctx, &op)
		if ctx.Err() != nil || !errors.Is(err, world.ErrDurabilityUnknown) || world.IsSuperseded(err) {
			t.Fatalf("retained-root write = %v with caller context %v, want durability unknown before caller deadline", err, ctx.Err())
		}
		if waiting := a.queue.drain(); len(waiting) != 1 || len(a.pending) != 1 || waiting[0] != a.pending[0] {
			t.Fatal("durability timeout removed or duplicated the operation")
		}
	})

	// Build an adapter whose replay head retains a root, over a store that
	// fails the first root move.
	ctx := t.Context()
	store := &flakyRootStore{StoreOps: block_mock.NewMockStore(0), roots: make(map[string]*block.BlockRef), fail: 1}
	retained, err := block.BuildBlockRef([]byte("retained World"), nil)
	if err != nil {
		t.Fatal(err)
	}
	head, err := block.BuildBlockRef([]byte("head World"), nil)
	if err != nil {
		t.Fatal(err)
	}
	a := &Adapter{
		rootLedger: rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef)},
		opened:     openedNow(),
		le:         logrus.NewEntry(logrus.New()),
		pages:      block.NewPendingStore(store, 1<<20),
	}
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{
		HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: head}},
		RetainedRoots:   []*RetainedRoot{{Name: "export", RootRef: retained}},
	}}
	adm := &spaceAdmission{state: admissionCovered, done: make(chan struct{})}
	a.pending = []*spaceAdmission{adm}

	// The installed checkpoint at height 1 covers this device's operation
	// late and records that it applied.
	late := &sobject.SOOperationPosition{PeerId: "local-peer", Nonce: 1, OpHash: []byte("late")}
	a.replay.height = 1
	a.cover = &checkpointCover{height: 1, head: late, refused: map[string]struct{}{}, chain: map[string]struct{}{"late": {}}}
	lateAdm := &spaceAdmission{a: a, op: []byte("op"), done: make(chan struct{})}
	a.pending = append(a.pending, lateAdm)

	// The first install fails its hold, makes nothing reportable and decides
	// nothing, and the late QueueOperation that returns after it waits for
	// the head.
	if err := a.installHead(ctx); err == nil {
		t.Fatal("the first install held the retained roots through a failing store")
	}
	a.queued(lateAdm, late, nil)
	if !a.reportable.Root.GetEmpty() || adm.state == admissionDecided || lateAdm.state == admissionDecided {
		t.Fatalf("a failed install made %v reportable and decided %v, the late one %v", a.reportable, adm.state == admissionDecided, lateAdm.state == admissionDecided)
	}

	// A replay-placed admission of this device's next operation, which the
	// retry would accept at the head its position is in.
	forked := &sobject.SOOperationPosition{PeerId: "local-peer", Nonce: 2, OpHash: []byte("placed")}
	placed := &spaceAdmission{a: a, state: admissionPlaced, hash: forked.GetOpHash(), pos: forked, done: make(chan struct{})}
	a.pending = append(a.pending, placed)

	// Before the retry, a checkpoint from another chain of the same identity
	// covers nonce 2 with its own operation, and its install keeps none of
	// the replay positions. The placed admission lost the only evidence that
	// a head holds it, and the cover does not prove it, so the retry must not
	// accept it.
	other := &sobject.SOOperationPosition{PeerId: "local-peer", Nonce: 2, OpHash: []byte("fork-2")}
	otherChain := map[string]*sobject.SOOperationInner{"fork-2": {PeerId: "local-peer", Nonce: 2, PrevOpHash: []byte("late")}}
	var refused, unknown []*spaceAdmission
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		refused, unknown = a.installCoverLocked(
			&sobject.SOCheckpointInner{Height: 2, Authors: []*sobject.SOOperationPosition{other}, Outcomes: &sobject.SOCheckpointOutcomes{}},
			nil, nil, "local-peer", func(h []byte) *sobject.SOOperationInner { return otherChain[string(h)] },
		)
	})
	a.decideCovered(refused, unknown)

	// The next install holds them, makes the head reportable, then decides
	// both.
	if err := a.installHead(ctx); err != nil {
		t.Fatal(err)
	}
	if store.held()[RootRetained].GetEmpty() {
		t.Fatal("the retry did not hold the retained roots")
	}
	if !a.reportable.Root.EqualsRef(head) || adm.state != admissionDecided {
		t.Fatalf("the retry made %v reportable and decided %v", a.reportable, adm.state == admissionDecided)
	}
	if lateAdm.state != admissionDecided || lateAdm.decision != world.Accepted {
		t.Fatalf("the retry left the late admission %v with decision %v, want Accepted", lateAdm.state, lateAdm.decision)
	}
	if placed.decision == world.Accepted || !errors.Is(placed.err, world.ErrDurabilityUnknown) {
		t.Fatalf("the retry decided the admission the other chain's install dropped %v with %v, want durability unknown", placed.decision, placed.err)
	}

	// An install whose retained set the root holds already stores nothing
	// and asks the store nothing.
	exists, moved := store.existsCalls(), len(store.moved)
	if err := a.installHead(ctx); err != nil {
		t.Fatal(err)
	}
	if n := store.existsCalls() - exists; n != 0 || len(store.moved) != moved {
		t.Fatalf("an install of a held retained set asked the store %d times and moved %d roots", n, len(store.moved)-moved)
	}

	// A reorder noted two applied operations missing. A kept install moves
	// to a checkpoint that covers one of them, so the operations above it
	// hold only the other. The install forgets the covered one, which replay
	// never applies again, and keeps the one replay still applies, which
	// alone holds the next installHead back. Once that one leaves the
	// operations too, the next kept install leaves nothing missing.
	a.missing = map[string]struct{}{"covered-by-fork": {}, "still-above": {}}
	above := map[string]*sobject.SOOperationInner{"still-above": {PeerId: "other-peer", Nonce: 1}}
	held := func(h []byte) *sobject.SOOperationInner { return above[string(h)] }
	if dropped := a.dropPositions(0, true, held); len(dropped) != 0 {
		t.Fatalf("a kept install covering no positions dropped %d", len(dropped))
	}
	if _, ok := a.missing["still-above"]; !ok || len(a.missing) != 1 {
		t.Fatalf("a kept install left missing %v, want only the operation replay still applies", a.missing)
	}
	delete(above, "still-above")
	a.dropPositions(0, true, held)
	if len(a.missing) != 0 {
		t.Fatalf("a kept install over no operations left missing %v, gating installHead", a.missing)
	}

	// A reorder noted M missing. While the body installs checkpoint C1,
	// which does not cover M, the provider moves to C2, which does. The
	// install judges M against C1's operations, so M stays missing and C1's
	// World, which lacks M, is not installed as the head.
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := p.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m, err := sobject.BuildSOOperation("space", priv, []byte("m"), &sobject.SOOperationLink{Nonce: 1, ConfigHash: bytes.Repeat([]byte{3}, 32)}, sobject.NewSOOperationLocalID())
	if err != nil {
		t.Fatal(err)
	}
	c1Data, err := (&InnerState{}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	c1 := &sobject.SOCheckpointInner{Height: 1, StateData: c1Data}
	c1Set := sobject.NewSOOperationSet("space", c1)
	if _, err := c1Set.Add(m); err != nil {
		t.Fatal(err)
	}
	c2 := &sobject.SOCheckpointInner{Height: 2, Authors: []*sobject.SOOperationPosition{{PeerId: p.GetPeerID().String(), Nonce: 1, OpHash: m.Hash()}}}
	b := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}},
		opened:      openedNow(),
		replayState: newReplayOpening(),
		le:          logrus.NewEntry(logrus.New()),
		pages:       block.NewPendingStore(block_mock.NewMockStore(0), 1<<20),
		missing:     map[string]struct{}{string(m.Hash()): {}},
		so:          &advancedSpace{peerID: p.GetPeerID(), latest: &setSnapshot{set: sobject.NewSOOperationSet("space", c2)}},
	}
	b.replay = &spaceReplay{a: b, stage: newReplayStage(b.pages), base: &InnerState{}}
	kept, err := b.Install(ctx, &sobject.OrderEvent{Checkpoint: c1, Set: c1Set}, 0, nil)
	b.waitBackground()
	if err != nil || !kept {
		t.Fatalf("the kept install of C1 returned kept %v, error %v", kept, err)
	}
	if _, ok := b.missing[string(m.Hash())]; !ok || b.headHeight != 0 {
		t.Fatalf("installing C1 while the provider held C2 left missing %v and installed the head at height %d", b.missing, b.headHeight)
	}
}

// TestResetPayloadsSeesAdmissions walks the replay payloads root through a
// Volume that frees every unheld block at once. A reset waiting on the root
// lock holds the payloads an admission added while it waited. A reset after
// the admission is decided releases them, and the next admission holds only
// its own. A payload page another payload shares survives the release of the
// set that referenced both. A reset that changes nothing keeps the stored
// root. An adapter opened again over the same roots keeps the stored payloads
// when it adds more.
func TestResetPayloadsSeesAdmissions(t *testing.T) {
	// Build an adapter with no replayed positions over the Volume.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{}}
	// The state it follows holds no operations above the checkpoint the base
	// holds, so a reset holds only the admissions' payloads.
	a.stateHold = &payloadState{}

	// put keeps a payload page referencing children in a's pages, as a
	// writer keeps its pages.
	put := func(a *Adapter, name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("payload " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.pages.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// stored returns the payloads the Volume's payloads root holds, read
	// through its chain of blocks as an open reads them.
	stored := func(a *Adapter) []*block.BlockRef {
		t.Helper()
		ref, err := a.pages.GetRoot(ctx, RootReplayPayloads)
		if err != nil {
			t.Fatal(err)
		}
		if !refEqual(ref, a.held[RootReplayPayloads]) {
			t.Fatalf("payloads root = %v, the adapter holds %v", ref, a.held[RootReplayPayloads])
		}
		read := rootSet{name: RootReplayPayloads}
		if err := a.readRootSet(ctx, &read); err != nil {
			t.Fatal(err)
		}
		return read.roots
	}

	// expect checks that a holds want under the payloads root, in memory and
	// in the Volume, then collects and checks that every block of live
	// survives.
	expect := func(a *Adapter, step string, want []*block.BlockRef, live ...*block.BlockRef) {
		t.Helper()
		if !slices.EqualFunc(a.payloads.roots, want, refEqual) || !slices.EqualFunc(stored(a), want, refEqual) {
			t.Fatalf("%s: payloads %v, stored %v, want %v", step, a.payloads.roots, stored(a), want)
		}
		collect()
		for _, ref := range live {
			if _, found, err := a.pages.GetBlock(ctx, ref); err != nil || !found {
				t.Fatalf("%s: collection freed held payload page %v: %v, %v", step, ref, found, err)
			}
		}
	}

	// admit records an admission of payloads as pending, as Admit does
	// before it holds them.
	admit := func(a *Adapter, payloads ...*block.BlockRef) *spaceAdmission {
		adm := &spaceAdmission{state: admissionQueued, payloads: payloads, done: make(chan struct{})}
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			a.pending = append(a.pending, adm)
		})
		return adm
	}

	// decide drops adm from the pending admissions.
	decide := func(adm *spaceAdmission) {
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			a.pending = slices.DeleteFunc(a.pending, func(o *spaceAdmission) bool { return o == adm })
		})
	}

	// Start a reset while the root lock is held, then admit a payload and
	// hold it under that lock, as addPayloads does.
	shared := put(a, "shared")
	first := put(a, "first", shared)
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.resetPayloads(ctx, false) }()
	time.Sleep(50 * time.Millisecond)
	adm := admit(a, first)
	if err := a.setRootSets(ctx, []*rootSet{&a.payloads}, [][]*block.BlockRef{{first}}, nil); err != nil {
		t.Fatal(err)
	}
	release()

	// The reset holds the admission's payload and the page it references.
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	expect(a, "reset beside an admission", []*block.BlockRef{first}, first, shared)

	// Once the admission is decided, a reset releases the name, and the
	// collection frees the payload, so the checks below see a collector
	// that frees.
	decide(adm)
	if err := a.resetPayloads(ctx, false); err != nil {
		t.Fatal(err)
	}
	expect(a, "reset after the decision", nil)
	if _, found, err := a.pages.GetBlock(ctx, first); err != nil || found {
		t.Fatalf("collection kept the released payload: %v, %v", found, err)
	}

	// The next admission holds only its own payloads, which share a page.
	shared = put(a, "shared")
	second := put(a, "second", shared)
	third := put(a, "third", shared)
	adm = admit(a, second, third)
	if err := a.addPayloads(ctx, adm.payloads, false); err != nil {
		t.Fatal(err)
	}
	expect(a, "admission after the release", []*block.BlockRef{second, third}, second, third, shared)

	// Another admission adds a payload, then is decided: the reset moves the
	// root back to the set it left, and keeps the shared page.
	fourth := put(a, "fourth", shared)
	other := admit(a, fourth)
	if err := a.addPayloads(ctx, other.payloads, false); err != nil {
		t.Fatal(err)
	}
	if want := []*block.BlockRef{second, third, fourth}; !slices.EqualFunc(stored(a), want, refEqual) {
		t.Fatalf("payloads stored beside an admission = %v, want %v", stored(a), want)
	}
	decide(other)
	if err := a.resetPayloads(ctx, false); err != nil {
		t.Fatal(err)
	}
	expect(a, "reset back to the earlier set", []*block.BlockRef{second, third}, second, third, shared)

	// A reset that gathers the same payloads moves nothing.
	held := a.held[RootReplayPayloads]
	if err := a.resetPayloads(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !refEqual(a.held[RootReplayPayloads], held) {
		t.Fatalf("an unchanged reset moved the payloads root from %v to %v", held, a.held[RootReplayPayloads])
	}
	expect(a, "unchanged reset", []*block.BlockRef{second, third}, second, third, shared)

	// An adapter opened again over the same roots reads the payloads the
	// root holds, and adds a payload beside them.
	b := &Adapter{
		rootLedger: rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), cursorWorlds: rootSet{name: RootReplayCursor}, payloads: rootSet{name: RootReplayPayloads}},
		le:         a.le,
		opened:     openedNow(),
		pages:      block.NewPendingStore(a.pages.StoreOps, 1<<20),
	}
	if err := b.loadRoots(ctx); err != nil {
		t.Fatal(err)
	}
	fifth := put(b, "fifth", shared)
	if err := b.addPayloads(ctx, admit(b, fifth).payloads, false); err != nil {
		t.Fatal(err)
	}
	expect(b, "admission after the open", []*block.BlockRef{second, third, fifth}, second, third, fifth, shared)

	// Each later admission writes one block referencing only its own
	// payload and the block before, however many the root holds, and a
	// reopen reads them all back in order.
	want := []*block.BlockRef{second, third, fifth}
	for i := range 8 {
		extra := put(b, "payload "+strconv.Itoa(i))
		prev := b.held[RootReplayPayloads]
		if err := b.addPayloads(ctx, []*block.BlockRef{extra}, false); err != nil {
			t.Fatal(err)
		}
		want = append(want, extra)
		data, found, err := b.pages.GetBlock(ctx, b.held[RootReplayPayloads])
		if err != nil || !found {
			t.Fatalf("payload block: %v, %v", found, err)
		}
		held := &HeldRoots{}
		if err := held.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}
		if len(held.GetRoots()) != 1 || !held.GetRoots()[0].EqualsRef(extra) || !held.GetPrev().EqualsRef(prev) {
			t.Fatalf("admission %d wrote %v after %v, want only its payload after the last block", i, held, prev)
		}
	}
	// Adding payloads the set holds already, twice over and beside an
	// empty ref, moves nothing. Adding them beside a new payload records
	// only the new payload. The collection then keeps every payload the
	// set holds.
	held = b.held[RootReplayPayloads]
	if err := b.addPayloads(ctx, []*block.BlockRef{second, want[4], second, nil}, false); err != nil {
		t.Fatal(err)
	}
	if !refEqual(b.held[RootReplayPayloads], held) {
		t.Fatalf("re-adding held payloads moved the payloads root from %v to %v", held, b.held[RootReplayPayloads])
	}
	sixth := put(b, "sixth", shared)
	if err := b.addPayloads(ctx, []*block.BlockRef{third, sixth, sixth, fifth}, false); err != nil {
		t.Fatal(err)
	}
	want = append(want, sixth)
	data, found, err := b.pages.GetBlock(ctx, b.held[RootReplayPayloads])
	if err != nil || !found {
		t.Fatalf("payload block: %v, %v", found, err)
	}
	mixed := &HeldRoots{}
	if err := mixed.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	if len(mixed.GetRoots()) != 1 || !mixed.GetRoots()[0].EqualsRef(sixth) || !mixed.GetPrev().EqualsRef(held) {
		t.Fatalf("a mixed add wrote %v after %v, want only the new payload", mixed, held)
	}

	// That block, an append after an earlier one, does not read as the
	// block a published graph of several roots gets. Two roots alone read
	// as that block, and not with one more field.
	if _, ok := PublishedRoots(data); ok {
		t.Fatal("a HeldRoots block after an earlier one read as a published graph")
	}
	graph, err := refsEntry(&HeldRoots{Roots: []*block.BlockRef{fifth, sixth}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if roots, ok := PublishedRoots(graph.Data); !ok || len(roots) != 2 || !roots[0].EqualsRef(fifth) || !roots[1].EqualsRef(sixth) {
		t.Fatalf("published roots of two roots: %v, %v", roots, ok)
	}
	if _, ok := PublishedRoots(append(slices.Clone(graph.Data), 0x18, 0x01)); ok {
		t.Fatal("two roots and another field read as a published graph")
	}
	expect(b, "re-adding held payloads", want, append(slices.Clone(want), shared)...)

	reopened := rootSet{name: RootReplayPayloads}
	if err := b.readRootSet(ctx, &reopened); err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(reopened.roots, want, refEqual) || !slices.EqualFunc(b.payloads.roots, want, refEqual) {
		t.Fatalf("payloads read back = %v, held %v, want %v", reopened.roots, b.payloads.roots, want)
	}

	// An open that does not find the block the payloads root or a history
	// references fails: opening on an empty set would let the next move
	// reference the unread block as Previous and release every root it
	// references.
	world := put(b, "world", shared)
	release, err = b.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = b.addRoot(ctx, &b.cursorWorlds, world)
	release()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{RootReplayPayloads, RootReplayCursor} {
		c := &Adapter{
			rootLedger: rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), cursorWorlds: rootSet{name: RootReplayCursor}, payloads: rootSet{name: RootReplayPayloads}},
			le:         a.le,
			opened:     openedNow(),
			pages:      block.NewPendingStore(&hiddenBlockStore{StoreOps: b.pages.StoreOps, hide: b.held[name]}, 1<<20),
		}
		err := c.loadRoots(ctx)
		if errors.Is(err, block.ErrNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}

		// Show what the open on an empty set costs: a payload and a World
		// added beside it release the unread block's roots.
		extra := put(c, "extra "+name)
		if err := c.addPayloads(ctx, admit(c, extra).payloads, false); err != nil {
			t.Fatal(err)
		}
		release, err := c.rootMtx.Lock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = c.addRoot(ctx, &c.cursorWorlds, extra)
		release()
		if err != nil {
			t.Fatal(err)
		}
		collect()
		for _, ref := range []*block.BlockRef{second, third, fifth, world, shared} {
			if _, found, err := b.pages.GetBlock(ctx, ref); err != nil || !found {
				t.Fatalf("open without the %s block: collection freed %v: %v, %v", name, ref, found, err)
			}
		}
		t.Fatalf("opened without the %s block", name)
	}
}

// hiddenBlockStore reports the block hide as not found, as a store does that
// lost or has not fetched the block a root references.
type hiddenBlockStore struct {
	block.StoreOps
	// hide is the block reported as not found.
	hide *block.BlockRef
}

// GetBlock reports hide as not found and reads every other block.
func (s *hiddenBlockStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	if ref.EqualsRef(s.hide) {
		return nil, false, nil
	}
	return s.StoreOps.GetBlock(ctx, ref)
}

// TestInstallKeepsLaterCheckpointWorlds checks that an install of an earlier
// checkpoint keeps holding a later World Root returned while a kept position
// still is that World: Root stored its pages and dropped them from memory, so
// releasing it would leave the position referencing unheld pages.
func TestInstallKeepsLaterCheckpointWorlds(t *testing.T) {
	// Build an adapter whose checkpoint root holds an earlier and a later
	// World, with a position at the later one.
	ctx := t.Context()
	store := &flakyRootStore{StoreOps: block_mock.NewMockStore(0), roots: make(map[string]*block.BlockRef)}
	a := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}},
		opened:      openedNow(),
		replayState: newReplayOpening(),
		le:          logrus.NewEntry(logrus.New()),
		pages:       block.NewPendingStore(store, 1<<20),
	}
	earlier, err := block.BuildBlockRef([]byte("earlier World"), nil)
	if err != nil {
		t.Fatal(err)
	}
	later, err := block.BuildBlockRef([]byte("later World"), nil)
	if err != nil {
		t.Fatal(err)
	}
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: earlier}}}}
	a.replay.positions = []spacePosition{{state: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: later}}}}}
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.addRoot(ctx, &a.checkpointWorlds, earlier); err != nil {
		t.Fatal(err)
	}
	if err := a.addRoot(ctx, &a.checkpointWorlds, later); err != nil {
		t.Fatal(err)
	}
	release()

	// Install the earlier one as the replay base.
	trimNow(t, a)

	// The checkpoint root still holds the later World, and only it.
	if store.held()[RootCheckpoint].GetEmpty() || !a.checkpointWorlds.holds(later) || a.checkpointWorlds.holds(earlier) {
		t.Fatalf("checkpoint history after the install = %v", a.checkpointWorlds.roots)
	}
	if !store.held()[RootReplayBase].EqualsRef(earlier) {
		t.Fatal("the install did not hold the replay base")
	}
}

// TestTrimHoldsPagesLiveWorldsName checks, on a Volume that frees at once,
// that an install whose trim releases a World, from the cursor or checkpoint
// history or by moving the replay base off it, first holds the live Worlds in
// memory in its place: the head, the writer head, and a World a reader of the
// engine still reads. The pages only the released World held, which the live
// Worlds still reference, survive a collection. It fails without each hold,
// whatever the timing.
func TestTrimHoldsPagesLiveWorldsName(t *testing.T) {
	for _, name := range []string{RootReplayCursor, RootCheckpoint, RootReplayBase} {
		t.Run(name, func(t *testing.T) { runTrimHoldsPagesLiveWorldsName(t, name) })
	}
}

// runTrimHoldsPagesLiveWorldsName runs TestTrimHoldsPagesLiveWorldsName with
// the released World held by the root named name.
func runTrimHoldsPagesLiveWorldsName(t *testing.T, name string) {
	// Open an adapter on an in-memory Volume that frees at once.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)

	// Build three pages and a saved World over them.
	put := func(name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("trim " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.pages.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	pages := []*block.BlockRef{put("head page"), put("writer page"), put("read page")}
	saved := put("saved World", pages...)

	// The root holds the saved World, which stores the pages and drops them
	// from memory.
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	switch name {
	case RootReplayCursor:
		err = a.addRoot(ctx, &a.cursorWorlds, saved)
	case RootCheckpoint:
		err = a.addRoot(ctx, &a.checkpointWorlds, saved)
	default:
		err = a.moveRootsLocked(ctx, nil, block.NamedRoot{Name: RootReplayBase, Ref: saved})
	}
	release()
	if err != nil {
		t.Fatal(err)
	}

	// The head references one page, the writer head, a candidate not yet
	// admitted, references another, and a reader still reads a replaced
	// head that references the third.
	head, writer, read := put("head World", pages[0]), put("writer World", pages[1]), put("read World", pages[2])
	a.head, a.writer = world.Head{Root: head}, world.Head{Root: writer}
	a.readers = readRoots{read}
	base := put("base World")

	// A checkpoint installs at the base, with the head the only kept
	// position.
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}
	a.replay.positions = []spacePosition{{state: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: head}}}}}
	trimNow(t, a)

	// The base moved, the saved World is released, the live Worlds are
	// held, and the pages they reference survive a collection.
	if !refEqual(a.held[RootReplayBase], base) {
		t.Fatalf("replay base after the trim = %v, want the base World", a.held[RootReplayBase])
	}
	for _, live := range []*block.BlockRef{head, writer, read} {
		if !a.cursorWorlds.holds(live) {
			t.Fatalf("cursor history after the trim = %v, missing %v", a.cursorWorlds.roots, live)
		}
	}
	if a.cursorWorlds.holds(saved) || a.checkpointWorlds.holds(saved) {
		t.Fatalf("histories after the trim still hold the saved World: cursor %v, checkpoint %v", a.cursorWorlds.roots, a.checkpointWorlds.roots)
	}
	collect()
	for _, page := range pages {
		if _, found, err := a.pages.GetBlock(ctx, page); err != nil || !found {
			t.Fatalf("collection freed a page a live World names: %v, %v", found, err)
		}
	}
}

// TestTrimKeepsRestoredWorlds checks that an install at mount, before replay
// applied any operation, keeps the World the saved cursor ends at under the
// cursor root: the restored positions reference it, and no later save may
// hold it again before a collection.
func TestTrimKeepsRestoredWorlds(t *testing.T) {
	// Build an adapter whose cursor root holds the saved cursor's World, with
	// no position, head or reader yet.
	ctx := t.Context()
	store := &flakyRootStore{StoreOps: block_mock.NewMockStore(0), roots: make(map[string]*block.BlockRef)}
	a := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}},
		opened:      openedNow(),
		replayState: newReplayOpening(),
		le:          logrus.NewEntry(logrus.New()),
		pages:       block.NewPendingStore(store, 1<<20),
	}
	base, err := block.BuildBlockRef([]byte("base World"), nil)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := block.BuildBlockRef([]byte("saved World"), nil)
	if err != nil {
		t.Fatal(err)
	}
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.addRoot(ctx, &a.cursorWorlds, saved); err != nil {
		t.Fatal(err)
	}
	release()
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}
	a.replay.restored = []spacePosition{{state: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: saved}}}}}

	// The install at mount keeps it.
	trimNow(t, a)
	if !a.cursorWorlds.holds(saved) || store.held()[RootReplayCursor].GetEmpty() {
		t.Fatalf("cursor history after the install = %v, want the saved World", a.cursorWorlds.roots)
	}
}

// TestTrimMovesRootsTogether checks that a background trim moves the replay
// base and every history in one root move: a failed move leaves every root
// and history as it was, and the trim tries again until it lands them all.
func TestTrimMovesRootsTogether(t *testing.T) {
	// Build an adapter whose cursor root holds a World the install covers,
	// with a pending candidate and a head, over a store that fails every move
	// of the pending root.
	ctx := t.Context()
	store := &flakyRootStore{StoreOps: block_mock.NewMockStore(0), roots: make(map[string]*block.BlockRef)}
	a := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}},
		opened:      openedNow(),
		replayState: newReplayOpening(),
		le:          logrus.NewEntry(logrus.New()),
		pages:       block.NewPendingStore(store, 1<<20),
	}
	ref := func(name string) *block.BlockRef {
		t.Helper()
		r, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	covered, head, candidate, base := ref("covered World"), ref("head World"), ref("candidate World"), ref("base World")
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.addRoot(ctx, &a.cursorWorlds, covered); err != nil {
		t.Fatal(err)
	}
	release()
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}
	a.replay.positions = []spacePosition{{state: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: head}}}}}
	a.head, a.writer = world.Head{Root: head}, world.Head{Root: candidate}
	a.pending = []*spaceAdmission{{candidate: world.Candidate{Root: candidate}}}

	// A background trim whose move of the pending root fails moves no root.
	before := store.held()
	store.failed = make(chan struct{}, 1)
	store.set(RootPending)
	if err := a.trimInBackground(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-store.failed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	release, err = a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	moved := !maps.EqualFunc(store.held(), before, refEqual) || !a.cursorWorlds.holds(covered) || len(a.pendingWorlds.roots) != 0
	release()
	if moved {
		t.Fatalf("a failed trim moved roots: %v", store.held())
	}

	// It tries again and lands every move once the store takes them.
	store.set("")
	a.waitBackground()
	if !refEqual(store.held()[RootReplayBase], base) || a.cursorWorlds.holds(covered) || !a.cursorWorlds.holds(head) || !a.pendingWorlds.holds(candidate) {
		t.Fatalf("roots after the trim = %v, cursor %v, pending %v", store.held(), a.cursorWorlds.roots, a.pendingWorlds.roots)
	}
}

// TestTrimKeepsItsBaseAndSkipsOlderPlans checks that a background trim keeps
// its base live until it runs, so a sweep after a later install keeps the
// base's pages for its flush, and that a trim gathered before a newer one is
// skipped, so the replay base never moves back onto an older checkpoint's
// World.
func TestTrimKeepsItsBaseAndSkipsOlderPlans(t *testing.T) {
	// Keep two checkpoint Worlds, each over a page of its own.
	ctx := t.Context()
	store := &flakyRootStore{StoreOps: block_mock.NewMockStore(0), roots: make(map[string]*block.BlockRef)}
	a := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}},
		opened:      openedNow(),
		replayState: newReplayOpening(),
		le:          logrus.NewEntry(logrus.New()),
		pages:       block.NewPendingStore(store, 1<<20),
	}
	put := func(name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("plan " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.pages.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	firstPage, secondPage := put("first page"), put("second page")
	first, second := put("first World", firstPage), put("second World", secondPage)

	// The first install gathers a trim onto the first World, which waits for
	// the trim turn.
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: first}}}}
	turn, err := a.trimMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.trimInBackground(ctx); err != nil {
		t.Fatal(err)
	}

	// The second install moves the base on and sweeps. The first trim's
	// base keeps its page.
	a.replay.base = &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: second}}}
	a.sweep()
	if _, found, err := a.pages.GetBlock(ctx, firstPage); err != nil || !found {
		t.Fatalf("a sweep dropped the page of a waiting trim's base: %v, %v", found, err)
	}

	// The second install gathers its trim. Once the turn opens, the first
	// trim is skipped and the replay base moves onto the second World
	// alone.
	if err := a.trimInBackground(ctx); err != nil {
		t.Fatal(err)
	}
	turn()
	a.waitBackground()
	if !refEqual(store.held()[RootReplayBase], second) {
		t.Fatalf("replay base after both trims = %v, want the second World", store.held()[RootReplayBase])
	}
	if slices.Contains(store.moved, RootReplayBase+"="+first.MarshalString()) {
		t.Fatalf("the older trim moved the replay base onto its World: %v", store.moved)
	}
}

// TestBackgroundStoresKeepTheirOwnRoots checks that each background store
// keeps its roots live under its own token, so one store's end leaves the
// same root live while another store holds it, and that a run that ended
// starts no store.
func TestBackgroundStoresKeepTheirOwnRoots(t *testing.T) {
	// Two stores hold the same root, as a trim's plan copies a store's.
	a := &Adapter{}
	a.replay = &spaceReplay{a: a, base: &InnerState{}}
	root, err := block.BuildBlockRef([]byte("stored World"), nil)
	if err != nil {
		t.Fatal(err)
	}
	live := func() bool { return slices.ContainsFunc(a.gatherLive().memory, root.EqualsRef) }
	first, _ := a.startBackground(root)
	second, _ := a.startBackground(root)

	// The second store's end leaves the root live for the first store,
	// but the first store's end does not.
	second()
	if !live() {
		t.Fatal("one store's end dropped a root another store holds")
	}
	first()
	if live() {
		t.Fatal("a root stayed live after every store holding it ended")
	}

	// A run that ended starts nothing.
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.stopped = true
	})
	if _, ok := a.startBackground(root); ok {
		t.Fatal("a store started after the run ended")
	}
	a.waitBackground()
}

// readRoots are the Worlds a test's engine readers still read.
type readRoots []*block.BlockRef

// ReadRoots returns the Worlds.
func (r readRoots) ReadRoots() []*block.BlockRef {
	return r
}

// openedNow returns the closed opened channel of an adapter a test builds
// directly, as Execute leaves it once it read the held roots, so Root, Apply
// and Install run at once.
func openedNow() chan struct{} {
	opened := make(chan struct{})
	close(opened)
	return opened
}

// TestGatherLiveKeepsPublishableHeads checks that a head the engine may still
// publish after the Space moved on stays live: the head a watch is reporting,
// until its report returns, and an accepted admission's candidate and head,
// until its Release. An admission whose committer stopped waiting before the
// decision is not held, since its committer never publishes or releases it.
func TestGatherLiveKeepsPublishableHeads(t *testing.T) {
	// Build an adapter with three heads.
	ref := func(name string) *block.BlockRef {
		t.Helper()
		r, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first, second, candidate := ref("first World"), ref("second World"), ref("candidate World")
	a := &Adapter{turnPipeline: turnPipeline{queue: &opQueue{}}, le: logrus.NewEntry(logrus.New())}
	a.replay = &spaceReplay{a: a}
	live := func(root *block.BlockRef) bool {
		return slices.ContainsFunc(a.gatherLive().memory, root.EqualsRef)
	}
	setReportable := func(root *block.BlockRef, seqno uint64) {
		a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			a.head = world.Head{Root: root, Seqno: seqno, Durable: true}
			a.reportable = a.head
			broadcast()
		})
	}

	// A watch whose report blocks keeps the head it reports after the Space
	// moves past it.
	reporting, unblock := make(chan world.Head, 2), make(chan struct{})
	release, err := a.WatchHead(t.Context(), func(h world.Head) {
		reporting <- h
		<-unblock
	})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	setReportable(first, 1)
	if h := <-reporting; !h.Root.EqualsRef(first) {
		t.Fatalf("the watch reported %v, want the first head", h)
	}
	setReportable(second, 2)
	if !live(first) || !live(second) {
		t.Fatal("a trim during the report would drop the head the watch is reporting")
	}

	// The report returns, the watch skips to the latest head, and the head it
	// reported leaves the live set.
	unblock <- struct{}{}
	if h := <-reporting; !h.Root.EqualsRef(second) {
		t.Fatalf("the watch reported %v after the first head, want the latest", h)
	}
	close(unblock)
	release()
	if live(first) {
		t.Fatal("the reported head stayed live after its report returned")
	}

	// An accepted admission keeps its candidate after the Space moves past
	// it, until its Release.
	adm := a.newAdmission(world.Candidate{Root: candidate, Seqno: 3}, nil, nil, nil)
	a.decide([]*spaceAdmission{adm}, world.Accepted, "", nil)
	setReportable(ref("later World"), 4)
	if !live(candidate) {
		t.Fatal("a trim before the commit publishes would drop its accepted candidate")
	}
	adm.Release()
	if live(candidate) {
		t.Fatal("the accepted candidate stayed live after Release")
	}

	// An accepted admission names the reportable head, not an installed head
	// whose retained roots are not held yet, and keeps that head live with
	// its candidate when the head is a rebase of it.
	rebased, rebasedCandidate := ref("rebased World"), ref("rebased candidate World")
	setReportable(rebased, 7)
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.head = world.Head{Root: ref("unheld World"), Seqno: 8, Durable: true}
	})
	adm = a.newAdmission(world.Candidate{Root: rebasedCandidate, Seqno: 6}, nil, nil, nil)
	a.decide([]*spaceAdmission{adm}, world.Accepted, "", nil)
	if h := adm.Head(); !h.Root.EqualsRef(rebased) || h.Seqno != 7 {
		t.Fatalf("the accepted admission names %v, want the reportable head", h)
	}
	setReportable(ref("after rebase World"), 9)
	if !live(rebased) || !live(rebasedCandidate) {
		t.Fatal("a trim before the commit publishes would drop its rebased head")
	}
	adm.Release()
	if live(rebased) || live(rebasedCandidate) {
		t.Fatal("the rebased head stayed live after Release")
	}

	// A Release before the decision leaves the admission unheld.
	early := a.newAdmission(world.Candidate{Root: ref("released World"), Seqno: 10}, nil, nil, nil)
	early.Release()
	a.decide([]*spaceAdmission{early}, world.Accepted, "", nil)
	if len(a.accepted) != 0 {
		t.Fatal("an admission released before its decision stays held with nothing to release it")
	}

	// An abandoned wait leaves its admission unheld.
	abandoned := a.newAdmission(world.Candidate{Root: ref("abandoned World"), Seqno: 5}, nil, nil, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if decision, err := abandoned.WaitDecided(ctx); decision != world.Undecided || err == nil {
		t.Fatalf("an ended wait returned %v, %v, want undecided", decision, err)
	}
	a.decide([]*spaceAdmission{abandoned}, world.Accepted, "", nil)
	if len(a.accepted) != 0 {
		t.Fatal("an abandoned admission stays held with nothing to release it")
	}
}

// TestTrimKeepsWorldHeldOutside checks, on a Volume that frees at once, that
// a trim whose adapter read the import root before another writer appended a
// World to it, as a migration's HoldImport does, reads the roots again and
// completes, and that the appended World and its page stay held through the
// trim and a collection while the World the checkpoint history held is
// released.
func TestTrimKeepsWorldHeldOutside(t *testing.T) {
	// Open an adapter on an in-memory Volume that frees at once.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	store := a.so.GetBlockStore()
	put := func(store block.StoreOps, name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("outside " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// The adapter holds an earlier World in its checkpoint history.
	earlier := put(a.pages, "earlier World")
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = a.addRoot(ctx, &a.checkpointWorlds, earlier)
	release()
	if err != nil {
		t.Fatal(err)
	}

	// Another writer stores a World with a page under a stage, appends it to
	// the history, then ends the stage, and a collection runs.
	staged, endStage, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	page := put(staged, "migrated page")
	migrated := put(staged, "migrated World", page)
	if err := HoldImport(ctx, store, migrated); err != nil {
		endStage()
		t.Fatal(err)
	}
	endStage()
	collect()

	// A checkpoint installs at a new base. The adapter's import root is
	// stale, so its first move fails, and the trim reads again and
	// completes.
	base := put(a.pages, "base World")
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}
	trimCtx, cancelTrim := context.WithCancel(ctx)
	defer cancelTrim()
	trimmed := make(chan error, 1)
	go func() {
		err := a.trimInBackground(trimCtx)
		if err == nil {
			a.waitBackground()
		}
		trimmed <- err
	}()
	select {
	case err := <-trimmed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		cancelTrim()
		t.Fatal("the trim did not complete within 10s: it retries a move from the history it read before the append")
	}
	if !refEqual(a.held[RootReplayBase], base) {
		t.Fatalf("replay base after the trim = %v, want the base World", a.held[RootReplayBase])
	}
	if !a.imported.holds(migrated) || a.checkpointWorlds.holds(earlier) {
		t.Fatalf("import root %v and checkpoint history %v after the trim, want the migrated World imported and the history empty", a.imported.roots, a.checkpointWorlds.roots)
	}

	// The migrated World and its page survive a collection.
	collect()
	for _, ref := range []*block.BlockRef{migrated, page} {
		if _, found, err := store.GetBlock(ctx, ref); err != nil || !found {
			t.Fatalf("collection freed the migrated World's block %v: %v, %v", ref, found, err)
		}
	}
}

// TestTrimKeepsImportGatheredBefore checks, on a Volume that frees at once,
// that a trim gathered after the Adapter read a World another writer holds
// under the import root, as a migration's is when the Space opens before its
// first install, keeps that World when it lands after the writer's stage
// ended, and that the trim that moves the replay base onto the World releases
// it from the import root with the World still held.
func TestTrimKeepsImportGatheredBefore(t *testing.T) {
	// Open an adapter on an in-memory Volume that frees at once.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	store := a.so.GetBlockStore()
	put := func(store block.StoreOps, name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("import " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	requireHeld := func(step string, refs ...*block.BlockRef) {
		t.Helper()
		collect()
		for _, ref := range refs {
			if _, found, err := store.GetBlock(ctx, ref); err != nil || !found {
				t.Fatalf("%s: collection freed the imported World's block %v: %v, %v", step, ref, found, err)
			}
		}
	}

	// Another writer stores a World with a page under a stage and holds it
	// under the import root, and the Adapter opens and reads it.
	staged, endStage, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	page := put(staged, "migrated page")
	migrated := put(staged, "migrated World", page)
	if err := HoldImport(ctx, store, migrated); err != nil {
		t.Fatal(err)
	}
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = a.readHeldRoots(ctx, heldRootNames)
	if err == nil {
		err = a.readRootSets(ctx)
	}
	release()
	if err != nil {
		t.Fatal(err)
	}

	// The install of the placeholder checkpoint gathers its trim, the
	// writer's stage ends, and the trim lands: the World stays held.
	placeholder := put(a.pages, "placeholder World")
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: placeholder}}}}
	plan, err := a.gatherTrim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	endStage()
	if err := runTrimLocked(ctx, a, plan); err != nil {
		t.Fatal(err)
	}
	requireHeld("after the placeholder's trim", migrated, page)
	if !a.imported.holds(migrated) {
		t.Fatalf("import root after the placeholder's trim = %v, want the migrated World", a.imported.roots)
	}

	// The install of the migrated checkpoint moves the base onto the World
	// and releases it from the import root in the same move.
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: migrated}}}}
	plan, err = a.gatherTrim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := runTrimLocked(ctx, a, plan); err != nil {
		t.Fatal(err)
	}
	if !refEqual(a.held[RootReplayBase], migrated) || len(a.imported.roots) != 0 {
		t.Fatalf("replay base %v and import root %v after the install, want the base on the migrated World and the import root empty", a.held[RootReplayBase], a.imported.roots)
	}
	requireHeld("after the migrated install", migrated, page)
}

// TestTrimKeepsAdmissionHeldDuringGather checks, on a Volume that frees at
// once, that a trim keeps the World of an admission that enters pending and
// holds its World between the trim's two reads, after the writer's stage that
// stored the World's drained pages ended.
func TestTrimKeepsAdmissionHeldDuringGather(t *testing.T) {
	// Open an adapter on an in-memory Volume that frees at once.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	store := a.so.GetBlockStore()
	put := func(store block.StoreOps, name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("admitted " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// A capacity drain stores the candidate's World to the store under the
	// writer's stage, and the World's pages stay nowhere else.
	staged, endStage, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	defer endStage()
	page := put(staged, "drained page")
	root := put(staged, "drained World", page)
	adm := a.newAdmission(world.Candidate{Root: root, Staged: true}, nil, nil, nil)

	// A checkpoint installs and gathers its trim. Between the trim's two
	// reads, the admission enters pending and holds its World, as Admit does.
	base := put(a.pages, "base World")
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}
	hook := func() {
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { a.admitLocked(adm) })
		if err := a.holdAdmitted(ctx, adm, true); err != nil {
			t.Error(err)
		}
	}
	trimGatherHook.Store(&hook)
	plan, err := a.gatherTrim(ctx)
	trimGatherHook.Store(nil)
	if err != nil || t.Failed() {
		t.Fatal(err)
	}

	// The transaction ends with its stage, the trim lands, and a collection
	// runs: the admission's World and its drained page stay held.
	endStage()
	if err := runTrimLocked(ctx, a, plan); err != nil {
		t.Fatal(err)
	}
	collect()
	if !a.pendingWorlds.holds(root) {
		t.Fatalf("pending root after the trim = %v, want the admitted World", a.pendingWorlds.roots)
	}
	for _, ref := range []*block.BlockRef{root, page} {
		if _, found, err := store.GetBlock(ctx, ref); err != nil || !found {
			t.Fatalf("collection freed the admitted World's block %v: %v, %v", ref, found, err)
		}
	}
}

// TestTrimKeepsReaddedDeterministicWorld checks that a trim gathered while a
// previously failed admission's deterministic World root sits in pendingWorlds
// (absent from live) does not strip that root when a retry re-adds it before
// runTrim executes.
func TestTrimKeepsReaddedDeterministicWorld(t *testing.T) {
	// Open an adapter on an in-memory Volume that frees at once.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	store := a.so.GetBlockStore()
	put := func(store block.StoreOps, name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("readded " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// Store a candidate's World and hold it in pendingWorlds, then drop it
	// from live (as a failed admission does) before gatherTrim runs.
	staged, endStage, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	defer endStage()
	page := put(staged, "drained page")
	root := put(staged, "drained World", page)
	first := a.newAdmission(world.Candidate{Root: root, Staged: true}, nil, nil, nil)
	if err := a.holdAdmitted(ctx, first, true); err != nil {
		t.Fatal(err)
	}
	base := put(a.pages, "base World")
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}

	// Gather the trim plan while root is in pendingWorlds and not in live.
	plan, err := a.gatherTrim(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Before background runTrim runs, a retry re-admits and re-holds the same
	// deterministic World ref, and its stage ends.
	retry := a.newAdmission(world.Candidate{Root: root, Staged: true}, nil, nil, nil)
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { a.admitLocked(retry) })
	if err := a.holdAdmitted(ctx, retry, true); err != nil {
		t.Fatal(err)
	}
	endStage()

	// The gathered trim runs and a collection runs: pendingWorlds still holds
	// root, and neither root nor page is freed.
	if err := runTrimLocked(ctx, a, plan); err != nil {
		t.Fatal(err)
	}
	collect()
	if !a.pendingWorlds.holds(root) {
		t.Fatalf("pending root after the trim = %v, want the re-admitted World", a.pendingWorlds.roots)
	}
	for _, ref := range []*block.BlockRef{root, page} {
		if _, found, err := store.GetBlock(ctx, ref); err != nil || !found {
			t.Fatalf("collection freed the re-admitted World's block %v: %v, %v", ref, found, err)
		}
	}
}

// TestTrimReleasesBaseAddedAfterGather checks that a checkpoint store adding
// the trim's base after the gather, before the replay base moves onto it,
// leaves only replay-base holding that World once the trim runs, and that a
// collection keeps the World.
func TestTrimReleasesBaseAddedAfterGather(t *testing.T) {
	// Open an adapter on an in-memory Volume that frees at once, with a
	// checkpoint World over a page.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	put := func(name string, children ...*block.BlockRef) *block.BlockRef {
		t.Helper()
		data := []byte("late base " + name)
		for _, c := range children {
			data = append(data, c.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.pages.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, Refs: children, RefsKnown: true}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	page := put("page")
	base := put("World", page)
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}

	// The install gathers its trim, then the checkpoint store adds the World
	// while replay-base does not yet hold it.
	plan, err := a.gatherTrim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.addRoot(ctx, &a.checkpointWorlds, base); err != nil {
		t.Fatal(err)
	}
	release()

	// The trim moves replay-base onto the World and drops it from the
	// checkpoint root in the same move. A collection keeps its blocks.
	if err := runTrimLocked(ctx, a, plan); err != nil {
		t.Fatal(err)
	}
	collect()
	if !refEqual(a.held[RootReplayBase], base) || a.checkpointWorlds.holds(base) {
		t.Fatalf("replay base %v, checkpoint roots %v after the trim", a.held[RootReplayBase], a.checkpointWorlds.roots)
	}
	store := a.so.GetBlockStore()
	for _, ref := range []*block.BlockRef{base, page} {
		if _, found, err := store.GetBlock(ctx, ref); err != nil || !found {
			t.Fatalf("collection freed the replay base's block %v: %v, %v", ref, found, err)
		}
	}
}

// runTrimLocked runs plan as the trim turn does.
func runTrimLocked(ctx context.Context, a *Adapter, plan *trimPlan) error {
	release, err := a.trimMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return a.runTrim(ctx, plan)
}

// TestStaleAdapterTrimFails checks that a trim of a stale Adapter, whose
// replay base another Adapter on the same bucket moved, fails and moves no
// root, rather than reread the base and move it back.
func TestStaleAdapterTrimFails(t *testing.T) {
	// Open two Adapters on one bucket that frees at once.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	b := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}, payloads: rootSet{name: RootReplayPayloads}},
		le:          a.le,
		so:          a.so,
		opened:      openedNow(),
		replayState: newReplayOpening(),
		pages:       block.NewPendingStore(a.so.GetBlockStore().(*bucketStore).StoreOps, 1<<20),
	}
	put := func(store block.StoreOps, name string) *block.BlockRef {
		t.Helper()
		ref, _, err := store.PutBlock(ctx, []byte("stale "+name), &block.PutOpts{RefsKnown: true})
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	trim := func(a *Adapter, base *block.BlockRef) error {
		t.Helper()
		a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: base}}}}
		plan, err := a.gatherTrim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return a.runTrim(ctx, plan)
	}

	// A installs Y, and B reads it.
	y := put(a.pages, "Y")
	if err := trim(a, y); err != nil {
		t.Fatal(err)
	}
	if err := b.readHeldRoots(ctx, heldRootNames); err != nil {
		t.Fatal(err)
	}

	// A moves on to X. B, still at Y, installs Z: its move fails and
	// moves nothing.
	x := put(a.pages, "X")
	if err := trim(a, x); err != nil {
		t.Fatal(err)
	}
	z := put(b.pages, "Z")
	if err := trim(b, z); !errors.Is(err, block.ErrRootMoved) {
		t.Fatalf("stale trim = %v, want ErrRootMoved", err)
	}
	base, err := a.pages.GetRoot(ctx, RootReplayBase)
	if err != nil {
		t.Fatal(err)
	}
	if !refEqual(base, x) {
		t.Fatalf("replay base after the stale trim = %v, want X", base)
	}
	collect()
	if _, found, err := a.pages.GetBlock(ctx, x); err != nil || !found {
		t.Fatalf("collection freed the base A holds: %v, %v", found, err)
	}
}

// TestStaleAdapterHistoryRewriteFails checks that a trim whose checkpoint
// history a stale Adapter rewrote, dropping a World the trim's base
// references, fails with ErrRootMoved and moves no root, rather than read the
// rewritten history and move the base onto a World nothing holds. Only an
// append that keeps the held block in its Prev chain lets the trim read
// again.
func TestStaleAdapterHistoryRewriteFails(t *testing.T) {
	// Open two Adapters on one bucket that frees at once.
	ctx := t.Context()
	a, _ := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	b := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}, payloads: rootSet{name: RootReplayPayloads}},
		le:          a.le,
		so:          a.so,
		opened:      openedNow(),
		replayState: newReplayOpening(),
		pages:       block.NewPendingStore(a.so.GetBlockStore().(*bucketStore).StoreOps, 1<<20),
	}
	put := func(name string) *block.BlockRef {
		t.Helper()
		ref, _, err := a.pages.PutBlock(ctx, []byte("rewrite "+name), &block.PutOpts{RefsKnown: true})
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	locked := func(a *Adapter, fn func() error) {
		t.Helper()
		release, err := a.rootMtx.Lock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = fn()
		release()
		if err != nil {
			t.Fatal(err)
		}
	}

	// A holds the checkpoint World Wc in its history, and B reads it.
	wc := put("Wc")
	locked(a, func() error { return a.addRoot(ctx, &a.checkpointWorlds, wc) })
	locked(b, func() error {
		if err := b.readHeldRoots(ctx, heldRootNames); err != nil {
			return err
		}
		return b.readRootSet(ctx, &b.checkpointWorlds)
	})

	// B rewrites the history alone, dropping Wc, as a stale trim does.
	other := put("other")
	locked(b, func() error {
		return b.setRootSets(ctx, []*rootSet{&b.checkpointWorlds}, [][]*block.BlockRef{{other}}, nil)
	})
	before := map[string]*block.BlockRef{}
	for _, name := range []string{RootReplayBase, RootCheckpoint} {
		ref, err := a.pages.GetRoot(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = ref
	}

	// A's trim onto Wc fails and moves nothing.
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: wc}}}}
	plan, err := a.gatherTrim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.runTrim(ctx, plan); !errors.Is(err, block.ErrRootMoved) {
		t.Fatalf("trim after a history rewrite = %v, want ErrRootMoved", err)
	}
	for name, want := range before {
		ref, err := a.pages.GetRoot(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if !refEqual(ref, want) {
			t.Fatalf("%s after the failed trim = %v, want %v", name, ref, want)
		}
	}
}

// putPayloads stores n blocks named by prefix and returns their refs.
func putPayloads(ctx context.Context, t *testing.T, store block.StoreOps, prefix string, n int) []*block.BlockRef {
	t.Helper()
	refs := make([]*block.BlockRef, 0, n)
	var batch []*block.PutBatchEntry
	for i := range n {
		data := []byte(prefix + strconv.Itoa(i))
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
		batch = append(batch, &block.PutBatchEntry{Ref: ref, Data: data, RefsKnown: true})
		if len(batch) == 1024 || i == n-1 {
			if _, err := store.PutBlockBatch(ctx, batch); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	return refs
}

// holdOrder records an order whose resolved operations each reference one of
// refs as the last order Hold saw, on the checkpoint World w.
func holdOrder(a *Adapter, w *block.BlockRef, refs []*block.BlockRef, unresolved bool) {
	st := &payloadState{world: w, ops: make(map[string]opHold, len(refs)), keys: make(map[block.RefKey]int, len(refs)), unresolved: unresolved}
	for i, ref := range refs {
		op := newOpHold([]*block.BlockRef{ref}, nil)
		st.ops[strconv.Itoa(i)] = op
		st.keys[op.keys[0]]++
	}
	a.stateHold = st
}

// TestResetPayloadsKeepsUnresolved checks, on a Volume that frees at once,
// that a cursor save at a held checkpoint World drops no payload while an
// operation of the order is unresolved, as after a restart before a plugin
// registers, since the payload may be that operation's, and that the save
// drops the payloads no operation references once every operation resolved.
func TestResetPayloadsKeepsUnresolved(t *testing.T) {
	// Hold a named payload and one only an unresolved operation
	// references.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	store := a.so.GetBlockStore()
	staged, endStage, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	refs := putPayloads(ctx, t, staged, "payload ", 2)
	named, unnamed := refs[0], refs[1]
	if err := a.addPayloads(ctx, refs, false); err != nil {
		t.Fatal(err)
	}
	endStage()
	w := putPayloads(ctx, t, a.pages, "World ", 1)[0]
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: w}}}}
	requireRead := func(step string, ref *block.BlockRef, want bool) {
		t.Helper()
		if _, found, err := store.GetBlock(ctx, ref); err != nil || found != want {
			t.Fatalf("%s: block %s found %v, %v, want found %v", step, ref.MarshalString(), found, err, want)
		}
	}

	// A save while an operation is unresolved keeps both.
	holdOrder(a, w, []*block.BlockRef{named}, true)
	if err := a.resetPayloads(ctx, true); err != nil {
		t.Fatal(err)
	}
	collect()
	requireRead("unresolved", named, true)
	requireRead("unresolved", unnamed, true)

	// Once the operation resolved without referencing more payloads, the
	// save drops the other.
	holdOrder(a, w, []*block.BlockRef{named}, false)
	if err := a.resetPayloads(ctx, true); err != nil {
		t.Fatal(err)
	}
	if !a.payloads.holds(named) || a.payloads.holds(unnamed) {
		t.Fatalf("payload set %v after the resolved save, want only the named payload", a.payloads.roots)
	}
	collect()
	requireRead("resolved", named, true)
	requireRead("resolved", unnamed, false)
}

// TestResetPayloadsKeepsAdmittedPayload checks, on a Volume that frees at
// once, that a cursor save that drops payloads keeps one a pending admission
// held before the save read the set.
func TestResetPayloadsKeepsAdmittedPayload(t *testing.T) {
	ctx := t.Context()
	f := newAdmittedPayloads(t)
	f.admit(f.admitted)
	f.save(ctx, t)
	f.check(ctx, t, f.admitted)
}

// TestResetPayloadsKeepsPayloadAdmittedAfterPlan checks, on a Volume that
// frees at once, that a cursor save keeps a held payload an admission
// references between the save's plan to drop it and its move, which appends
// nothing since the set already holds it.
func TestResetPayloadsKeepsPayloadAdmittedAfterPlan(t *testing.T) {
	ctx := t.Context()
	f := newAdmittedPayloads(t)
	f.a.resetPlanned = func() {
		f.a.resetPlanned = nil
		f.admit(f.admitted)
		if err := f.a.addPayloads(ctx, []*block.BlockRef{f.admitted}, false); err != nil {
			t.Error(err)
		}
	}
	f.save(ctx, t)
	if f.a.resetPlanned != nil {
		t.Fatal("the save planned no drop")
	}
	f.check(ctx, t, f.admitted)
}

// admittedPayloads is an adapter on a Volume that frees at once, holding
// three payloads at a held checkpoint World: one the order references, one an
// admission may reference, and one nothing references, which a save drops.
type admittedPayloads struct {
	// a is the adapter.
	a *Adapter
	// collect collects the Volume.
	collect func()
	// world is the checkpoint World the base holds.
	world *block.BlockRef
	// named, admitted and unnamed are the payloads.
	named, admitted, unnamed *block.BlockRef
}

// newAdmittedPayloads holds the three payloads.
func newAdmittedPayloads(t *testing.T) *admittedPayloads {
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	staged, endStage, err := block.OpenStage(ctx, a.so.GetBlockStore())
	if err != nil {
		t.Fatal(err)
	}
	refs := putPayloads(ctx, t, staged, "payload ", 3)
	if err := a.addPayloads(ctx, refs, false); err != nil {
		t.Fatal(err)
	}
	endStage()
	w := putPayloads(ctx, t, a.pages, "World ", 1)[0]
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: w}}}}
	return &admittedPayloads{a: a, collect: collect, world: w, named: refs[0], admitted: refs[1], unnamed: refs[2]}
}

// admit records a pending admission of payloads, as Admit does before it
// holds them.
func (f *admittedPayloads) admit(payloads ...*block.BlockRef) {
	adm := &spaceAdmission{state: admissionQueued, payloads: payloads, done: make(chan struct{})}
	f.a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		f.a.pending = append(f.a.pending, adm)
	})
}

// save runs a cursor save at the World of an order referencing only the named
// payload, then collects.
func (f *admittedPayloads) save(ctx context.Context, t *testing.T) {
	t.Helper()
	holdOrder(f.a, f.world, []*block.BlockRef{f.named}, false)
	if err := f.a.resetPayloads(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.collect()
}

// check requires the named payload and each of kept held and readable, and
// the unnamed payload freed.
func (f *admittedPayloads) check(ctx context.Context, t *testing.T, kept ...*block.BlockRef) {
	t.Helper()
	store := f.a.so.GetBlockStore()
	for _, ref := range append([]*block.BlockRef{f.named}, kept...) {
		if !f.a.payloads.holds(ref) {
			t.Fatalf("payload set %v dropped %s", f.a.payloads.roots, ref.MarshalString())
		}
		if _, found, err := store.GetBlock(ctx, ref); err != nil || !found {
			t.Fatalf("collection freed held payload %s: %v, %v", ref.MarshalString(), found, err)
		}
	}
	if f.a.payloads.holds(f.unnamed) {
		t.Fatalf("payload set %v kept the payload nothing names", f.a.payloads.roots)
	}
	if _, found, err := store.GetBlock(ctx, f.unnamed); err != nil || found {
		t.Fatalf("collection kept the payload nothing names: %v, %v", found, err)
	}
}

// TestResetPayloadsBeforeAdmissionKeeps checks that a payloads reset that runs
// once an admission is pending and before its blocks are kept leaves the
// admission's payload out of the set, so the admission's own hold stores it. A
// reset that named it would make that hold skip the payload, and the queued
// operation would reference a block no store holds.
func TestResetPayloadsBeforeAdmissionKeeps(t *testing.T) {
	for _, drops := range []bool{false, true} {
		t.Run("drops="+strconv.FormatBool(drops), func(t *testing.T) {
			// Admit a write whose payload no store holds yet.
			ctx := t.Context()
			f := newAdmittedPayloads(t)
			data := []byte("payload of a write not kept yet")
			payload, err := block.BuildBlockRef(data, nil)
			if err != nil {
				t.Fatal(err)
			}
			adm := f.a.newAdmission(world.Candidate{
				Entries: []*block.PutBatchEntry{{Ref: payload, Data: data, RefsKnown: true}},
			}, nil, []*block.BlockRef{payload}, nil)
			f.a.admit(adm)

			// Reset before the write keeps its blocks, appending or dropping.
			if drops {
				f.save(ctx, t)
			} else if err := f.a.resetPayloads(ctx, false); err != nil {
				t.Fatal(err)
			}
			if f.a.payloads.holds(payload) {
				t.Fatal("the reset named a payload before its write kept it")
			}

			// The write's own hold stores the payload and names it, and it
			// survives a collection.
			if err := f.a.keepAdmitted(ctx, adm); err != nil {
				t.Fatal(err)
			}
			if err := f.a.moves.landAll(ctx, f.a.pages); err != nil {
				t.Fatal(err)
			}
			f.collect()
			if !f.a.payloads.holds(payload) {
				t.Fatalf("payload set %v misses the write's payload", f.a.payloads.roots)
			}
			if found, err := f.a.so.GetBlockStore().GetBlockExists(ctx, payload); err != nil || !found {
				t.Fatalf("the write's payload is held but not stored: %v, %v", found, err)
			}

			// A later reset keeps it while the write is pending.
			f.save(ctx, t)
			f.check(ctx, t, payload)
		})
	}
}

// TestResetPayloadsKeepsUnknownWrite checks that a payloads reset keeps the
// payload of a sent write that ended with an unknown outcome, whose operation
// may be durable before any order shows it. The next adapter over the same roots
// keeps it too, until the settle set resolves the write. A refused write's
// payload is dropped at once.
func TestResetPayloadsKeepsUnknownWrite(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run("unknown="+strconv.FormatBool(unknown), func(t *testing.T) {
			// Send a write whose payload the set holds, then end it.
			ctx := t.Context()
			f := newAdmittedPayloads(t)
			f.a.settles = newSettleSet()
			f.admit(f.admitted)
			adm := f.a.pending[0]
			f.a.registerSent(adm)
			adm.receipt.Publish(&sobject.SOOperationPosition{PeerId: "peer", Nonce: 1, OpHash: []byte("write")})
			err := errors.New("refused")
			if unknown {
				err = durabilityUnknown(adm.receipt.OpHash(), err)
			}
			f.a.fail(adm, err)

			// requireDropped requires the write's payload out of the set.
			requireDropped := func(step string) {
				t.Helper()
				f.check(ctx, t)
				if f.a.payloads.holds(f.admitted) {
					t.Fatalf("%s: the reset kept the write's payload", step)
				}
			}
			f.save(ctx, t)
			if !unknown {
				requireDropped("refused")
				return
			}
			f.check(ctx, t, f.admitted)

			// The next adapter's order lacks the write, and it keeps the payload.
			old := f.a
			f.a = &Adapter{
				rootLedger:   rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, imported: rootSet{name: RootImport}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}, payloads: rootSet{name: RootReplayPayloads}},
				turnPipeline: turnPipeline{settles: old.settles},
				le:           old.le,
				so:           old.so,
				opened:       openedNow(),
				pages:        block.NewPendingStore(old.pages.StoreOps, 1<<20),
				replay:       old.replay,
			}
			if err := f.a.loadRoots(ctx); err != nil {
				t.Fatal(err)
			}
			unnamed := putPayloads(ctx, t, f.a.pages, "dropped by the next adapter ", 1)
			if err := f.a.addPayloads(ctx, unnamed, false); err != nil {
				t.Fatal(err)
			}
			f.save(ctx, t)
			if f.a.payloads.holds(unnamed[0]) {
				t.Fatal("the next adapter's reset dropped nothing")
			}
			f.check(ctx, t, f.admitted)

			// Once the write settles as not stored, a reset drops it.
			f.a.settles.resolve(adm.sent, world.Head{}, false, nil)
			f.save(ctx, t)
			requireDropped("settled")
		})
	}
}

// TestAddPayloadsStoresNamedPayload checks that a local write stores its
// payload when another device's operation named the same payload before this
// store had it, and that after a repeat the set read back names the payload
// once.
func TestAddPayloadsStoresNamedPayload(t *testing.T) {
	// Name a payload the store lacks, as the hold of a peer's operation does.
	ctx := t.Context()
	f := newAdmittedPayloads(t)
	data := []byte("payload two devices write")
	payload, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.addPayloads(ctx, []*block.BlockRef{payload}, false); err != nil {
		t.Fatal(err)
	}

	// Write the same payload here, twice.
	write := func() {
		t.Helper()
		adm := f.a.newAdmission(world.Candidate{
			Entries: []*block.PutBatchEntry{{Ref: payload, Data: data, RefsKnown: true}},
		}, nil, []*block.BlockRef{payload}, nil)
		f.a.admit(adm)
		if err := f.a.keepAdmitted(ctx, adm); err != nil {
			t.Fatal(err)
		}
		if err := f.a.moves.landAll(ctx, f.a.pages); err != nil {
			t.Fatal(err)
		}
	}
	write()
	write()

	// The payload is stored and outlives a collection.
	f.collect()
	if found, err := f.a.so.GetBlockStore().GetBlockExists(ctx, payload); err != nil || !found {
		t.Fatalf("the write's payload is named but not stored: %v, %v", found, err)
	}
	read := rootSet{name: RootReplayPayloads}
	if err := f.a.readRootSet(ctx, &read); err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(read.roots, f.a.payloads.roots, refEqual) {
		t.Fatalf("the stored set reads %v, want %v", read.roots, f.a.payloads.roots)
	}
}

// TestResetPayloadsLockTime times cursor saves that drop payloads at the
// state's operation bound, MaxOperations operations each referencing a
// payload, and the longest a local writer waits for rootMtx meanwhile.
func TestResetPayloadsLockTime(t *testing.T) {
	// Skip the browser runtime, whose times measure the interpreter.
	if runtime.GOOS == "js" {
		t.Skip("production-scale lock timing is too slow under GoScript and measures the interpreter; the TestResetPayloads correctness tests run there")
	}
	t.Run("keep all, drop half", func(t *testing.T) { timeResetPayloads(t, sobject.MaxOperations, sobject.MaxOperations/2) })
	t.Run("keep 64, drop the rest", func(t *testing.T) { timeResetPayloads(t, 64, sobject.MaxOperations) })
}

// timeResetPayloads times a cursor save at a held World whose order
// references n held payloads, dropping drop more, and the longest rootMtx
// wait meanwhile.
func timeResetPayloads(t *testing.T, n, drop int) {
	// Hold the order's payloads and the ones no operation references.
	ctx := t.Context()
	a, _ := newVolumeAdapter(t, 1<<20, time.Hour)
	staged, endStage, err := block.OpenStage(ctx, a.so.GetBlockStore())
	if err != nil {
		t.Fatal(err)
	}
	named := putPayloads(ctx, t, staged, "named ", n)
	dropped := putPayloads(ctx, t, staged, "dropped ", drop)
	for chunk := range slices.Chunk(slices.Concat(named, dropped), 4096) {
		if err := a.addPayloads(ctx, chunk, false); err != nil {
			t.Fatal(err)
		}
	}
	endStage()
	w := putPayloads(ctx, t, a.pages, "World ", 1)[0]
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: w}}}}
	holdOrder(a, w, named, false)

	// Wait for rootMtx in a loop while the save runs, as a writer would.
	done := make(chan struct{})
	waited := make(chan time.Duration, 1)
	go func() {
		var longest time.Duration
		for {
			select {
			case <-done:
				waited <- longest
				return
			default:
			}
			start := time.Now()
			unlock, err := a.rootMtx.Lock(ctx)
			if err != nil {
				waited <- longest
				return
			}
			longest = max(longest, time.Since(start))
			unlock()
			time.Sleep(50 * time.Microsecond)
		}
	}()
	start := time.Now()
	err = a.resetPayloads(ctx, true)
	total := time.Since(start)
	close(done)
	longest := <-waited
	if err != nil {
		t.Fatal(err)
	}
	if len(a.payloads.roots) != n {
		t.Fatalf("payload set holds %d roots after the save, want %d", len(a.payloads.roots), n)
	}
	t.Logf("save of %d held payloads dropping %d: %v, longest rootMtx wait %v", n+drop, drop, total, longest)
}

// TestTrimReleasesImportedPayloadOnceHeld checks, on a Volume that frees at
// once, that a payload a migration holds under the import root stays held
// until the replay payloads root holds it: a cursor save that drops it from
// the payloads root while the import root holds it leaves it imported, and
// only the trim after the payloads root holds it again releases it there.
func TestTrimReleasesImportedPayloadOnceHeld(t *testing.T) {
	// Another writer stores a World and a payload under a stage and holds
	// both under the import root, and the Adapter reads them.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	store := a.so.GetBlockStore()
	staged, endStage, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	migrated := putPayloads(ctx, t, staged, "imported World ", 1)[0]
	payload := putPayloads(ctx, t, staged, "imported payload ", 1)[0]
	if err := HoldImport(ctx, store, migrated, payload); err != nil {
		t.Fatal(err)
	}
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = a.readHeldRoots(ctx, heldRootNames)
	if err == nil {
		err = a.readRootSets(ctx)
	}
	release()
	if err != nil {
		t.Fatal(err)
	}
	endStage()
	placeholder := putPayloads(ctx, t, a.pages, "placeholder World ", 1)[0]
	a.replay = &spaceReplay{a: a, stage: newReplayStage(a.pages), base: &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: placeholder}}}}
	trim := func() {
		t.Helper()
		plan, err := a.gatherTrim(ctx)
		if err == nil {
			err = runTrimLocked(ctx, a, plan)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	requireImported := func(step string, want bool) {
		t.Helper()
		collect()
		if _, found, err := store.GetBlock(ctx, payload); err != nil || !found {
			t.Fatalf("%s: collection freed the imported payload: %v, %v", step, found, err)
		}
		if a.imported.holds(payload) != want {
			t.Fatalf("%s: import root %v, want it holding the payload %v", step, a.imported.roots, want)
		}
	}

	// A trim before the payloads root holds it keeps it imported.
	trim()
	requireImported("trim before the payloads root holds it", true)

	// A save that drops it from the payloads root keeps it imported, and so
	// does the next trim.
	if err := a.addPayloads(ctx, []*block.BlockRef{payload}, false); err != nil {
		t.Fatal(err)
	}
	holdOrder(a, placeholder, nil, false)
	if err := a.resetPayloads(ctx, false); err != nil {
		t.Fatal(err)
	}
	if a.payloads.holds(payload) {
		t.Fatalf("payload set %v after the save, want the payload dropped", a.payloads.roots)
	}
	requireImported("save that dropped it", true)
	trim()
	requireImported("trim after the save", true)

	// Once the payloads root holds it, the trim releases it there.
	if err := a.addPayloads(ctx, []*block.BlockRef{payload}, false); err != nil {
		t.Fatal(err)
	}
	trim()
	requireImported("trim once the payloads root holds it", false)
	if !a.imported.holds(migrated) {
		t.Fatalf("import root %v, want it still holding the migrated World", a.imported.roots)
	}
}
