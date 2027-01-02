package space_world

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space/world/cursorcodec"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// BlockKeySwitchEnv stops this device from starting a block key switch when
// set to "off" before opening the adapter. Its writes then neither start one
// nor wait for one, and a World no other device switches keeps its block key
// after a removal. Replay follows a switch in the order either way, as every
// replica must decide it alike.
const BlockKeySwitchEnv = "SPACEWAVE_WORLD_BLOCK_KEY_SWITCH"

// blockKeyContext labels the derivation of a World's block key.
const blockKeyContext = "spacewave/space/world block key of a key epoch 2026-12-26 sha256 v1."

// blockKeys tracks the key epoch this device's writes are sealed under and the
// operation that moves the World's block key to it. The adapter's bcast guards
// the fields that change.
//
// Invariants:
//   - A World's block key moves only to a key derived from the key epoch that
//     sealed the operation moving it, and only to a newer epoch. No author
//     picks the key, and a participant removed before the epoch cannot compute
//     it. A block written from there on is under a key of that epoch or later.
//     The operation that initializes a World picks its first key, which may
//     claim no epoch, and SetTransformConf keeps the key.
//   - The World head lists every block key it ever wrote under, and an
//     operation carries the keys its author's World wrote under that the
//     checkpoint may lack. So any order that applies the operation reads its
//     payload, also when it drops or moves the operation that switched the key.
//   - Once this device saw a key epoch, it opens no writer turn and no stage
//     until its World's block key is of that epoch, and a stage opened before
//     takes no more blocks.
//   - An object's ref names the key its last write was under. A cursor that
//     follows the ref writes under the World's key instead (Cursor.FollowRef),
//     so no object stays under a key the World left.
//
// A block this device wrote before it saw the epoch stays under the earlier key,
// also when an operation adopts it later. So do the blocks an open transaction
// spilled to the device's store, which no operation references once its commit is
// refused.
//
// BlockKeySwitch.tla checks this contract.
type blockKeys struct {
	// enabled starts switches and holds writes for them; see
	// BlockKeySwitchEnv.
	enabled bool
	// spaceID is the Space's SharedObject ID, which scopes its key epochs. It is
	// fixed.
	spaceID string
	// epoch is the newest key epoch this device saw as a writer, or zero.
	epoch uint64
	// headEpoch is the key epoch of the installed head's block key.
	headEpoch uint64
	// started is the newest epoch the driver started a switch for, so an
	// operation replay refuses is not queued again at every step.
	started uint64
	// switching is the last switch this device queued, or nil.
	switching *spaceAdmission
	// served are the derived transforms of the heads this run installed.
	served []*block_transform.Config
}

// blockKeyEpoch returns the key epoch of the Space spaceID that conf's block
// key was derived from, or zero for a key of no epoch, such as the random key
// of a new World, or of another Space.
func blockKeyEpoch(conf *block_transform.Config, spaceID string) uint64 {
	_, enc := transform_blockenc.BlockKeyStep(conf)
	if origin := enc.GetKeyOrigin(); origin.GetScope() == spaceID {
		return origin.GetEpoch()
	}
	return 0
}

// epochTransform returns prev with its block key replaced by the one derived
// from bodyKey, the body key of the key epoch epoch of the Space spaceID. The
// other steps and the cipher stay.
func epochTransform(prev *block_transform.Config, spaceID string, epoch uint64, bodyKey []byte) (*block_transform.Config, error) {
	// Find the step that holds the key.
	i, enc := transform_blockenc.BlockKeyStep(prev)
	if i < 0 {
		return nil, errors.New("world transform has no block key")
	}
	if len(bodyKey) == 0 {
		return nil, errors.New("operation carries no body key")
	}

	// Replace the key, recording the epoch it comes from.
	key := make([]byte, 32)
	blockenc.DeriveKeySHA256(blockKeyContext, bodyKey, key)
	step, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc:  enc.GetBlockEnc(),
		Key:       key,
		KeyOrigin: &transform_blockenc.KeyOrigin{Scope: spaceID, Epoch: epoch},
	}})
	if err != nil {
		return nil, err
	}
	next := prev.CloneVT()
	next.Steps[i] = step.GetSteps()[0]
	return next, nil
}

// withBlockKeys returns the World op's body applies to when op carries keys:
// prev, also reading under the transforms keys holds, and writing under the
// block key of the epoch that sealed op when that epoch is newer than the
// World's. It returns prev itself when nothing changes, and a reason to refuse
// op for a held transform no World may use. It reads and writes no block.
func (s *InnerState) withBlockKeys(keys *BlockKeys, op *sobject.OrderedOperation, spaceID string) (*InnerState, string, error) {
	// Only a World has block keys.
	prev := s.GetHeadRef()
	if keys == nil || prev.GetEmpty() {
		return s, "", nil
	}

	// List the transforms the author's World wrote under.
	head := prev
	var err error
	for _, conf := range keys.GetHeld() {
		if err := cursorcodec.ValidateTransform(conf); err != nil {
			return nil, "invalid block keys: " + err.Error(), nil
		}
		if head, err = head.WithEarlierTransformConf(conf); err != nil {
			return nil, "", err
		}
	}

	// Switch to the key of a newer epoch.
	if epoch := op.Inner.GetKeyEpoch(); epoch > blockKeyEpoch(head.GetTransformConf(), spaceID) {
		conf, err := epochTransform(head.GetTransformConf(), spaceID, epoch, op.BodyKey)
		if err != nil {
			return nil, "", err
		}
		if head, err = head.SwitchTransformConf(conf); err != nil {
			return nil, "", err
		}
	}
	if head == prev {
		return s, "", nil
	}

	// Share the other fields, as positions share states.
	return &InnerState{
		HeadRefPresence: &InnerState_HeadRef{HeadRef: head},
		RetainedRoots:   s.GetRetainedRoots(),
		LastWrites:      s.GetLastWrites(),
	}, "", nil
}

// sameTransforms reports whether a and b write under the same transform and
// list the same earlier ones.
func sameTransforms(a, b *bucket.ObjectRef) bool {
	return a.GetTransformConf().EqualVT(b.GetTransformConf()) &&
		a.SameTransformTable(b.GetTransformConfId(), b.GetEarlierTransformConfs())
}

// noteKeyEpoch records the current key epoch of snap when this device may
// write under it. Reading it costs no block and no decryption.
func (a *Adapter) noteKeyEpoch(ctx context.Context, snap sobject.SharedObjectStateSnapshot) error {
	// Only a participant that writes seals operations.
	if !a.blockKeys.enabled {
		return nil
	}
	participant, err := snap.GetParticipantConfig(ctx)
	if errors.Is(err, sobject.ErrNotParticipant) {
		return nil
	}
	if err != nil {
		return err
	}
	own, err := a.ownershipOf(ctx, snap)
	if err != nil {
		return err
	}
	if !sobject.CanWriteOps(participant.GetRole()) || own.Departing(a.so.GetPeerID().String()) {
		return nil
	}

	// Keep the newest epoch, as an older state can arrive late.
	epoch, err := snap.GetKeyEpoch(ctx)
	if err != nil {
		return err
	}
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.blockKeys.epoch = max(a.blockKeys.epoch, epoch)
	})
	return nil
}

// readKeyEpoch notes the key epoch of the current state. It returns
// world.ErrEngineRetired when the run ended, as its state may no longer read.
// Cost: a read of the state in memory, as a stage calls it for every put.
func (a *Adapter) readKeyEpoch(ctx context.Context) error {
	// Note the epoch the state has now, unless this device saw it already.
	if !a.blockKeys.enabled {
		return nil
	}
	snap, err := a.so.GetSharedObjectState(ctx)
	if err == nil {
		epoch, err := snap.GetKeyEpoch(ctx)
		if err != nil {
			return err
		}
		var seen bool
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			seen = epoch <= a.blockKeys.epoch
		})
		if seen {
			return nil
		}
		return a.noteKeyEpoch(ctx, snap)
	}

	// Tell a run that ended from a failed read.
	var ended bool
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ended = a.stopped || a.reloading
	})
	if ended {
		return world.ErrEngineRetired
	}
	return err
}

// rekeys reports whether op, which queued s's candidate, runs on prev under
// other transforms than the candidate's blocks are under, so replay cannot
// adopt the candidate. It is false for an admission without a candidate.
func (s *spaceAdmission) rekeys(prev *InnerState, op *sobject.OrderedOperation) (bool, error) {
	// Read what the admission and the queue recorded.
	if s.getCandidate() == nil || op.Refused != "" {
		return false, nil
	}
	var keys *BlockKeys
	var under *bucket.ObjectRef
	s.a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		keys, under = s.blockKeys, s.transforms
	})
	if !sameTransforms(under, prev.GetHeadRef()) {
		return true, nil
	}

	// Compare the World the body applies to with the one before the operation.
	next, reason, err := prev.withBlockKeys(keys, op, s.a.blockKeys.spaceID)
	return reason != "" || next != prev, err
}

// installBlockKeyLocked records the block key of the head state installs. The
// caller holds bcast.
func (a *Adapter) installBlockKeyLocked(state *InnerState) {
	conf := state.GetHeadRef().GetTransformConf()
	a.blockKeys.headEpoch = blockKeyEpoch(conf, a.blockKeys.spaceID)

	// Index the transforms the run already serves, so each derived one is
	// recorded once without scanning the served slice per transform.
	served := newTransformIndex(a.blockKeys.served)
	for _, conf := range derivedTransforms(state.GetHeadRef()) {
		if served.has(conf) {
			continue
		}
		served.add(conf)
		a.blockKeys.served = append(a.blockKeys.served, conf)
	}
}

// transformIndex buckets transform configs by their encoding, so a membership
// check compares only the configs that encode alike.
type transformIndex map[string][]*block_transform.Config

// newTransformIndex indexes confs by their encoding.
func newTransformIndex(confs []*block_transform.Config) transformIndex {
	index := make(transformIndex, len(confs))
	for _, conf := range confs {
		index.add(conf)
	}
	return index
}

// add records conf under its encoding.
func (i transformIndex) add(conf *block_transform.Config) {
	key := transformConfigKey(conf)
	i[key] = append(i[key], conf)
}

// has reports whether conf is indexed, as EqualVT compares configs.
func (i transformIndex) has(conf *block_transform.Config) bool {
	return slices.ContainsFunc(i[transformConfigKey(conf)], conf.EqualVT)
}

// transformConfigKey returns the encoding equal transform configs share. A nil
// or unencodable config has the empty key.
func transformConfigKey(conf *block_transform.Config) string {
	if conf == nil {
		return ""
	}
	data, err := conf.MarshalVT()
	if err != nil {
		return ""
	}
	return string(data)
}

// derivedTransforms returns the transforms head lists whose block key was
// derived from a key epoch. Every order lists the others: the operation that
// initializes the World sets them.
func derivedTransforms(head *bucket.ObjectRef) []*block_transform.Config {
	// Keep the transforms whose key records an epoch.
	var out []*block_transform.Config
	add := func(conf *block_transform.Config) {
		if _, enc := transform_blockenc.BlockKeyStep(conf); enc.GetKeyOrigin().GetEpoch() != 0 {
			out = append(out, conf)
		}
	}

	// Walk the earlier transforms, then the current one.
	for _, earlier := range head.GetEarlierTransformConfs() {
		add(earlier.GetConf())
	}
	add(head.GetTransformConf())
	return out
}

// heldBlockKeys returns the BlockKeys an operation of this device carries now:
// the transforms this run's Worlds wrote under that the installed checkpoint
// does not list, or nil for none. Every replica that applies the operation
// starts from that checkpoint, a later one, or an earlier one whose operations
// lead to it, so it already lists the rest.
func (a *Adapter) heldBlockKeys() *BlockKeys {
	var held []*block_transform.Config
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, conf := range a.blockKeys.served {
			if !a.checkpoint.GetHeadRef().ListsTransformConf(conf) {
				held = append(held, conf)
			}
		}
	})
	if len(held) == 0 {
		return nil
	}
	return &BlockKeys{Held: held}
}

// holdBlockKeys returns op, an encoded WorldOp, with the BlockKeys this device's
// operations carry now, and records them on adm. The queue goroutine calls it.
func (a *Adapter) holdBlockKeys(adm *spaceAdmission, op []byte) ([]byte, error) {
	// Most operations carry none.
	held := a.heldBlockKeys()
	if held == nil {
		return op, nil
	}

	// Append the field, which merges into one the operation already has.
	field, err := (&WorldOp{BlockKeysPresence: &WorldOp_BlockKeys{BlockKeys: held}}).MarshalVT()
	if err != nil {
		return nil, err
	}
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		adm.blockKeys = held
	})
	return slices.Concat(op, field), nil
}

// blockKeyDueLocked reports whether this device's writes would be sealed under
// a newer key epoch than the World's block key. The caller holds bcast.
func (a *Adapter) blockKeyDueLocked() bool {
	return a.blockKeys.enabled && !a.headState.GetHeadRef().GetEmpty() && a.blockKeys.epoch > a.blockKeys.headEpoch
}

// startBlockKeySwitch queues the operation that moves the World's block key to
// the current key epoch when it is due and none is undecided, and returns the
// undecided one, or nil when none is due. With once set it queues only the
// first one of each epoch.
//
// Each writer device that sees a new epoch queues one, so a write waits for no
// other device. The later ones change nothing. Cost: one operation per writer
// device and epoch, no block read or write.
func (a *Adapter) startBlockKeySwitch(once bool) (*spaceAdmission, error) {
	// Encode an operation that only carries keys.
	op, err := (&WorldOp{BlockKeysPresence: &WorldOp_BlockKeys{BlockKeys: &BlockKeys{}}}).MarshalVT()
	if err != nil {
		return nil, err
	}

	// Admit it unless one is under way.
	var adm *spaceAdmission
	var queue bool
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Return the switch under way, or nil when none is due.
		k := &a.blockKeys
		if !a.blockKeyDueLocked() {
			return
		}
		if adm = k.switching; adm != nil && adm.state != admissionDecided {
			return
		}
		adm = nil
		if once && k.started >= k.epoch {
			return
		}

		// Admit a new one for the epoch.
		adm, queue = a.newAdmission(world.Candidate{}, op, nil, nil), true
		k.started, k.switching = k.epoch, adm
		a.admitLocked(adm)
	})

	// Queue it past the write gate, as enqueue does: it depends on no base.
	if queue {
		a.queue.push(adm)
	}
	return adm, nil
}

// awaitBlockKey waits until the World's block key is of the newest key epoch
// this device saw, starting the switch when needed. It returns the switch's
// failure, so a write is refused rather than put under a key a removed
// participant holds.
func (a *Adapter) awaitBlockKey(ctx context.Context) error {
	for {
		// Finish once no switch is due.
		adm, err := a.startBlockKeySwitch(false)
		if err != nil || adm == nil {
			return err
		}

		// Wait for the switch within a write's durability budget.
		wait, stop := world_block.WithDurabilityTimeout(ctx)
		decision, err := adm.WaitDecided(wait)
		cause := context.Cause(wait)
		stop()
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case decision == world.Accepted:
			continue
		case errors.Is(err, world.ErrEngineRetired):
			return err
		case decision == world.Undecided && cause != nil:
			return errors.New("timed out switching the World to the current block key")
		case err != nil:
			return errors.Errorf("switch the World to the current block key: %v", err)
		}
		return errors.Errorf("switch the World to the current block key: %s", decision)
	}
}

// StageWorldState opens a staging scope once the World's block key is of the
// newest key epoch this device saw. The stage takes no block once the device sees
// a newer epoch, however long its owner holds it or a cursor of it, so nothing
// staged after a removal is under a key the removed participant holds. Its
// owner then gets world.ErrStageRetired and builds again on a new stage. What
// it staged before stays adoptable: those blocks predate the removal.
func (e *Engine) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	// Read the epoch now: the driver may not have seen a new state yet.
	if err := e.a.readKeyEpoch(ctx); err != nil {
		return nil, err
	}
	if err := e.a.awaitBlockKey(ctx); err != nil {
		return nil, err
	}

	// An engine at a World with other transforms retires first.
	if err := e.a.waitServingWorld(ctx); err != nil {
		return nil, err
	}

	// Open it, checking its writes for as long as its owner holds it.
	stage, err := e.Engine.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	return world.NewCheckedStage(stage, e.checkStageKey), nil
}

// checkStageKey returns world.ErrStageRetired once this device saw a newer key
// epoch than the engine's cursors write under, or the World moved to one. It
// compares with the engine's own key rather than the epoch at the stage's open,
// so an epoch that arrives while the stage opens retires it too.
func (e *Engine) checkStageKey(ctx context.Context) error {
	// Read the epoch now, as the driver may not have seen a new state yet.
	if err := e.a.readKeyEpoch(ctx); err != nil {
		return err
	}

	// Compare it with the engine's key.
	var retired bool
	e.a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		retired = max(e.a.blockKeys.epoch, e.a.blockKeys.headEpoch) > e.keyEpoch
	})
	if retired {
		return errors.Wrap(world.ErrStageRetired, "the Space replaced its block key")
	}
	return nil
}

// waitServingWorld returns nil when the serving engine serves the installed
// World. Otherwise a new engine replaces it: waitServingWorld waits until the
// old one stopped serving, then returns world.ErrEngineRetired, so the caller
// runs again on the new one. Writes and reads open through it: an engine left
// behind reads no head accepted since, such as one under a new block key. By the
// time it returns, every AcquireEngine hold on the old engine ended, so a lookup
// no longer finds it. A caller with such a hold of its own must not call it.
// Cost: one bcast lock when the engine serves the World, and no block read.
func (a *Adapter) waitServingWorld(ctx context.Context) error {
	// Return at once when the engine serves the installed World.
	var waited bool
	return a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		// Read whether the engine serves it now.
		current := a.worldGen == a.engineGen
		if current && !waited {
			return true, nil
		}

		// Wait for its replacement, or for nobody to be left to replace it.
		waited = true
		if current || a.stopped || (a.engine == nil && a.holders == 0) {
			return false, world.ErrEngineRetired
		}
		return false, nil
	})
}
