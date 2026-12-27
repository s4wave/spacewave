package space_world

import (
	"bytes"
	"context"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// headTable owns bcast-guarded head publication, watches, reader and engine
// generations, and ownership caching for an Adapter.
//
// Invariants:
//   - headTable never acquires rootMtx or turnMtx.
//   - A head becomes reportable only after its retained roots are held.
type headTable struct {
	// bcast guards fields below and Adapter coordination waiters.
	bcast broadcast.Broadcast
	// head is the installed head.
	head world.Head
	// headState is the World state of head.
	headState *InnerState
	// reportable is the installed head whose retained roots are held, which
	// the head watches report. Its seqno only grows, except when Install
	// adopts a checkpoint whose World disagrees with the replay suffix it
	// replaces, which can lower the head's seqno.
	reportable world.Head
	// turnBase is the base of the open writer turn, held live from Begin
	// until the turn's Release, or the zero Head.
	turnBase world.Head
	// watches are the WatchHead registrations.
	watches []*headWatch
	// accepted holds each accepted admission from its decision until its
	// Release, so the head it names stays live while its committer publishes
	// it. An admission whose committer abandoned the wait is not held.
	accepted map[*spaceAdmission]struct{}
	// engine serves from publication until retirement.
	engine *Engine
	// worldGen counts World replacements: published heads that replaced the
	// World below the last published head, or changed its transforms.
	// installHead counts one in the critical section that publishes the head,
	// so serve reads a head and the count of the World it belongs to together.
	// engineGen is the count engine was built at. The serving loop replaces an
	// engine whose count is behind.
	worldGen, engineGen uint64
	// replacing records a checkpoint install that left the replay head below
	// the published head, until installHead publishes the replay head and
	// counts the replacement. It covers a head that replay raises again
	// before installHead runs, such as while an operation is missing.
	replacing bool
	// readers keeps engine snapshots live through retirement until engine close.
	readers worldReaders
	// holders counts the AcquireEngine holds on engine.
	holders int
	// ownership caches ownershipHead, guarded by bcast.
	ownership     *sobject.SOOwnership
	ownershipHead []byte
}

// headInstall is what publishing a replay head does to the serving engine.
type headInstall int

const (
	// headInstallUnchanged leaves the published head, its World and its engine.
	headInstallUnchanged headInstall = iota
	// headInstallNewWorld publishes a new World the engine still serves.
	headInstallNewWorld
	// headInstallNewEngine publishes a World the engine must reopen at.
	headInstallNewEngine
)

// headInstallOf classifies publishing state at seqno over the published head
// and its installed World. An engine reads and writes under the transforms it
// opened with, so other transforms than the installed World's take a new
// engine, as does a head below the published seqno and a checkpoint install
// that left replay below the published head, which replacing reports.
func headInstallOf(state *InnerState, seqno uint64, published world.Head, installed *InnerState, replacing bool) headInstall {
	// An unchanged World keeps the published head and its engine.
	if state.EqualVT(installed) && published.Seqno == seqno {
		return headInstallUnchanged
	}

	// A head whose transforms or seqno the engine cannot serve reopens it.
	held := installed.GetHeadRef()
	if !held.GetEmpty() && !sameTransforms(held, state.GetHeadRef()) {
		return headInstallNewEngine
	}
	if !published.Root.GetEmpty() && seqno < published.Seqno {
		return headInstallNewEngine
	}
	if replacing {
		return headInstallNewEngine
	}
	return headInstallNewWorld
}

// waitOpened waits for Execute's claim and loaded roots.
func (a *Adapter) waitOpened(ctx context.Context) error {
	select {
	case <-a.opened:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// endAdmissions supersedes unsent writes and reports other undecided writes as
// durability unknown. Adopted writes stay unsettled for the next adapter.
func (a *Adapter) endAdmissions() {
	// Supersede the ones the queue never passed on.
	waiting := a.queue.drain()
	for _, adm := range waiting {
		a.fail(adm, world.ErrSuperseded)
	}

	// Leave the rest unknown.
	var rest []*spaceAdmission
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		rest = slices.DeleteFunc(slices.Clone(a.pending), func(adm *spaceAdmission) bool { return adm.settle != nil })
	})
	for _, adm := range rest {
		a.fail(adm, durabilityUnknown(adm.receipt.OpHash(), errAdapterStopped))
	}
}

// serve initializes an empty World as an owner and publishes its engine after
// replay reaches the opening order or waits for a missing handler.
func (a *Adapter) serve(ctx context.Context) (*Engine, error) {
	// Capture the opening order to prevent serving older World state.
	snap, err := a.so.GetSharedObjectState(ctx)
	if err != nil {
		return nil, err
	}
	target, err := sobject.ReadOrder(ctx, snap)
	if err != nil {
		return nil, err
	}

	// Serve reads at the opening order or a handler wait; writes still gate.
	var queued bool
	for {
		// Settled is replay installed at the opening order with no operation
		// held: a replay wait, such as on a grant that does not open yet or a
		// missing handler, holds an operation that may initialize or fill the
		// World, so the World is not known to be empty until it applies.
		var reached, waiting, settled bool
		var state *InnerState
		var waitCh <-chan struct{}
		a.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			state, waitCh = a.headState, getWaitCh()
			reached = a.reachedLocked(target)
			waiting = a.replayState.GetWaiting() != nil
			settled = a.installed && reached && !waiting
		})
		if !state.GetHeadRef().GetEmpty() && (reached || waiting) {
			break
		}

		// Initialize a World that replay of the opening order left empty.
		if settled && !queued {
			init, err := a.initOp(ctx)
			if err != nil {
				return nil, err
			}
			if init != nil {
				// Bypasses the write gate, as enqueue says.
				if _, err := a.enqueueOp(init); err != nil {
					return nil, err
				}
			}
			queued = true
		}
		select {
		case <-ctx.Done():
			return nil, context.Canceled
		case <-waitCh:
		}
	}

	// Build the engine at the installed head, noting the World it serves.
	var state *InnerState
	var gen uint64
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		state, gen = a.headState, a.worldGen
	})

	// Open the engine there and publish it.
	cursor, err := a.newCursor(ctx, a.pages, state.GetHeadRef())
	if err != nil {
		return nil, err
	}
	bengine, err := world_block.NewEngine(ctx, a.le, cursor, a.lookupOp, a, a.opts.Verbose, a.engineOptions()...)
	if err != nil {
		cursor.Release()
		return nil, err
	}
	engine := &Engine{
		Engine:        bengine,
		spaceBackfill: a.backfill,
		a:             a,
		cursor:        cursor,
		keyEpoch:      blockKeyEpoch(state.GetHeadRef().GetTransformConf(), a.blockKeys.spaceID),
	}
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.engine, a.readers, a.engineGen = engine, engine, gen
		broadcast()
	})
	return engine, nil
}

// engineOptions returns the options of the engine serve opens. A seeded
// World's first change starts from the root replay writes before it, so a
// local candidate on the empty World is the World every replica replays.
func (a *Adapter) engineOptions() []world_block.EngineOption {
	opts := []world_block.EngineOption{
		world_block.WithRecordedOperations(),
		world_block.WithEmptyRoot(SpaceInitWorldOp().NewRoot()),
	}
	if a.forkWrites {
		opts = append(opts, world_block.WithForkedWrites(world_block.GetForkedWriteStats(a.so.GetSharedObjectID())))
	}
	if a.opts.ReaderPinDelay != nil {
		opts = append(opts, world_block.WithReaderPinDelay(*a.opts.ReaderPinDelay))
	}
	return opts
}

// reachedLocked reports whether the installed head is at or past target's
// order. The caller holds bcast.
func (a *Adapter) reachedLocked(target *sobject.OrderEvent) bool {
	return a.headHeight > target.Checkpoint.GetHeight() ||
		(a.headHeight == target.Checkpoint.GetHeight() && a.headPositions >= len(target.Order))
}

// Head returns the installed head.
func (a *Adapter) Head(context.Context) (world.Head, error) {
	var head world.Head
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		head = a.head
	})
	return head, nil
}

// ownershipOf caches ownership by config head.
func (a *Adapter) ownershipOf(ctx context.Context, snap sobject.SharedObjectStateSnapshot) (*sobject.SOOwnership, error) {
	// Reuse the ownership of an unchanged head.
	cfg, err := snap.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	head := cfg.GetConfigChainHash()
	var own *sobject.SOOwnership
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if len(head) != 0 && bytes.Equal(a.ownershipHead, head) {
			own = a.ownership
		}
	})
	if own != nil {
		return own, nil
	}

	// Derive it and keep it for the head.
	own, err = snap.GetOwnership(ctx)
	if err != nil {
		return nil, err
	}
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.ownership, a.ownershipHead = own, bytes.Clone(head)
	})
	return own, nil
}

// installHead publishes the last replay position, holds its retained roots,
// makes the head reportable, then decides the admissions it proves applied.
// It never waits for a head watch: the engine builds its readers on the
// watch's goroutine.
func (a *Adapter) installHead(ctx context.Context) error {
	// Install the head.
	state, seqno := a.replay.head()
	height, positions := a.replay.height, len(a.replay.positions)
	head := world.Head{Root: state.GetHeadRef().GetRootRef().Clone(), Seqno: seqno, Durable: true}
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Advance the replay position even when refusal leaves the World unchanged.
		moved := a.headHeight != height || a.headPositions != positions
		a.headHeight, a.headPositions = height, positions

		// Count the World replacement and publish the head it belongs to.
		install := headInstallOf(state, seqno, a.head, a.headState, a.replacing)
		if install == headInstallNewEngine {
			a.worldGen++
		}
		a.replacing = false
		if install != headInstallUnchanged {
			a.head, a.headState = head, state
			a.installBlockKeyLocked(state)
			a.writer = a.writerHeadLocked()
		}
		if install != headInstallUnchanged || moved {
			broadcast()
		}
	})

	// Retry retained-root holds until publication succeeds.
	if err := a.holdRetained(ctx, state.GetRetainedRoots()); err != nil {
		return err
	}

	// Make the head reportable and collect candidates with the finished
	// height atomically, so queued cannot miss both this collection and its
	// immediate-acceptance check.
	var placed []*spaceAdmission
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Confirm exact candidate evidence before any watcher can read this head.
		for _, adm := range a.pending {
			if adm.state == admissionPlaced || adm.state == admissionCovered {
				if adm.candidate.ConfirmDurable != nil {
					adm.candidate.ConfirmDurable(head)
				}
				placed = append(placed, adm)
			}
		}
		if !head.Root.EqualsRef(a.reportable.Root) || head.Seqno != a.reportable.Seqno {
			a.reportable = head
			broadcast()
		}
		a.acceptHeight = height
	})
	if len(placed) != 0 {
		a.decide(placed, world.Accepted, "", nil)
	}
	return nil
}
