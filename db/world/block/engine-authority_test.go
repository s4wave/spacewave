//go:build !js && !wasip1

package world_block

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/coord"
	kvtx_kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// TestEngineAuthorityRunThrough walks the World engine's commit through its
// Authority on a Volume that frees at once: a commit is one Volume
// transaction that moves the World root. A writer that loses a race or its
// lease is superseded and rebases. Another engine follows the head. An
// authority that answers later holds the candidate under a pending root
// across a restart. Collection keeps what the head reaches and frees what it
// does not.
func TestEngineAuthorityRunThrough(t *testing.T) {
	f := newVolumeFixture(t)
	ctx := t.Context()

	// A commit is one Volume transaction, and the World root holds its head.
	t.Run("commit", func(t *testing.T) {
		// Warm the writer's path, then measure one commit.
		w := fixtureWriter(t, f.engine)
		fixtureObject(t, w, "warm", "warm")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		before := f.seq()
		w = fixtureWriter(t, f.engine)
		fixtureObject(t, w, "a", "a-1")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if n := f.seq() - before; n != 1 {
			t.Fatalf("one commit ran %d Volume transactions, want 1", n)
		}

		// The root, the authority and the engine agree on the head.
		root := f.engine.GetRootRef().GetRootRef()
		if !f.worldRoot(t).EqualsRef(root) {
			t.Fatal("the World root does not hold the published head")
		}
		head, err := f.engine.authority.Head(ctx)
		if err != nil || !head.Root.EqualsRef(root) || !head.Durable {
			t.Fatalf("authority head %v %v disagrees with the engine", head, err)
		}
	})

	// A root visible in storage stays hidden from Head until Admit settles.
	t.Run("unsettled root read", func(t *testing.T) {
		// Keep this Authority's old cached head while another one moves storage.
		a := f.authority()
		before, err := a.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		w := fixtureWriter(t, f.engine)
		fixtureObject(t, w, "head-gate", "head-gate")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		root := f.worldRoot(t)

		// Model the interval after SetRoots wrote the root but before it returned.
		a.proposed.Store(root)
		head, err := a.Head(ctx)
		if err != nil || !head.Root.EqualsRef(before.Root) {
			t.Fatalf("unsettled Head = %v, %v; want previous %v", head, err, before)
		}
		a.proposed.Store(nil)
		head, err = a.Head(ctx)
		if err != nil || !head.Root.EqualsRef(root) {
			t.Fatalf("settled Head = %v, %v; want %v", head, err, root)
		}
	})

	// A missing stored root cannot match the absence of a local proposal.
	t.Run("missing root", func(t *testing.T) {
		// Retain a cached head while reading a root name absent from storage.
		a := NewLocalAuthority(f.le, f.base, fixtureRootName+"/missing", nil, coord.Scope{})
		a.observe(world.Head{Root: f.worldRoot(t), Durable: true})
		head, err := a.Head(ctx)
		if err != nil || !head.Root.GetEmpty() {
			t.Fatalf("missing root Head = %v, %v; want empty", head, err)
		}
	})

	// A writer that loses a race to another engine's writer is superseded,
	// stores nothing, and rebases onto the winner's head.
	t.Run("race", func(t *testing.T) {
		// Open a second engine on its own authority without the coordinator,
		// as a writer that does not take the lease.
		other := f.openEngine(t, NewLocalAuthority(f.le, f.base, fixtureRootName, nil, f.engine.authority.(*LocalAuthority).scope))

		// Open a writer here, let the other engine commit first.
		w := fixtureWriter(t, f.engine)
		lost := fixtureObject(t, w, "race", "race-lost")
		ow := fixtureWriter(t, other)
		fixtureObject(t, ow, "race", "race-won")
		if err := ow.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		won := f.worldRoot(t)

		// The writer's swap finds the winner's root.
		if err := w.Commit(ctx); !errors.Is(err, world.ErrSuperseded) {
			t.Fatalf("losing commit returned %v, want ErrSuperseded", err)
		}
		if !f.worldRoot(t).EqualsRef(won) {
			t.Fatal("a superseded commit moved the World root")
		}
		if f.stored(t, lost.GetRootRef()) {
			t.Fatal("a superseded commit stored its blocks")
		}

		// The rebased writer builds on the winner and commits.
		w = fixtureWriter(t, f.engine)
		fixtureHas(t, w, "race", true)
		fixtureObject(t, w, "race", "race-rebased")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if !f.worldRoot(t).EqualsRef(f.engine.GetRootRef().GetRootRef()) {
			t.Fatal("the rebased commit's head is not the World root")
		}

		// A write through world.ExecTransaction that loses the race on its
		// first attempt rebases and lands on its second.
		var attempts int
		err := world.ExecTransaction(ctx, f.engine, true, func(ctx context.Context, ws world.WorldState) error {
			attempts++
			if attempts == 1 {
				ow := fixtureWriter(t, other)
				fixtureObject(t, ow, "race-exec-other", "race-exec-other")
				if err := ow.Commit(ctx); err != nil {
					return err
				}
			}
			obj, err := ws.CreateObject(ctx, "race-exec", nil)
			world.ReleaseObjectState(obj)
			return err
		})
		if err != nil || attempts != 2 {
			t.Fatalf("ExecTransaction = %v after %d attempts, want success after 2", err, attempts)
		}
		r := fixtureWriter(t, f.engine)
		fixtureHas(t, r, "race-exec", true)
		fixtureHas(t, r, "race-exec-other", true)
		r.Discard()
	})

	// A writer whose lease is lost mid-commit, while another engine takes the
	// lease and commits, is superseded by the swap's Previous.
	t.Run("lost lease", func(t *testing.T) {
		// Open a second engine sharing the coordinator, as another process.
		other := f.openEngine(t, f.authority())

		// Open a writer here and lose its lease.
		w := fixtureWriter(t, f.engine)
		fixtureObject(t, w, "lease", "lease-lost")
		f.coordinator.lose(t)

		// The other engine takes the lease and commits.
		ow := fixtureWriter(t, other)
		fixtureObject(t, ow, "lease", "lease-won")
		if err := ow.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		// The writer's commit is superseded, and the head and root agree.
		if err := w.Commit(ctx); !errors.Is(err, world.ErrSuperseded) {
			t.Fatalf("commit after a lost lease returned %v, want ErrSuperseded", err)
		}
		w = fixtureWriter(t, f.engine)
		if !w.baseHeadRef.GetRootRef().EqualsRef(f.worldRoot(t)) {
			t.Fatal("the next writer does not build on the World root")
		}
		w.Discard()
	})

	// Another engine on the Volume follows each commit through its
	// authority's head watch, without opening a writer.
	t.Run("follow", func(t *testing.T) {
		// Open a follower and commit here.
		follower := f.openEngine(t, f.authority())
		w := fixtureWriter(t, f.engine)
		fixtureObject(t, w, "follow", "follow-1")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		// The follower reaches the commit's seqno at its root.
		seqno, err := f.engine.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := follower.WaitSeqno(waitCtx, seqno); err != nil {
			t.Fatal(err)
		}
		if !follower.GetRootRef().EqualsRef(f.engine.GetRootRef()) {
			t.Fatal("the follower's head differs from the writer's")
		}

		// A settings change moves the root and adds no change log
		// entry, so the head keeps its seqno. The follower installs the
		// head anyway.
		if err := f.engine.SetChangelogDisabled(ctx, true); err != nil {
			t.Fatal(err)
		}
		after, err := f.engine.GetSeqno(ctx)
		if err != nil || after != seqno {
			t.Fatalf("settings commit seqno %d, %v; want the unchanged %d", after, err, seqno)
		}
		// The writer may still be installing a head at the unchanged seqno.
		// Target the durable root independently of either engine's head watch.
		want := f.worldRoot(t)
		for !follower.GetRootRef().GetRootRef().EqualsRef(want) {
			changed := follower.headSignal.Load().changed
			if follower.GetRootRef().GetRootRef().EqualsRef(want) {
				break
			}
			select {
			case <-changed:
			case <-waitCtx.Done():
				t.Fatal("the follower missed a head at an unchanged seqno")
			}
		}
	})

	// An authority that answers later holds the candidate's blocks under a
	// pending root until the head is durable, and across a restart.
	t.Run("pending", func(t *testing.T) {
		// Open an engine on an authority that answers later.
		pending := newPendingAuthority(f.authority())
		engine := f.openEngine(t, pending)
		before := engine.GetRootRef()

		// Commit. The candidate is admitted and waits under its pending
		// root.
		w := fixtureWriter(t, engine)
		payload := fixtureObject(t, w, "pending", "pending-1")
		done := make(chan error, 1)
		go func() { done <- w.Commit(ctx) }()
		adm := pending.waitAdmitted(t)
		pendingRoot, err := f.store.GetRoot(ctx, pendingRootName(adm.candidate.Seqno))
		if err != nil || !pendingRoot.EqualsRef(adm.candidate.Root) {
			t.Fatalf("pending root %v %v does not hold the candidate", pendingRoot, err)
		}

		// Readers keep the durable head, and collection keeps the candidate.
		if !engine.GetRootRef().EqualsRef(before) || !f.worldRoot(t).EqualsRef(before.GetRootRef()) {
			t.Fatal("an undurable candidate became the head")
		}
		f.collect(t)
		if !f.stored(t, payload.GetRootRef()) {
			t.Fatal("collection freed a pending candidate's block")
		}

		// The head becomes durable in one swap that releases the pending root.
		pending.durable(t)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !f.worldRoot(t).EqualsRef(engine.GetRootRef().GetRootRef()) {
			t.Fatal("the durable head is not the World root")
		}
		if ref, _ := f.store.GetRoot(ctx, pendingRootName(adm.candidate.Seqno)); ref != nil {
			t.Fatal("the durable head kept its pending root")
		}

		// A candidate the authority made durable is a success even when the
		// report of its record is lost: the engine reconciles with the head.
		w = fixtureWriter(t, engine)
		fixtureObject(t, w, "pending-lost-report", "pending-lost-report")
		go func() { done <- w.Commit(ctx) }()
		pending.durableLost(t, errors.New("record report lost"))
		if err := <-done; err != nil {
			t.Fatalf("a durable commit whose report was lost returned %v", err)
		}
		if !f.worldRoot(t).EqualsRef(engine.GetRootRef().GetRootRef()) {
			t.Fatal("the reconciled head is not the published head")
		}

		// A candidate whose authority stops before it is durable keeps its
		// pending root across the restart, and the restarted engine opens
		// at the durable head.
		w = fixtureWriter(t, engine)
		stranded := fixtureObject(t, w, "pending", "pending-stranded")
		go func() { done <- w.Commit(ctx) }()
		adm = pending.fail(t, errors.New("authority stopped"))
		if err := <-done; !world.IsSuperseded(err) {
			t.Fatalf("a commit whose authority stopped returned %v, want superseded", err)
		}
		durable := f.worldRoot(t)
		if err := engine.Close(); err != nil {
			t.Fatal(err)
		}
		restarted := f.openEngine(t, newPendingAuthority(f.authority()))
		if !restarted.GetRootRef().GetRootRef().EqualsRef(durable) {
			t.Fatal("the restarted engine is not at the durable head")
		}
		f.collect(t)
		if !f.stored(t, stranded.GetRootRef()) {
			t.Fatal("collection freed a block a pending root holds")
		}

		// Releasing the stranded pending root frees its candidate.
		name := pendingRootName(adm.candidate.Seqno)
		if err := f.store.SetRoots(ctx, nil, []block.NamedRoot{{Name: name, Previous: adm.candidate.Root}}); err != nil {
			t.Fatal(err)
		}
		f.collect(t)
		if f.stored(t, stranded.GetRootRef()) {
			t.Fatal("a released pending candidate's block survived collection")
		}
	})

	// A durable candidate whose report is lost, and whose head read then
	// fails with a supersession, has an unknown outcome: the commit reports
	// world.ErrDurabilityUnknown, never a supersession, so ExecTransaction
	// runs the write once and never writes it twice.
	t.Run("head read lost", func(t *testing.T) {
		// Open an engine on an authority whose root reads can fail. The store
		// is wrapped before open, since the engine's head watch reads it.
		local := f.authority()
		store := &rootFailStore{StoreOps: local.store}
		local.store = store
		pending := newPendingAuthority(local)
		engine := f.openEngine(t, pending)

		// Write through ExecTransaction, which replays a superseded write.
		var runs atomic.Int32
		done := make(chan error, 1)
		go func() {
			done <- world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
				if runs.Add(1) > 1 {
					return errors.New("the write ran twice")
				}
				obj, err := ws.CreateObject(ctx, "head-read-lost", nil)
				world.ReleaseObjectState(obj)
				return err
			})
		}()

		// Accept the candidate, fail the head read, then make the candidate
		// durable and lose the report.
		pending.waitAdmitted(t)
		store.failRoot(errors.Join(errors.New("head read lost the lease"), world.ErrSuperseded))
		pending.durableLost(t, errors.New("record report lost"))
		err := <-done
		if !errors.Is(err, world.ErrDurabilityUnknown) || world.IsSuperseded(err) || runs.Load() != 1 {
			t.Fatalf("ExecTransaction = %v after %d runs, want durability unknown after 1", err, runs.Load())
		}
		store.failRoot(nil)
	})

	// An undecided admission outlives the request and its durability wait.
	t.Run("durability deadline before decision", func(t *testing.T) {
		// Use a private Volume so pending roots cannot leak between cases.
		f := newVolumeFixture(t)
		ctx := t.Context()

		// Hold an admitted operation before the queue can decide it.
		t.Setenv("SPACEWAVE_WORLD_DURABILITY_TIMEOUT", "250ms")
		head, err := f.engine.authority.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pipe := newPipeAuthority(f.store, head)
		engine := f.openEngine(t, pipe)
		before := engine.GetRootRef()

		// Cancel the request only after the authority owns the admission.
		request, cancel := context.WithCancel(ctx)
		defer cancel()
		var runs atomic.Int32
		started := time.Now()
		done := make(chan error, 1)
		go func() {
			done <- world.ExecTransaction(request, engine, true, func(ctx context.Context, ws world.WorldState) error {
				if runs.Add(1) > 1 {
					return errors.New("the write ran twice")
				}
				obj, err := ws.CreateObject(ctx, "deadline-late", nil)
				world.ReleaseObjectState(obj)
				return err
			})
		}()
		adm := pipe.waitAdmitted(t, 1)
		cancel()

		// The server bound, not the canceled request, ends the wait. The
		// waiter cannot remove the queued operation or expose it to readers.
		select {
		case err := <-done:
			if !errors.Is(err, world.ErrDurabilityUnknown) || world.IsSuperseded(err) || runs.Load() != 1 {
				t.Fatalf("ExecTransaction = %v after %d runs, want durability unknown after 1", err, runs.Load())
			}
			if time.Since(started) < 250*time.Millisecond {
				t.Fatal("the request cancellation ended the durability wait")
			}
			var named *world.DurabilityUnknownError
			if !errors.As(err, &named) || !bytes.Equal(named.OpHash, adm.opHash) || !errors.Is(err, errDurabilityDeadline) {
				t.Fatalf("ExecTransaction = %v, want the deadline naming operation %q", err, adm.opHash)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("post-admission commit still waiting after its 250ms durability budget")
		}
		if adm.releases.Load() != 0 || !engine.GetRootRef().EqualsRef(before) {
			t.Fatal("the unconfirmed admission was released or published")
		}

		// The authority completes the same admission after the client returns.
		c := adm.candidate
		if err := f.store.SetRoots(ctx, nil, []block.NamedRoot{
			{Name: fixtureRootName, Ref: c.Root, Previous: c.Base},
			{Name: pendingRootName(c.Seqno), Previous: c.Root},
		}); err != nil {
			t.Fatal(err)
		}
		pipe.decide(t, 1, nil, 0)
		r, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Discard()
		fixtureHas(t, r, "deadline-late", true)
		if runs.Load() != 1 || !f.worldRoot(t).EqualsRef(c.Root) {
			t.Fatal("the original admission did not become durable exactly once")
		}
	})

	// A later head read racing expiry cannot answer for an accepted write.
	t.Run("durability deadline during reconciliation", func(t *testing.T) {
		// Use a private Volume so pending roots cannot leak between cases.
		f := newVolumeFixture(t)
		ctx := t.Context()

		// Once reconciliation starts, report a later sequence at an unrelated
		// root as soon as the wait ends, even though its context is canceled.
		t.Setenv("SPACEWAVE_WORLD_DURABILITY_TIMEOUT", "500ms")
		guard, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		inspect := make(chan struct{})
		reading := make(chan struct{}, 1)
		local := f.authority()
		unrelated := f.worldRoot(t)
		pending := newPendingAuthority(local)
		pending.readHead = func(wait context.Context) (world.Head, error) {
			// Let engine initialization read the actual head.
			select {
			case <-inspect:
			default:
				return local.Head(wait)
			}

			// Make a successful head read ready at the cancellation edge.
			reading <- struct{}{}
			select {
			case <-wait.Done():
			case <-guard.Done():
			}
			return world.Head{Root: unrelated, Seqno: ^uint64(0), Durable: true}, nil
		}
		engine := f.openEngine(t, pending)
		before := engine.GetRootRef()

		// Lose the durability report while the server budget is still live.
		entered := pending.entered
		var runs atomic.Int32
		done := make(chan error, 1)
		go func() {
			done <- world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
				if runs.Add(1) > 1 {
					return errors.New("the write ran twice")
				}
				obj, err := ws.CreateObject(ctx, "deadline-reconcile", nil)
				world.ReleaseObjectState(obj)
				return err
			})
		}()
		select {
		case <-entered:
		case err := <-done:
			t.Fatalf("commit ended before admission: %v", err)
		case <-guard.Done():
			t.Fatal("the authority did not admit the candidate")
		}
		close(inspect)
		pending.fail(t, errors.New("durability report was lost"))
		select {
		case <-reading:
		case <-guard.Done():
			t.Fatal("the authority was never asked to reconcile the lost report")
		}

		// The advanced head is not proof of application, and the live
		// request must not replay a write that may have become durable.
		err := <-done
		if !errors.Is(err, world.ErrDurabilityUnknown) || world.IsSuperseded(err) || runs.Load() != 1 {
			t.Fatalf("ExecTransaction = %v after %d runs, want durability unknown after 1", err, runs.Load())
		}
		if !engine.GetRootRef().EqualsRef(before) {
			t.Fatal("reconciliation published an unrelated head")
		}
	})

	// An authority that pipelines lets a writer begin on the previous
	// writer's admitted candidate before it is durable: the later commit's
	// Admit returns while the earlier one waits, readers see each head only
	// once it is decided, and a head the authority rebased is published in
	// the candidate's place.
	t.Run("pipelined", func(t *testing.T) {
		// Open an engine on a pipelining authority at the World root.
		head, err := f.engine.authority.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pipe := newPipeAuthority(f.store, head)
		engine := f.openEngine(t, pipe)
		published := func(key string, want bool) {
			t.Helper()
			r, err := engine.NewTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Discard()
			fixtureHas(t, r, key, want)
		}

		// The first writer's commit waits for its decision.
		w1 := fixtureWriter(t, engine)
		fixtureObject(t, w1, "pipe-1", "pipe-1")
		done1 := make(chan error, 1)
		go func() { done1 <- w1.Commit(ctx) }()
		pipe.waitAdmitted(t, 1)

		// The second writer begins on the first candidate, and its Admit
		// returns while the first is not durable.
		w2 := fixtureWriter(t, engine)
		fixtureHas(t, w2, "pipe-1", true)
		fixtureObject(t, w2, "pipe-2", "pipe-2")
		done2 := make(chan error, 1)
		go func() { done2 <- w2.Commit(ctx) }()
		pipe.waitAdmitted(t, 2)
		published("pipe-1", false)

		// Each commit returns once decided, with its head published.
		pipe.decide(t, 1, nil, 0)
		if err := <-done1; err != nil {
			t.Fatal(err)
		}
		published("pipe-1", true)
		published("pipe-2", false)
		pipe.decide(t, 2, nil, 0)
		if err := <-done2; err != nil {
			t.Fatal(err)
		}
		published("pipe-2", true)

		// A pipelined commit the authority rebases onto another writer's
		// change publishes the rebased head.
		w3 := fixtureWriter(t, engine)
		fixtureObject(t, w3, "pipe-3", "pipe-3")
		done3 := make(chan error, 1)
		var committed3 *bucket.ObjectRef
		go func() {
			var err error
			committed3, err = w3.CommitBlockTransaction(ctx)
			done3 <- err
		}()
		adm3 := pipe.waitAdmitted(t, 3)
		root := f.base.Clone()
		defer root.Release()
		root.SetRootRef(adm3.candidate.Root)
		other, err := NewEngine(ctx, f.le, root, world_mock.LookupMockOp, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		ow := fixtureWriter(t, other)
		fixtureObject(t, ow, "pipe-rebase", "pipe-rebase")
		rebased, err := ow.CommitBlockTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seqno, err := other.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		pipe.decide(t, 3, rebased.GetRootRef(), seqno)
		if err := <-done3; err != nil {
			t.Fatal(err)
		}
		if !committed3.GetRootRef().EqualsRef(rebased.GetRootRef()) || !engine.GetRootRef().GetRootRef().EqualsRef(rebased.GetRootRef()) {
			t.Fatal("the rebased head was not published as the commit's head")
		}
		published("pipe-3", true)
		published("pipe-rebase", true)

		// A head the authority reports while a local writer holds its turn
		// reaches readers at once, and the writer still commits.
		w4 := fixtureWriter(t, engine)
		fixtureObject(t, w4, "pipe-4", "pipe-4")
		root.SetRootRef(engine.GetRootRef().GetRootRef())
		other, err = NewEngine(ctx, f.le, root, world_mock.LookupMockOp, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		ow = fixtureWriter(t, other)
		fixtureObject(t, ow, "pipe-remote", "pipe-remote")
		remote, err := ow.CommitBlockTransaction(ctx)
		if err == nil {
			seqno, err = other.GetSeqno(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		pipe.report(remote.GetRootRef(), seqno)
		published("pipe-remote", true)
		done4 := make(chan error, 1)
		go func() { done4 <- w4.Commit(ctx) }()
		pipe.decide(t, 4, nil, 0)
		if err := <-done4; err != nil {
			t.Fatal(err)
		}
		published("pipe-4", true)
	})

	// A commit that publishes its own head while the watch decodes a later
	// report does not end that report: the watch reports each head once, so
	// the engine must still reach the reported head.
	t.Run("commit ahead of a stalled watch", func(t *testing.T) {
		// Admit a write and leave it undecided, on a fixture of its own so
		// its pending roots meet no earlier pipeline's.
		f := newVolumeFixture(t)
		head, err := f.engine.authority.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pipe := newPipeAuthority(f.store, head)
		engine := f.openEngine(t, pipe)
		w := fixtureWriter(t, engine)
		fixtureObject(t, w, "stall-commit", "stall-commit")
		done := make(chan error, 1)
		go func() { done <- w.Commit(ctx) }()
		adm := pipe.waitAdmitted(t, 1)

		// Another writer's head builds on the admitted candidate.
		root := f.base.Clone()
		defer root.Release()
		root.SetRootRef(adm.candidate.Root)
		other, err := NewEngine(ctx, f.le, root, world_mock.LookupMockOp, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		ow := fixtureWriter(t, other)
		fixtureObject(t, ow, "stall-later", "stall-later")
		later, err := ow.CommitBlockTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		laterSeqno, err := other.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}

		// Stall the watch after it decodes the later head.
		decoded, resume := make(chan struct{}), make(chan struct{})
		hook := func(h world.Head) {
			if h.Root.EqualsRef(later.GetRootRef()) {
				close(decoded)
				<-resume
			}
		}
		engine.followHeadDecodedHook.Store(&hook)
		defer engine.followHeadDecodedHook.Store(nil)
		reported := make(chan struct{})
		go func() {
			defer close(reported)
			pipe.report(later.GetRootRef(), laterSeqno)
		}()
		<-decoded

		// Accept the write without a report: its commit publishes its own,
		// older head while the watch waits.
		adm.resolve(world.Head{Root: adm.candidate.Root, Seqno: adm.candidate.Seqno, Durable: true}, world.Accepted)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !engine.GetRootRef().GetRootRef().EqualsRef(adm.candidate.Root) {
			t.Fatal("the accepted commit did not publish its head")
		}

		// The watch resumes and installs the later head.
		close(resume)
		<-reported
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := engine.WaitSeqno(waitCtx, laterSeqno); err != nil {
			t.Fatalf("engine stayed behind the reported head: %v", err)
		}
		if !engine.GetRootRef().GetRootRef().EqualsRef(later.GetRootRef()) {
			t.Fatal("the engine did not publish the reported head")
		}
	})

	// A superseded commit returns only after the engine publishes the head
	// that refused it, even when the Authority decides before its watch
	// reports that head, so the writer's rerun builds on the winner.
	t.Run("superseded behind a stalled watch", func(t *testing.T) {
		// Admit a write and leave it undecided.
		f := newVolumeFixture(t)
		head, err := f.engine.authority.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pipe := newPipeAuthority(f.store, head)
		engine := f.openEngine(t, pipe)
		w := fixtureWriter(t, engine)
		fixtureObject(t, w, "superseded-key", "superseded-lost")
		done := make(chan error, 1)
		go func() { done <- w.Commit(ctx) }()
		pipe.waitAdmitted(t, 1)

		// Another writer's head on the same base wins.
		root := f.base.Clone()
		defer root.Release()
		root.SetRootRef(head.Root)
		other, err := NewEngine(ctx, f.le, root, world_mock.LookupMockOp, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		ow := fixtureWriter(t, other)
		fixtureObject(t, ow, "superseded-key", "superseded-won")
		won, err := ow.CommitBlockTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wonSeqno, err := other.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}

		// Stall the watch on the winner's head, then refuse the write
		// against it.
		decoded, resume := make(chan struct{}), make(chan struct{})
		hook := func(h world.Head) {
			if h.Root.EqualsRef(won.GetRootRef()) {
				close(decoded)
				<-resume
			}
		}
		engine.followHeadDecodedHook.Store(&hook)
		defer engine.followHeadDecodedHook.Store(nil)
		reported := make(chan struct{})
		go func() {
			defer close(reported)
			pipe.report(won.GetRootRef(), wonSeqno)
		}()
		<-decoded
		pipe.refuse(t, 1)

		// The commit waits for the stalled watch instead of returning on
		// the old base.
		select {
		case err := <-done:
			close(resume)
			t.Fatalf("superseded commit returned %v before the engine published the winner", err)
		case <-time.After(50 * time.Millisecond):
		}
		close(resume)
		<-reported
		if err := <-done; !world.IsSuperseded(err) {
			t.Fatalf("losing commit returned %v, want superseded", err)
		}
		if !engine.GetRootRef().GetRootRef().EqualsRef(won.GetRootRef()) {
			t.Fatal("superseded commit returned before the engine reached the winner")
		}
	})

	// A write that changes nothing on a provisional head reports success only
	// once that head itself is accepted, without another attempt, and reruns
	// when it is refused or accepted only after a rebase. The rollback switch
	// restores legacy success at once.
	t.Run("provisional no-op", func(t *testing.T) {
		for _, mode := range []string{"refused", "accepted", "rebased", "off"} {
			t.Run(mode, func(t *testing.T) {
				// Seed a durable graph edge before opening the pipelined engine.
				if mode == "off" {
					t.Setenv(ProvisionalNoopGuardEnv, "off")
				}
				q := world.NewGraphQuadWithKeys("provisional-source-"+mode, "<next>", "provisional-target-"+mode, "")
				q2 := world.NewGraphQuadWithKeys("provisional-source-"+mode, "<other>", "provisional-target-"+mode, "")
				seed := fixtureWriter(t, f.engine)
				fixtureObject(t, seed, "provisional-source-"+mode, "source")
				fixtureObject(t, seed, "provisional-target-"+mode, "target")
				if err := seed.SetGraphQuad(ctx, q); err != nil {
					t.Fatal(err)
				}
				if err := seed.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				head, err := f.engine.authority.Head(ctx)
				if err != nil {
					t.Fatal(err)
				}
				pipe := newPipeAuthority(f.store, head)
				engine := f.openEngine(t, pipe)

				// Admit A's deletion but leave A undecided while B opens.
				a := fixtureWriter(t, engine)
				if err := a.DeleteGraphQuad(ctx, q); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- a.Commit(ctx) }()
				pipe.waitAdmitted(t, 1)

				// B records the same deletion on A's root, where the edge is
				// absent, and deletes q2, which only a rebase could add.
				b, err := newRecordedTx(ctx, fixtureWriter(t, engine))
				if err != nil {
					t.Fatal(err)
				}
				defer b.Discard()
				if err := b.DeleteGraphQuad(ctx, q); err != nil {
					t.Fatal(err)
				}
				if err := b.DeleteGraphQuad(ctx, q2); err != nil {
					t.Fatal(err)
				}
				bDone := make(chan error, 1)
				go func() { bDone <- b.Commit(ctx) }()

				// Only the rollback switch lets B succeed before A is decided.
				if mode == "off" {
					if err := <-bDone; err != nil {
						t.Fatalf("B returned %v with the guard off, want legacy success", err)
					}
					pipe.refuse(t, 1)
					if err := <-done; !world.IsSuperseded(err) {
						t.Fatalf("A returned %v after refusal, want superseded", err)
					}
					return
				}

				// C runs the same deletion through ExecTransaction, and also
				// waits for A's decision instead of spending its attempts.
				cDone := make(chan error, 1)
				go func() {
					cDone <- world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
						return ws.DeleteGraphQuad(ctx, q)
					})
				}()
				select {
				case err := <-bDone:
					t.Fatalf("B returned %v before A was decided, want a wait", err)
				case err := <-cDone:
					t.Fatalf("C returned %v before A was decided, want a wait", err)
				case <-time.After(50 * time.Millisecond):
				}

				// An accepted A proves B's and C's finding: both succeed, and
				// neither admits a candidate of its own.
				if mode == "accepted" {
					pipe.decide(t, 1, nil, 0)
					if err := <-done; err != nil {
						t.Fatalf("A returned %v after acceptance", err)
					}
					if err := <-bDone; err != nil {
						t.Fatalf("B returned %v on an accepted base, want success", err)
					}
					if err := <-cDone; err != nil {
						t.Fatalf("C returned %v on an accepted base, want success", err)
					}
					pipe.mtx.Lock()
					admitted := len(pipe.admitted)
					pipe.mtx.Unlock()
					if admitted != 1 {
						t.Fatalf("admitted %d candidates, want only A's", admitted)
					}
					return
				}

				// An A accepted only after a rebase onto a remote write that
				// added q2 is not the root B read: B reruns, and C, which
				// reruns on its own, finds its deletion already applied.
				if mode == "rebased" {
					root := f.base.Clone()
					defer root.Release()
					root.SetRootRef(head.Root)
					other, err := NewEngine(ctx, f.le, root, world_mock.LookupMockOp, nil, false)
					if err != nil {
						t.Fatal(err)
					}
					ow := fixtureWriter(t, other)
					if err := ow.SetGraphQuad(ctx, q2); err != nil {
						t.Fatal(err)
					}
					if err := ow.DeleteGraphQuad(ctx, q); err != nil {
						t.Fatal(err)
					}
					rebased, err := ow.CommitBlockTransaction(ctx)
					if err != nil {
						t.Fatal(err)
					}
					seqno, err := other.GetSeqno(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if err := other.Close(); err != nil {
						t.Fatal(err)
					}
					pipe.decide(t, 1, rebased.GetRootRef(), seqno)
					if err := <-done; err != nil {
						t.Fatalf("A returned %v after a rebased acceptance", err)
					}
					if err := <-bDone; !world.IsSuperseded(err) {
						t.Fatalf("B returned %v on a rebased base, want superseded", err)
					}
					if err := <-cDone; err != nil {
						t.Fatalf("C returned %v on a rebased base, want success", err)
					}
					return
				}

				// Refuse A and verify the edge survived in a fresh read snapshot.
				pipe.refuse(t, 1)
				if err := <-done; !world.IsSuperseded(err) {
					t.Fatalf("A returned %v after refusal, want superseded", err)
				}
				if err := <-bDone; !world.IsSuperseded(err) {
					t.Fatalf("B returned %v although the durable edge remains, want superseded", err)
				}
				r, err := engine.NewTransaction(ctx, false)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Discard()
				edges, err := r.LookupGraphQuads(ctx, q, 1)
				if err != nil || len(edges) != 1 {
					t.Fatalf("durable edge after refusal = %v, %v; want one edge", edges, err)
				}

				// C ran again on the decided head and deleted the edge.
				select {
				case err := <-cDone:
					t.Fatalf("C returned %v before its deletion was admitted", err)
				case <-time.After(100 * time.Millisecond):
				}
				pipe.decide(t, 2, nil, 0)
				if err := <-cDone; err != nil {
					t.Fatalf("C returned %v after A was refused, want its deletion", err)
				}
			})
		}
	})

	// A reader that holds a replaced head past the pin delay has it pinned,
	// and reads it after a collection. One that lets go first leaves no
	// pin.
	t.Run("reader pin", func(t *testing.T) {
		// pinned reports whether the Volume holds a pin of root.
		delay := 20 * time.Millisecond
		engine := f.openEngine(t, f.authority(), WithReaderPinDelay(delay))
		pinned := func(root *block.BlockRef) bool {
			t.Helper()
			var found bool
			err := f.volume.ListRoots(ctx, "pin:", func(r block.NamedRoot) error {
				found = found || r.Ref.EqualsRef(root)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			return found
		}
		commit := func(key string) {
			t.Helper()
			w := fixtureWriter(t, engine)
			fixtureObject(t, w, key, key)
			if err := w.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}

		// Hold a reader on a head across the commit that replaces it.
		commit("pin-held")
		held := engine.GetRootRef().GetRootRef()
		reader, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		commit("pin-after-held")

		// The pin lands after the delay, and the reader survives a collection.
		deadline := time.Now().Add(5 * time.Second)
		for !pinned(held) {
			if time.Now().After(deadline) {
				t.Fatal("a replaced head a reader holds was never pinned")
			}
			time.Sleep(delay)
		}
		f.collect(t)
		fixtureHas(t, reader, "pin-held", true)
		reader.Discard()

		// A reader that lets go before the delay leaves its head unpinned. The
		// pin timer starts inside the commit that replaces the head, so a
		// release less than the delay after that commit began surely precedes
		// it. A loaded host can be slower; only such an attempt is judged.
		for attempt := 0; ; attempt++ {
			short := engine.GetRootRef().GetRootRef()
			reader, err = engine.NewTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			commit("pin-after-short-" + strconv.Itoa(attempt))
			reader.Discard()
			if time.Since(began) >= delay {
				if attempt == 50 {
					t.Fatal("no commit and release finished within the pin delay")
				}
				continue
			}
			time.Sleep(5 * delay)
			if pinned(short) {
				t.Fatal("a head every reader released before the delay was pinned")
			}
			break
		}
	})

	// A close while a long commit sits in Admit leaves the commit its stage,
	// so its early drains survive a collection until its swap lands.
	t.Run("close during commit", func(t *testing.T) {
		// Hold the commit at Admit.
		entered, proceed := make(chan struct{}), make(chan struct{})
		engine := f.openEngine(t, &hookAuthority{
			Authority: f.authority(),
			admit: func(context.Context, world.Candidate) error {
				close(entered)
				<-proceed
				return nil
			},
		})

		// Fill a writer past the buffer, then commit it.
		w := fixtureWriter(t, engine)
		refs := make([]*bucket.ObjectRef, 0, 4200)
		for _, key := range fixtureKeys("close-", 4200) {
			refs = append(refs, fixtureObject(t, w, key, key))
		}
		if !f.stored(t, refs[0].GetRootRef()) {
			t.Fatal("the writer did not drain early")
		}
		done := make(chan error, 1)
		go func() { done <- w.Commit(ctx) }()
		<-entered

		// Close the engine, collect past the grace, then let the commit swap.
		closed := make(chan error, 1)
		go func() { closed <- engine.Close() }()
		time.Sleep(50 * time.Millisecond)
		f.collect(t)
		close(proceed)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if err := <-closed; err != nil {
			t.Fatal(err)
		}

		// The commit's early drains are still stored.
		f.collect(t)
		if !f.stored(t, refs[0].GetRootRef()) {
			t.Fatal("a close released a committing writer's stage before its swap")
		}
	})

	// Collection keeps the committed root and frees the blocks no commit
	// reached: a stray block of a commit, and everything of a discarded
	// writer.
	t.Run("unreached writes", func(t *testing.T) {
		// Commit a writer with a stray payload, and discard another.
		w := fixtureWriter(t, f.engine)
		committed := fixtureObject(t, w, "unreached-committed", "unreached-committed")
		stray := fixturePayload(t, w, "unreached-stray")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		d := fixtureWriter(t, f.engine)
		discarded := fixtureObject(t, d, "unreached-discarded", "unreached-discarded")
		d.Discard()

		// Only the committed payload survives collection.
		f.collect(t)
		for ref, want := range map[*bucket.ObjectRef]bool{committed: true, stray: false, discarded: false} {
			if got := f.stored(t, ref.GetRootRef()); got != want {
				t.Fatalf("payload %s stored=%v, want %v", ref.GetRootRef().MarshalString(), got, want)
			}
		}
	})

	// Rounds of creates, links and deletes leave a graph the collector frees
	// garbage from and the audit finds consistent.
	t.Run("world pass", func(t *testing.T) {
		// Commit rounds that create objects, link them, then delete half.
		var freed uint64
		for round := range 8 {
			w := fixtureWriter(t, f.engine)
			for i := range 16 {
				key := "pass-" + strconv.Itoa(round) + "-" + strconv.Itoa(i)
				fixtureObject(t, w, key, key)
				if i != 0 {
					q := world.NewGraphQuadWithKeys("pass-"+strconv.Itoa(round)+"-0", "<link>", key, "")
					if err := w.SetGraphQuad(ctx, q); err != nil {
						t.Fatal(err)
					}
				}
			}
			if round != 0 {
				for i := range 8 {
					if _, err := w.DeleteObject(ctx, "pass-"+strconv.Itoa(round-1)+"-"+strconv.Itoa(i)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := w.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			freed += f.collect(t).freed
		}

		// The collector freed replaced pages, and the audit finds no live
		// block queued or undercounted.
		if freed == 0 {
			t.Fatal("collection freed no replaced block")
		}
		audit, err := f.volume.Audit(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if audit.LiveQueued != 0 || audit.Undercount != 0 {
			t.Fatalf("audit found live blocks at risk: queued=%d undercount=%d", audit.LiveQueued, audit.Undercount)
		}
	})

	// Discard queues the stage for release in bounded slices. One collector
	// pass can finish its log before the next slice drops its roots. Drive
	// another pass while any discarded payload remains, with a hard bound.
	checkDiscarded := func(refs []*bucket.ObjectRef) {
		t.Helper()
		roots := make([]*block.BlockRef, len(refs))
		for i, ref := range refs {
			roots[i] = ref.GetRootRef()
		}

		// Check the whole stage, independent of its hash order.
		for range 8 {
			f.collect(t)
			found, err := f.store.GetBlockExistsBatch(ctx, roots)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != len(roots) {
				t.Fatalf("got %d existence results for %d roots", len(found), len(roots))
			}
			if !slices.Contains(found, true) {
				return
			}
		}
		t.Fatal("discarded stage still holds payloads after eight collections")
	}

	// A commit too large for the write buffer drains early under its stage,
	// and keeps every drained block across collections that run past the
	// grace period until its swap. An abandoned one frees them.
	t.Run("long commit", func(t *testing.T) {
		// write fills a writer past the buffer's 4096 entries.
		write := func(prefix string) (*EngineTx, []*bucket.ObjectRef) {
			w := fixtureWriter(t, f.engine)
			refs := make([]*bucket.ObjectRef, 0, 4200)
			for _, key := range fixtureKeys(prefix, 4200) {
				refs = append(refs, fixtureObject(t, w, key, key))
			}
			if !f.stored(t, refs[0].GetRootRef()) {
				t.Fatal("the writer did not drain early")
			}
			return w, refs
		}

		// The committed writer keeps every drained block until and after its
		// swap.
		w, refs := write("long-")
		f.collect(t)
		if !f.stored(t, refs[0].GetRootRef()) {
			t.Fatal("collection freed an early drain of an open commit")
		}
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		f.collect(t)
		for _, ref := range []*bucket.ObjectRef{refs[0], refs[len(refs)-1]} {
			if !f.stored(t, ref.GetRootRef()) {
				t.Fatal("collection freed a committed block")
			}
		}

		// The abandoned writer's drained blocks go once it releases them.
		d, abandoned := write("abandoned-")
		f.collect(t)
		if !f.stored(t, abandoned[0].GetRootRef()) {
			t.Fatal("collection freed an early drain of an open writer")
		}
		d.Discard()
		checkDiscarded(abandoned)
	})

	// A rehearsal too large for its buffer drains early under its own
	// stage, which holds the drained blocks across collections until Discard.
	t.Run("long rehearsal", func(t *testing.T) {
		// Fill a rehearsal past the buffer's 4096 entries.
		rtx, err := f.engine.NewRehearsalTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer rtx.Discard()
		var drained []*bucket.ObjectRef
		for _, key := range fixtureKeys("rehearsal-", 4200) {
			drained = append(drained, fixturePayload(t, rtx, key))
		}
		first := drained[0]
		if !f.stored(t, first.GetRootRef()) {
			t.Fatal("the rehearsal did not drain early")
		}

		// The stage keeps the drained blocks until Discard, then they go.
		f.collect(t)
		if !f.stored(t, first.GetRootRef()) {
			t.Fatal("collection freed an early drain of an open rehearsal")
		}
		rtx.Discard()
		checkDiscarded(drained)
	})

	// A World read and a small commit grow at most with the depth of the
	// object tree from 1x to 10x objects, as the Phase 2 path walk says: a
	// commit stays one Volume transaction, and neither scans the World.
	t.Run("scaling", func(t *testing.T) {
		small, large := measureEnginePaths(t, 200), measureEnginePaths(t, 2000)
		for name, s := range small {
			l := large[name]
			t.Logf("%s: %+v over 1x, %+v over 10x", name, s, l)
			if l.Total() > 2*s.Total()+8 || l.WriteTxns > s.WriteTxns {
				t.Errorf("%s over 10x objects cost %+v, over 1x %+v", name, l, s)
			}
		}
	})
}

// measureEnginePaths opens an engine with a local authority over a kvtx
// Volume on a counting store, writes n objects, and returns what a World read
// of one object and a commit of one object cost. A read's blocks the decoded
// block cache serves count as reads, so the cache does not hide work.
func measureEnginePaths(t *testing.T, n int) map[string]kvtx_kvtest.Counts {
	// Open the Volume, the World's cursor and the engine.
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.ErrorLevel)
	cs := kvtx_kvtest.NewCountingStore(store_kvtx_inmem.NewStore())
	vol, err := volume_kvtx.NewVolume(ctx, "test/engine-scaling", store_kvkey.NewDefaultKVKey(), cs, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vol.Close() })
	bkt := volume_controller.NewBucketStore(vol, &bucket.Config{Id: "world", Rev: 1})
	cursor := bucket_lookup.NewCursor(ctx, nil, le, nil, bkt, nil, &bucket.ObjectRef{BucketId: "world"}, &bucket.BucketOpArgs{BucketId: "world"}, nil)
	t.Cleanup(cursor.Release)
	authority := NewLocalAuthority(le, cursor, WorldRootName("scaling"), nil, coord.Scope{})
	engine, err := NewEngine(ctx, le, cursor.Clone(), world_mock.LookupMockOp, authority, false, WithReaderPinDelay(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	// Write the n objects in batches of a hundred.
	for i := 0; i < n; i += 100 {
		w := fixtureWriter(t, engine)
		for j := i; j < min(i+100, n); j++ {
			fixtureObject(t, w, "object "+strconv.Itoa(j), "data "+strconv.Itoa(j))
		}
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Measure each entry point, counting the decoded block cache's hits.
	var hits atomic.Uint64
	block.SetDecodedBlockHitObserver(func(*block.BlockRef) { hits.Add(1) })
	t.Cleanup(func() { block.SetDecodedBlockHitObserver(nil) })
	costs := make(map[string]kvtx_kvtest.Counts)
	measure := func(name string, fn func()) {
		t.Helper()
		before, beforeHits := cs.Counts(), hits.Load()
		fn()
		c := cs.Counts().Sub(before)
		c.Reads += hits.Load() - beforeHits
		costs[name] = c
	}
	measure("read", func() {
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		obj, found, err := tx.GetObject(ctx, "object 7")
		if err != nil || !found {
			t.Fatalf("read object 7: found %v err %v", found, err)
		}
		world.ReleaseObjectState(obj)
	})
	measure("commit", func() {
		w := fixtureWriter(t, engine)
		fixtureObject(t, w, "object 7", "changed")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
	return costs
}

// TestWatchChangesDurableBeforeCommitReturn keeps the committer in WaitDurable
// while the LocalAuthority's head watch delivers the exact touched names.
func TestWatchChangesDurableBeforeCommitReturn(t *testing.T) {
	// Open an engine whose admission cannot return durability to the committer.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := newVolumeFixture(t)
	hold, release := context.WithCancel(ctx)
	defer release()
	waiting := make(chan struct{})
	a := &hookAuthority{Authority: f.authority(), admitted: func(adm world.Admission) world.Admission {
		return &heldDurableAdmission{Admission: adm, waiting: waiting, release: hold.Done()}
	}}
	e := f.openEngine(t, a)
	after := headSeqno(t, ctx, e)

	// Subscribe before committing and capture the first delivered window.
	reports := make(chan *world.ChangeSet, 1)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- e.WatchChanges(ctx, after, nil, func(_ uint64, cs *world.ChangeSet) error {
			reports <- cs
			return errWindowRead
		})
	}()

	// Commit a real object while the Authority reports its durable head.
	w := fixtureWriter(t, e)
	fixtureObject(t, w, "proof/durable", "durable")
	commitDone := make(chan error, 1)
	go func() { commitDone <- w.Commit(ctx) }()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Keep the original 20 ms window open, then require an exact report before
	// releasing the committer. The channel hold makes feed scheduling deterministic.
	timer := time.NewTimer(20 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case err := <-commitDone:
		t.Fatalf("committer escaped durability hold: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case cs := <-reports:
		if cs.Unknown || !slices.Equal(cs.Keys, []string{"proof/durable"}) {
			t.Fatalf("durable head changes = %+v, want exact proof/durable", cs)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := <-watchDone; !errors.Is(err, errWindowRead) {
		t.Fatal(err)
	}

	// Release the receipt and require the committer to finish successfully.
	release()
	if err := <-commitDone; err != nil {
		t.Fatal(err)
	}
}

// TestWatchChangesFailedDurabilityAbandonsSummary refuses evidence from a failed
// write even if an external writer later publishes its exact proposed roots.
func TestWatchChangesFailedDurabilityAbandonsSummary(t *testing.T) {
	// Admit a real write without making it durable.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := newVolumeFixture(t)
	a := newPendingAuthority(f.authority())
	e := f.openEngine(t, a)
	after := headSeqno(t, ctx, e)
	w := fixtureWriter(t, e)
	fixtureObject(t, w, "proof/failed", "failed")
	done := make(chan error, 1)
	go func() { done <- w.Commit(ctx) }()
	adm := a.waitAdmitted(t)

	// Fail durability and require the exact candidate's evidence to stay unusable.
	a.fail(t, world.ErrSuperseded)
	if err := <-done; !errors.Is(err, world.ErrSuperseded) {
		t.Fatalf("failed durability returned %v, want ErrSuperseded", err)
	}
	c := adm.candidate
	if summary := e.pendingSummary(c.Base, c.Root); summary != nil {
		t.Fatal("failed durability confirmed its change evidence")
	}

	// Publish the same root externally without confirming the failed admission.
	if err := a.store.SetRoots(ctx, nil, []block.NamedRoot{{Name: a.name, Ref: c.Root, Previous: c.Base}}); err != nil {
		t.Fatal(err)
	}
	a.observe(world.Head{Root: c.Root, Seqno: c.Seqno, Durable: true})
	_, cs := readChangeWindow(t, ctx, e, after)
	if !cs.Unknown || cs.Cause != world.UnknownNoSummary || len(cs.Keys) != 0 {
		t.Fatalf("failed candidate's evidence was reused: %+v", cs)
	}
}

// TestStagedCommitSinglePhysicalCommitAndOverflow verifies that small staged
// object builds through StageWorldState pay zero PinBucketRoot and zero
// PutBlockBatch commits before SetRoots (1 physical s4db commit total),
// abandoned stages pay zero commits and sweep cleanly on the next commit, and
// builds exceeding defaultKeepStagedMaxBytes spill to the inner Volume stage.
func TestStagedCommitSinglePhysicalCommitAndOverflow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	f := newVolumeFixture(t)
	a := f.authority()
	e := f.openEngine(t, a)
	db := volume_s4db.GetDB(f.tb.Volume)

	// 1. Small staged write + World commit: exactly 1 physical s4db commit.
	seqBefore := db.Seq()
	stage, err := e.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := db.Seq() - seqBefore; got != 0 {
		t.Fatalf("StageWorldState open did %d s4db commits, want 0", got)
	}
	smallRef := fixturePayload(t, stage, string(bytes.Repeat([]byte("a"), 1024)))
	if got := db.Seq() - seqBefore; got != 0 {
		stage.Release()
		t.Fatalf("small staged put did %d s4db commits before SetRoots, want 0", got)
	}
	w := fixtureWriter(t, e)
	obj, err := w.CreateObject(ctx, "staged/small", smallRef)
	world.ReleaseObjectState(obj)
	if err != nil {
		w.Discard()
		stage.Release()
		t.Fatal(err)
	}
	if err := w.Commit(ctx); err != nil {
		stage.Release()
		t.Fatal(err)
	}
	stage.Release()
	if got := db.Seq() - seqBefore; got != 1 {
		t.Fatalf("small staged build + World commit did %d s4db commits, want 1", got)
	}
	if _, ok, err := f.store.GetBlock(ctx, smallRef.GetRootRef()); err != nil || !ok {
		t.Fatalf("committed small staged block not durable in raw store: ok=%v err=%v", ok, err)
	}

	// 2. Abandoned stage: 0 s4db commits and swept on the next World commit.
	seqAbandoned := db.Seq()
	abandoned, err := e.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = fixturePayload(t, abandoned, string(bytes.Repeat([]byte("b"), 2048)))
	// A write through a cursor opened before Release must fail with ErrStageReleased.
	staleCur, err := abandoned.BuildStorageCursor(ctx)
	if err != nil {
		abandoned.Release()
		t.Fatal(err)
	}
	defer staleCur.Release()
	abandoned.Release()
	if got := db.Seq() - seqAbandoned; got != 0 {
		t.Fatalf("abandoned stage did %d s4db commits, want 0", got)
	}
	if _, _, err := staleCur.GetBlockStore().PutBlock(ctx, []byte("after-release"), &block.PutOpts{RefsKnown: true}); !errors.Is(err, block.ErrStageReleased) {
		t.Fatalf("put through released keeping stage returned %v, want ErrStageReleased", err)
	}
	w2 := fixtureWriter(t, e)
	fixtureObject(t, w2, "staged/after-abandon", "ok")
	if err := w2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if kept := a.PendingStore().KeptBytes(); kept != 0 {
		t.Fatalf("PendingStore retained %d bytes after abandoned stage + next commit, want 0", kept)
	}

	// 3. Large staged write (> defaultKeepStagedMaxBytes): spills to Volume stage.
	seqLarge := db.Seq()
	largeStage, err := e.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer largeStage.Release()
	largeCur, err := largeStage.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer largeCur.Release()
	largeStore := world.NewWorldStorageFromCursor(largeCur)
	largeRef := fixturePayload(t, largeStore, string(bytes.Repeat([]byte("c"), defaultKeepStagedMaxBytes+4096)))
	if got := db.Seq() - seqLarge; got == 0 {
		t.Fatal("large staged write did not spill to the inner Volume stage")
	}
	// A put after the spill spills too, so the build's top never stays in
	// memory over spilled children the stage would hold until release.
	seqSpilled := db.Seq()
	_ = fixturePayload(t, largeStore, "small after spill")
	if got := db.Seq() - seqSpilled; got == 0 {
		t.Fatal("small put after the spill stayed in memory")
	}
	w3 := fixtureWriter(t, e)
	obj3, err := w3.CreateObject(ctx, "staged/large", largeRef)
	world.ReleaseObjectState(obj3)
	if err != nil {
		w3.Discard()
		t.Fatal(err)
	}
	if err := w3.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.store.GetBlock(ctx, largeRef.GetRootRef()); err != nil || !ok {
		t.Fatalf("committed large staged block not durable in raw store: ok=%v err=%v", ok, err)
	}
}
