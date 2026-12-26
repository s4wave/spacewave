package sobject

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// bodyRetryMin and bodyRetryMax bound the wait before a BodyDriver applies
// again after an error. A state change wakes it sooner.
const (
	bodyRetryMin = 250 * time.Millisecond
	bodyRetryMax = 30 * time.Second
)

// errBodyRetry wakes the driver to step again without a state change.
var errBodyRetry = errors.New("body retry")

// bodyPosition is one operation the body applied above its checkpoint.
type bodyPosition struct {
	// hash identifies the operation.
	hash []byte
	// reason is why the body refused it, or empty when it applied.
	reason string
}

// BodyDriver replays the agreed order of a SharedObject's operations into its
// Body. For each state it installs the checkpoint the state holds when the
// checkpoint moved, keeps the operations the body applied that the order
// still places first, and applies the rest in order, on every member alike.
// An error from the body stops the step at that operation, and the next step
// starts there.
//
// The driver serializes every call into the body under mtx, which also
// guards its fields.
type BodyDriver struct {
	// le is the logger.
	le *logrus.Entry
	// so supplies the state and the local peer.
	so SharedObject
	// body receives the order.
	body Body
	// report receives what the health shows when the health changes, or
	// is nil.
	report func(*BodyReport)
	// checkpointer signs this device's checkpoints, or is nil for a device
	// that signs none.
	checkpointer *BodyCheckpointer
	// wake asks Execute to step again without a state change.
	wake chan error

	// mtx serializes the body's calls and guards the fields below.
	mtx sync.Mutex
	// installed is the checkpoint the body holds, or nil before the first
	// Install.
	installed *SOCheckpointInner
	// set holds the operations of positions.
	set *SOOperationSet
	// positions are the operations the body applied above installed, in order.
	positions []bodyPosition
	// applied holds the operations above the checkpoint any replay on this
	// device applied, so a refusal of one is a revocation.
	applied map[string]struct{}
	// mismatch is the checkpoint mismatch the last Install found, or nil.
	mismatch *SOCheckpointMismatch
	// replay is where replay stands after the last step.
	replay *SOReplayState
	// backoff is the delay before the next step after a failure or a wait
	// with no wake, zero after a step that reached the end of its order or a
	// wait that wakes.
	backoff time.Duration
	// retryAt is when the driver steps again after the last failure or wait
	// with no wake.
	retryAt time.Time
	// stableSince is when a step first found a stable operation above the
	// installed checkpoint, or zero before one.
	stableSince time.Time
	// checkpointAt is when the last step's checkpoint deadline passes, or zero
	// when that step armed none.
	checkpointAt time.Time
	// shown is the report last sent to report.
	shown *BodyReport
	// storing reports that a checkpoint's store and signature run in the
	// background, so a step signs no other.
	storing bool
	// checkpointBackoff is the delay before signing again after a checkpoint
	// failed to store or adopt, zero after one that did not fail or a newly
	// installed checkpoint.
	checkpointBackoff time.Duration
	// checkpointRetryAt is when the driver signs again after the last
	// checkpoint failure.
	checkpointRetryAt time.Time
}

// NewBodyDriver returns the driver of body on so. report receives what the
// health shows of the replay, and may be nil. checkpointer signs the
// checkpoints this device owes, or is nil for a device that signs none.
func NewBodyDriver(le *logrus.Entry, so SharedObject, body Body, report func(*BodyReport), checkpointer *BodyCheckpointer) *BodyDriver {
	return &BodyDriver{
		le:           le,
		so:           so,
		body:         body,
		report:       report,
		checkpointer: checkpointer,
		applied:      make(map[string]struct{}),
		wake:         make(chan error, 1),
		replay:       replayOpening,
	}
}

// Execute steps the body to each state of so until ctx ends. After an error
// it steps again on the next state, or after a backoff when no state arrives.
func (d *BodyDriver) Execute(ctx context.Context) error {
	// Watch the state.
	ctr, rel, err := d.so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return err
	}
	defer rel()

	// Step again when the body's missing roots change, so the report shows
	// them.
	if w, ok := d.body.(RootWaiter); ok {
		go d.wakeOnRootWaits(ctx, w)
	}

	// Step again when a caller wants a checkpoint at once.
	if c := d.checkpointer; c != nil {
		_, next := c.rushed()
		go d.wakeOnRushes(ctx, c, next)
	}

	// Each step's outcome arms at most one wake: the checkpoint deadline, the
	// body's wait channel or the retry deadline. The next step's outcome stops
	// it first, so a stale timer never steps a later state.
	stopWake := func() {}
	defer func() { stopWake() }()

	// Step each new state, and the held one on a retry.
	var snap SharedObjectStateSnapshot
	for {
		next, err := ctr.WaitValueChange(ctx, snap, d.wake)
		if err != nil && !errors.Is(err, errBodyRetry) {
			return err
		}
		if next != nil {
			snap = next
		}
		if snap == nil {
			continue
		}
		err = d.Step(ctx, snap)
		stopWake()
		stopWake = func() {}
		var wait *BodyWait
		switch {
		case err == nil:
			stopWake = d.wakeAtCheckpoint()
		case ctx.Err() != nil:
			return context.Canceled
		case errors.As(err, &wait) && wait.Wake != nil:
			stopWake = d.wakeOn(ctx, wait.Wake)
		default:
			if wait == nil {
				d.le.WithError(err).Warn("replay stopped before the end of the order")
			}
			stopWake = d.wakeAtRetry()
		}
	}
}

// wakeAtRetry steps the driver again at the deadline setReplay recorded,
// until the returned stop is called.
func (d *BodyDriver) wakeAtRetry() func() {
	// Read the deadline under the lock setReplay holds.
	d.mtx.Lock()
	at := d.retryAt
	d.mtx.Unlock()
	return d.wakeAt(at)
}

// wakeAtCheckpoint steps the driver again when the checkpoint deadline the
// last step armed passes, until the returned stop is called.
func (d *BodyDriver) wakeAtCheckpoint() func() {
	// Read the deadline under the lock checkpoint holds.
	d.mtx.Lock()
	at := d.checkpointAt
	d.mtx.Unlock()
	if at.IsZero() {
		return func() {}
	}
	return d.wakeAt(at)
}

// wakeAt steps the driver again at at, until the returned stop is called.
func (d *BodyDriver) wakeAt(at time.Time) func() {
	timer := time.AfterFunc(time.Until(at), func() {
		select {
		case d.wake <- errBodyRetry:
		default:
		}
	})
	return func() { timer.Stop() }
}

// wakeOn steps the driver again once ch is closed, until the returned stop is
// called.
func (d *BodyDriver) wakeOn(ctx context.Context, ch <-chan struct{}) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-ctx.Done():
		case <-ch:
			select {
			case d.wake <- errBodyRetry:
			default:
			}
		}
	}()
	return cancel
}

// wakeOnRootWaits steps the driver again each time w's roots change, until
// ctx ends.
func (d *BodyDriver) wakeOnRootWaits(ctx context.Context, w RootWaiter) {
	for {
		_, changed := w.RootWaits()
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
		select {
		case d.wake <- errBodyRetry:
		default:
		}
	}
}

// wakeOnRushes steps the driver again at each CheckpointAtOnce call on c, the
// next of which closes next, until ctx ends.
func (d *BodyDriver) wakeOnRushes(ctx context.Context, c *BodyCheckpointer, next <-chan struct{}) {
	for {
		// Wait for a call, and watch for the one after it.
		select {
		case <-ctx.Done():
			return
		case <-next:
		}
		_, next = c.rushed()

		// Wake the driver, unless a wake is waiting already.
		select {
		case d.wake <- errBodyRetry:
		default:
		}
	}
}

// Step brings the body to the order of snap: it has the body hold what snap's
// operations read, installs snap's checkpoint when the checkpoint moved, then
// applies every operation above the checkpoint the body has not applied in
// this order. It returns the first error, with the body at the operations
// before the error. A *BodyWait comes back unwrapped, for Execute to step again
// when the wait ends.
func (d *BodyDriver) Step(ctx context.Context, snap SharedObjectStateSnapshot) error {
	// Hold the body for the step.
	d.mtx.Lock()
	defer d.mtx.Unlock()

	// Read the order, show the opening before the first step applies
	// anything, then step.
	d.checkpointAt = time.Time{}
	ev, err := ReadOrder(ctx, snap)
	if err == nil {
		if d.shown == nil {
			d.publishReport(ev)
		}
		err = d.step(ctx, ev)
	}

	// Show where replay stands after it, unless the step ended with ctx.
	if ctx.Err() == nil {
		d.setReplay(err)
	}
	if ev != nil {
		d.publishReport(ev)
	}
	return err
}

// setReplay moves the replay state after a step that returned err: caught up
// when the step reached the end of its order, waiting at a *BodyWait, and
// waiting to retry at the end of the next backoff after any other error. A
// wait with no Wake also steps again after the backoff. It tells a body that
// observes the state, under the same hold of the body as the step.
func (d *BodyDriver) setReplay(err error) {
	// Advance the backoff of a step that only a retry can move on.
	var wait *BodyWait
	isWait := errors.As(err, &wait)
	if err == nil || (isWait && wait.Wake != nil) {
		d.backoff = 0
	} else {
		d.backoff = min(max(2*d.backoff, bodyRetryMin), bodyRetryMax)
		d.retryAt = time.Now().Add(d.backoff)
	}

	// Move the state.
	switch {
	case err == nil:
		d.replay = replayCaughtUp
	case isWait:
		d.replay = &SOReplayState{State: &SOReplayState_Waiting{Waiting: wait.Wait}}
	default:
		retry := &SOReplayWaitRetry{DeadlineUnixMs: uint64(d.retryAt.UnixMilli())} //nolint:gosec // a time after the epoch.
		d.replay = &SOReplayState{State: &SOReplayState_Waiting{Waiting: &SOReplayWait{State: &SOReplayWait_Retry{Retry: retry}}}}
	}
	if obs, ok := d.body.(ReplayObserver); ok {
		obs.ObserveReplay(d.replay)
	}
}

// step installs and applies ev on the body, as Step describes.
func (d *BodyDriver) step(ctx context.Context, ev *OrderEvent) error {
	// Hold what the operations read, then install the checkpoint when it
	// moved.
	if err := d.body.Hold(ctx, ev); err != nil {
		return err
	}
	if !ev.Checkpoint.EqualVT(d.installed) {
		if err := d.install(ctx, ev); err != nil {
			return err
		}
		d.stableSince = time.Time{}
	}

	// Keep the applied operations the order still places first and the
	// config still admits, and apply the rest.
	keep := d.admittedPrefix(ev, SharedPrefix(d.hashes(), ev.Order))
	d.positions = d.positions[:keep]
	d.set = ev.Set
	for i := keep; i < len(ev.Order); i++ {
		if err := d.apply(ctx, ev, i); err != nil {
			return err
		}
	}

	// Sign the checkpoint this device owes.
	return d.checkpoint(ctx, ev)
}

// checkpoint starts the checkpoint over ev's stable prefix when this device
// owes it, the body applied the prefix and no checkpoint is storing: it takes
// the body's state there, then stores, signs and adopts it in the background,
// so the driver keeps applying and deciding operations meanwhile. The next
// step installs the checkpoint once it is adopted. A state that moved past
// the prefix meanwhile skips it, and the driver steps again to checkpoint
// anew.
func (d *BodyDriver) checkpoint(ctx context.Context, ev *OrderEvent) error {
	// Only the checkpointer of an owner-controlled Space signs, and not while
	// handing over or while another checkpoint stores. Group control decides
	// checkpoints by vote.
	c := d.checkpointer
	self := d.so.GetPeerID().String()
	if c == nil || d.storing || ev.Config.IsGroupControl() || ev.Config.Checkpointer() != self {
		return nil
	}
	own, err := ev.Snapshot.GetOwnership(ctx)
	if err != nil || own.Departing(self) {
		return err
	}

	// Wait out the backoff of a checkpoint that failed.
	if time.Now().Before(d.checkpointRetryAt) {
		d.checkpointAt = d.checkpointRetryAt
		return nil
	}

	// Wait for enough stable operations, or for the first one to wait out
	// the deadline, and for the body to apply them. Every member replays the
	// operations above the checkpoint, so none waits on it.
	if !d.checkpointDue(c, ev) || len(d.positions) < ev.Stable {
		return nil
	}

	// Skip it while a removed reader holds the key. The epoch that replaces
	// the key moves the state, which steps the driver again.
	if exposed, err := c.host.keyExposed(ctx); err != nil || exposed {
		return err
	}
	data, store, err := d.body.Root(ctx, ev.Stable)
	if err != nil || data == nil {
		return err
	}

	// Record the operations of the prefix the body refused, which the
	// checkpoint carries as its outcomes.
	prefix := ev.Order[:ev.Stable]
	var refused [][]byte
	for i, pos := range d.positions[:ev.Stable] {
		if !bytes.Equal(pos.hash, prefix[i]) {
			return nil
		}
		if pos.reason != "" {
			refused = append(refused, pos.hash)
		}
	}

	// Store, sign and adopt it in the background.
	d.storing = true
	height := ev.Checkpoint.GetHeight()
	go d.storeCheckpoint(ctx, c, store, prefix, refused, data, height)
	return nil
}

// checkpointDue reports whether c owes a checkpoint over ev's stable prefix:
// MinCheckpointOperations operations or CheckpointBytes are stable, a caller of
// CheckpointAtOnce waits for any, or the first stable one has waited c's
// deadline. Before the deadline it arms the step's wake for it.
func (d *BodyDriver) checkpointDue(c *BodyCheckpointer, ev *OrderEvent) bool {
	// Nothing is stable above the checkpoint.
	if ev.Stable == 0 {
		d.stableSince = time.Time{}
		return false
	}
	if rushed, _ := c.rushed(); rushed || ev.Set.checkpointReady(ev.Order[:ev.Stable]) {
		return true
	}

	// Count from the first step that found a stable operation.
	if c.deadline == 0 {
		return false
	}
	now := time.Now()
	if d.stableSince.IsZero() {
		d.stableSince = now
	}
	at := d.stableSince.Add(c.deadline)
	if now.Before(at) {
		d.checkpointAt = at
		return false
	}
	return true
}

// storeCheckpoint stores the body's state for the checkpoint over prefix,
// then signs and adopts it on the held state with refused, the operations of
// prefix the body refused, and wakes the driver to step again. A failure
// backs off the next checkpoint, since the step it wakes would otherwise fail
// the same way at once. It runs beside the driver's apply loop.
func (d *BodyDriver) storeCheckpoint(ctx context.Context, c *BodyCheckpointer, store func(context.Context) error, prefix, refused [][]byte, data []byte, height uint64) {
	// Store the state, then sign and adopt the checkpoint.
	err := store(ctx)
	if err == nil {
		err = c.adoptHeld(ctx, d.le, d.so, prefix, refused, data, height)
	}
	failed := err != nil && !errors.Is(err, errCheckpointStale) && ctx.Err() == nil
	if failed {
		d.le.WithError(err).Warn("checkpoint stopped before it was adopted")
	}

	// Let the next step checkpoint again, after the backoff of a failure.
	d.mtx.Lock()
	d.storing = false
	if failed {
		d.checkpointBackoff = min(max(2*d.checkpointBackoff, bodyRetryMin), bodyRetryMax)
		d.checkpointRetryAt = time.Now().Add(d.checkpointBackoff)
	} else {
		d.checkpointBackoff, d.checkpointRetryAt = 0, time.Time{}
	}
	d.mtx.Unlock()
	select {
	case d.wake <- errBodyRetry:
	default:
	}
}

// ProposeCheckpoint returns the checkpoint after the one state holds over its
// stable prefix, with the body's state there, or nil while fewer than
// MinCheckpointOperations operations and CheckpointBytes are stable or the
// body has not applied them in that order. The driver of a group voter answers for it.
func (d *BodyDriver) ProposeCheckpoint(ctx context.Context, state *SOState) (*SOCheckpointInner, error) {
	// Hold the body. A driver without a signer proposes nothing.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.checkpointer == nil {
		return nil, nil
	}

	// Find the stable prefix the body applied above the held checkpoint.
	soID := d.so.GetSharedObjectID()
	set, prefix, ok, err := d.stablePrefix(state, 1)
	if err != nil || !ok || !set.checkpointReady(prefix) {
		return nil, err
	}

	// Hold the body's state after it, and encrypt it into the checkpoint
	// body.
	data, store, err := d.body.Root(ctx, len(prefix))
	if err != nil || data == nil {
		return nil, err
	}
	if err := store(ctx); err != nil {
		return nil, err
	}
	dataEnc, err := d.checkpointer.encrypt(ctx, d.le, d.so, state, data)
	if err != nil {
		return nil, err
	}
	return state.stableCheckpointInner(soID, set, prefix, dataEnc, nil)
}

// JudgeCheckpoint reports whether inner is the checkpoint after the one state
// holds over a stable prefix the body applied first, carrying the body's state
// after it. ok is false while the body cannot tell: it did not apply the
// covered operations first, or they are not stable.
func (d *BodyDriver) JudgeCheckpoint(ctx context.Context, state *SOState, inner *SOCheckpointInner) (bool, bool, error) {
	// Hold the body, and find the covered operations among the applied ones.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.set == nil || d.checkpointer == nil {
		return false, false, nil
	}
	n := d.set.CoveredPrefix(d.hashes(), inner)
	if n <= 0 {
		return false, false, nil
	}

	// They must be the stable prefix of state.
	set, prefix, ok, err := d.stablePrefix(state, n)
	if err != nil || !ok || len(prefix) < n {
		return false, false, err
	}
	prefix = prefix[:n]

	// Compare the body this voter would build around the same state data.
	soID := d.so.GetSharedObjectID()
	expected, err := state.stableCheckpointInner(soID, set, prefix, inner.GetStateData(), nil)
	if err != nil || !expected.EqualVT(inner) {
		return false, err == nil, nil
	}

	// Compare the state it carries with the body's.
	decoded, err := d.checkpointer.decode(d.le, d.so, state, inner)
	if err != nil {
		return false, true, nil
	}
	data, store, err := d.body.Root(ctx, n)
	if err != nil || data == nil {
		return false, false, err
	}
	if err := store(ctx); err != nil {
		return false, false, err
	}
	return bytes.Equal(data, decoded.GetStateData()), true, nil
}

// stablePrefix returns state's operations as a verified set and their stable
// prefix when it has at least minLen operations, the body applied them first
// above state's checkpoint, and that checkpoint is the installed one. The set
// comes through the checkpointer's verifier, which d has.
func (d *BodyDriver) stablePrefix(state *SOState, minLen int) (*SOOperationSet, [][]byte, bool, error) {
	// The state's checkpoint must be the installed one.
	held, err := state.GetCheckpointInner()
	if err != nil || d.installed == nil || held.GetHeight() != d.installed.GetHeight() {
		return nil, nil, false, err
	}

	// Find the stable prefix, and require the body applied it.
	set, err := d.checkpointer.verified(state)
	if err != nil {
		return nil, nil, false, err
	}
	prefix := set.StablePoint(state.GetConfig().TrimRoster())
	if len(prefix) < minLen || len(d.positions) < len(prefix) {
		return nil, nil, false, nil
	}
	return set, prefix, slices.EqualFunc(d.hashes()[:len(prefix)], prefix, bytes.Equal), nil
}

// install resets the body to ev's checkpoint, keeping the positions after the
// ones the checkpoint covers when the body reached the same state there.
func (d *BodyDriver) install(ctx context.Context, ev *OrderEvent) error {
	// Count the applied operations the checkpoint covers.
	covered := -1
	if d.installed != nil && d.set != nil {
		covered = d.set.CoveredPrefix(d.hashes(), ev.Checkpoint)
	}

	// Install it.
	kept, err := d.body.Install(ctx, ev, covered, d.set)
	if err != nil {
		return err
	}

	// Report a body that reached another state, and keep what it kept.
	d.mismatch = nil
	if covered >= 0 && !kept {
		d.le.WithField("checkpoint-height", ev.Checkpoint.GetHeight()).Warn("checkpoint state differs from the replayed state")
		d.mismatch = &SOCheckpointMismatch{Height: ev.Checkpoint.GetHeight()}
	}
	positions := d.positions
	d.positions = nil
	if kept {
		d.positions = slices.Clone(positions[covered:])
	}
	d.installed = ev.Checkpoint

	// A new checkpoint, which may serve another World, signs its successor
	// without the old one's backoff.
	d.checkpointBackoff, d.checkpointRetryAt = 0, time.Time{}
	return nil
}

// apply applies the operation at index i of ev's order.
func (d *BodyDriver) apply(ctx context.Context, ev *OrderEvent, i int) error {
	// Prepare the operation as every member does.
	op, err := ev.Operation(ctx, i)
	if err != nil {
		return err
	}
	h := op.Hash

	// Apply it and record its outcome.
	reason, err := d.body.Apply(ctx, i, op)
	var wait *BodyWait
	if errors.As(err, &wait) {
		wait.Wait.CheckpointHeight, wait.Wait.Position = ev.Checkpoint.GetHeight(), uint32(i) //nolint:gosec // an index into the order in memory.
		return wait
	}
	if err != nil {
		return errors.Wrapf(err, "apply operation %d above checkpoint %d", i, ev.Checkpoint.GetHeight())
	}
	d.positions = append(d.positions, bodyPosition{hash: h, reason: reason})
	if reason == "" {
		d.applied[string(h)] = struct{}{}
	}
	return nil
}

// publishReport sends what the health shows of the replay of ev when it
// changed, and forgets the applied operations ev's checkpoint covers.
func (d *BodyDriver) publishReport(ev *OrderEvent) {
	// Forget the applied operations no longer above the checkpoint.
	for key := range d.applied {
		if ev.Set.Get([]byte(key)) == nil {
			delete(d.applied, key)
		}
	}
	if d.report == nil {
		return
	}

	// Collect this device's revoked edits.
	self := d.so.GetPeerID().String()
	report := &BodyReport{CheckpointMismatch: d.mismatch, Replay: d.replay}
	if w, ok := d.body.(RootWaiter); ok {
		report.RootWaits, _ = w.RootWaits()
	}
	if ev.Set.Unordered() > 0 {
		report.Unordered = uint32(ev.Set.Unordered()) //nolint:gosec // the operations held in memory.
	}
	for i, pos := range d.positions {
		if pos.reason == "" || ev.Set.Get(pos.hash).GetPeerId() != self {
			continue
		}
		if _, ok := d.applied[string(pos.hash)]; !ok {
			continue
		}
		report.RejectedEdits = append(report.RejectedEdits, &SORejectedEdit{
			OpHash:        pos.hash,
			Reason:        pos.reason,
			LostToPeerIds: d.concurrentAuthors(ev.Set, d.positions[:i], pos.hash, self),
		})
	}

	// Send it when it changed.
	if report.equal(d.shown) {
		return
	}
	d.shown = report
	d.report(report)
}

// concurrentAuthors returns the sorted authors, other than self, of the
// applied operations in earlier that the operation with hash h does not
// descend from.
func (d *BodyDriver) concurrentAuthors(set *SOOperationSet, earlier []bodyPosition, h []byte, self string) []string {
	// Collect the authors of the applied operations h does not descend from.
	ancestors := set.Ancestors(h)
	authors := make(map[string]struct{})
	for _, pos := range earlier {
		if pos.reason != "" {
			continue
		}
		if _, ok := ancestors[string(pos.hash)]; ok {
			continue
		}
		if author := set.Get(pos.hash).GetPeerId(); author != self {
			authors[author] = struct{}{}
		}
	}

	// Sort the authors so every member lists them alike.
	if len(authors) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(authors))
}

// admittedPrefix returns how many of the first n positions keep their
// outcome under ev's config. A removal that pinned an author below
// operations already applied, such as a cut through a chosen nonce, rejects
// them now, and so does an owner's skip of an applied operation, so the body
// applies again from the first one and reaches the World a member replaying
// from the checkpoint reaches. A refused position applied nothing and stays.
// The check runs only while the config pins removed authors or skips
// operations: one or two binary searches per position above the checkpoint.
func (d *BodyDriver) admittedPrefix(ev *OrderEvent, n int) int {
	if len(ev.Config.GetRemovedAuthors()) == 0 && len(ev.Config.GetSkippedOperations()) == 0 {
		return n
	}
	for i, pos := range d.positions[:n] {
		if pos.reason != "" {
			continue
		}
		inner := ev.Set.Get(pos.hash)
		if inner == nil {
			continue
		}
		if !ev.Config.AdmitsOperation(inner.GetPeerId(), inner.GetNonce()) || ev.Config.SkipsOperation(pos.hash, inner) {
			return i
		}
	}
	return n
}

// hashes returns the hashes of the applied positions, in order.
func (d *BodyDriver) hashes() [][]byte {
	out := make([][]byte, len(d.positions))
	for i, pos := range d.positions {
		out[i] = pos.hash
	}
	return out
}

// _ is a type assertion
var _ checkpointJudge = (*BodyDriver)(nil)
