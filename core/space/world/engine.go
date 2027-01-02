package space_world

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/peer"
)

// errRetainedRootNotHead is returned when the root to retain is no longer the
// installed World head.
var errRetainedRootNotHead = errors.New("root is not the current World head, export it again")

// Engine is the World engine of a Space: the one World engine over the
// Space's Adapter as its Authority. Writes run as this device's participant,
// and changes that are not World transactions, such as a retained root or the
// World's transform, are Space operations the Adapter queues.
type Engine struct {
	// Engine serves the Space World.
	*world_block.Engine
	// spaceBackfill serves the backfill methods of BackfillEngine.
	*spaceBackfill
	// a is the Space's adapter.
	a *Adapter
	// cursor is the engine's root cursor, released with it.
	cursor *bucket_lookup.Cursor
	// keyEpoch is the key epoch of the block key cursor writes under, or zero.
	keyEpoch uint64
}

// GetAdapter returns the Space's adapter.
func (e *Engine) GetAdapter() *Adapter {
	return e.a
}

// GetFileSegments returns the store serving the blocks of the files this
// Device linked into the Space, or nil when its store cannot link files.
func (e *Engine) GetFileSegments() *block_store_filesegment.Store {
	return e.a.so.GetBlockStore().GetFileSegments()
}

// OperationAuthor returns this device's peer and the person its participant
// acts as: its entity, or the device for a participant without one.
func (e *Engine) OperationAuthor(ctx context.Context) (peer.ID, string, error) {
	participant, err := localParticipant(ctx, e.a.so)
	if err != nil {
		return "", "", err
	}
	return e.a.so.GetPeerID(), operationPerson(participant), nil
}

// NewTransaction opens a read snapshot, or a write that applies authenticated
// operations as this device's participant, as replay attributes them to the
// operation's signer.
func (e *Engine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	// Refuse a write here when it takes no turn until its commit, so a client
	// that may not write learns it at open.
	if write && e.ForksWrite(ctx) {
		if err := e.a.admitWriter(ctx); err != nil {
			return nil, err
		}
	}

	// Open no read on a World another one replaced: it would miss writes the
	// Space already accepted. A write checks this when it takes its turn.
	if !write {
		if err := e.a.waitServingWorld(ctx); err != nil {
			return nil, err
		}
	}

	// Open it, and apply its authenticated operations as this participant.
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	return &spaceWriteTx{Tx: tx, so: e.a.so}, nil
}

// AccessWorldState builds a lookup cursor at the newest World, or at ref. Like a
// read transaction, it opens nothing on a World another one replaced.
func (e *Engine) AccessWorldState(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	if err := e.a.waitServingWorld(ctx); err != nil {
		return err
	}
	return e.Engine.AccessWorldState(ctx, ref, cb)
}

// NewRehearsalTransaction opens a write fork of the newest World that never
// commits, applying authenticated operations as NewTransaction applies them.
func (e *Engine) NewRehearsalTransaction(ctx context.Context) (world.Tx, error) {
	tx, err := e.Engine.NewRehearsalTransaction(ctx)
	if err != nil {
		return nil, err
	}
	return &spaceWriteTx{Tx: tx, so: e.a.so}, nil
}

// SetRetainedRoot retains the installed World head under name, or releases
// name when ref is empty, and waits for the operation's outcome.
func (e *Engine) SetRetainedRoot(ctx context.Context, name string, ref *block.BlockRef) error {
	// Refuse a malformed name, or a root other than the head.
	if err := validateRetainedRootName(name); err != nil {
		return err
	}
	head, err := e.a.Head(ctx)
	if err != nil {
		return err
	}
	if !ref.GetEmpty() && !ref.EqualsRef(head.Root) {
		return errRetainedRootNotHead
	}

	// Queue it and wait.
	return e.a.writeOp(ctx, &WorldOp{Body: &WorldOp_SetRetainedRoot{SetRetainedRoot: &SetRetainedRootOp{Name: name, RootRef: ref}}})
}

// GetTransformConf returns the transform of the installed World head.
func (e *Engine) GetTransformConf(context.Context) (*block_transform.Config, error) {
	var conf *block_transform.Config
	e.a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		conf = e.a.headState.GetHeadRef().GetTransformConf().CloneVT()
	})
	return conf, nil
}

// SetTransformConf changes the World transform to conf and waits for the
// operation's outcome. conf must read every block the current transform
// wrote. Setting the current transform does nothing.
func (e *Engine) SetTransformConf(ctx context.Context, conf *block_transform.Config) error {
	// Skip the current transform and refuse one replay would reject.
	prev, err := e.GetTransformConf(ctx)
	if err != nil {
		return err
	}
	if prev.EqualVT(conf) {
		return nil
	}
	if err := validateTransformSuccessor(prev, conf); err != nil {
		return err
	}

	// Queue it and wait.
	return e.a.writeOp(ctx, &WorldOp{Body: &WorldOp_SetTransformConf{SetTransformConf: &SetTransformConfOp{TransformConf: conf}}})
}

// StepGraphSettings reports whether the head World has the target graph
// settings, and if not queues one GraphSettingsStepOp and waits for its
// outcome.
func (e *Engine) StepGraphSettings(ctx context.Context, target *world_block.GraphSettings, max int) (bool, error) {
	// Refuse a step replay would reject.
	if err := validateGraphSettingsStep(target, max); err != nil {
		return false, err
	}
	want, err := normalizeGraphSettings(target)
	if err != nil {
		return false, err
	}

	// Report a World that already has the target settings.
	rtx, err := e.NewBlockEngineTransaction(ctx, false)
	if err != nil {
		return false, err
	}
	have, err := rtx.GetGraphSettings(ctx)
	rtx.Discard()
	if err != nil {
		return false, err
	}
	if have.EqualVT(want) {
		return true, nil
	}

	// Queue one step and wait.
	return false, e.a.writeOp(ctx, &WorldOp{Body: &WorldOp_GraphSettingsStep{
		GraphSettingsStep: &GraphSettingsStepOp{Target: target, Max: uint32(max)}, //nolint:gosec // validateGraphSettingsStep bounds max.
	}})
}

// GetHead returns the installed World root and its seqno.
func (e *Engine) GetHead(ctx context.Context) (*block.BlockRef, uint64, error) {
	head, err := e.a.Head(ctx)
	return head.Root, head.Seqno, err
}

// retire retires the engine for the next adapter of the Space and releases
// its cursor: the transactions open on it end with world.ErrEngineRetired.
func (e *Engine) retire() error {
	err := e.Retire()
	e.cursor.Release()
	return err
}

// spaceWriteTx is a Space write transaction: an authenticated operation runs
// as this device with its participant's person and role, as replay runs it.
type spaceWriteTx struct {
	// Tx is the engine's write transaction.
	world.Tx
	// so is the Space's SharedObject.
	so sobject.SharedObject
}

// ApplyWorldOp applies op, as this device for an authenticated operation.
func (t *spaceWriteTx) ApplyWorldOp(ctx context.Context, op world.Operation, sender peer.ID) (uint64, bool, error) {
	if _, authenticated := op.(world.AuthenticatedOperation); authenticated {
		participant, err := localParticipant(ctx, t.so)
		if err != nil {
			return 0, false, err
		}
		sender = t.so.GetPeerID()
		ctx = withOperationAuthor(ctx, participant)
	}
	return t.Tx.ApplyWorldOp(ctx, op, sender)
}

// WaitObjectRev waits through the engine's write transaction.
func (t *spaceWriteTx) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	return world.WaitObjectRev(ctx, t.Tx, key, rev, ignoreNotFound)
}

// localParticipant returns this device's participant in the accepted config
// of so.
func localParticipant(ctx context.Context, so sobject.SharedObject) (*sobject.SOParticipantConfig, error) {
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		return nil, err
	}
	return snap.GetParticipantConfigForPeer(ctx, so.GetPeerID().String())
}

// writeOp queues op after this device's admitted operations and waits for
// replay to decide it. Like Admit, it waits while replay opens and returns
// replay's wait while replay waits, since its caller chose op from the
// installed head.
func (a *Adapter) writeOp(ctx context.Context, op *WorldOp) error {
	// Move the World off an earlier key epoch's block key first.
	if err := a.readKeyEpoch(ctx); err != nil {
		return err
	}
	if err := a.awaitBlockKey(ctx); err != nil {
		return err
	}

	// Queue the operation if replay is caught up.
	data, err := op.MarshalVT()
	if err != nil {
		return err
	}
	adm := a.newAdmission(world.Candidate{}, data, nil, nil)
	if err := a.admitWrite(ctx, adm, nil); err != nil {
		return err
	}
	a.queue.push(adm)

	// Bound the caller's wait without removing the admitted operation. A
	// caller that stops waiting cannot infer refusal from cancellation.
	wait, stop := world_block.WithDurabilityTimeout(ctx)
	defer stop()
	decision, err := adm.WaitDecided(wait)
	switch {
	case decision == world.Undecided && wait.Err() != nil && !errors.Is(err, world.ErrDurabilityUnknown):
		return errors.Wrap(world.ErrDurabilityUnknown, context.Cause(wait).Error())
	case err != nil:
		return err
	case decision != world.Accepted:
		return errors.Wrap(sobject.ErrRejectedOp, adm.reason)
	}
	return nil
}

// normalizeGraphSettings returns the settings a World root stores for target:
// nil for the default settings.
func normalizeGraphSettings(target *world_block.GraphSettings) (*world_block.GraphSettings, error) {
	if len(target.GetIndexes()) == 0 {
		return nil, nil
	}
	indexes, err := target.QuadIndexes()
	if err != nil {
		return nil, err
	}
	return world_block.NewGraphSettings(indexes)
}

// _ is a type assertion
var (
	_ world.Engine                     = (*Engine)(nil)
	_ world_block.GraphSettingsStepper = (*Engine)(nil)
	_ world.RehearsalEngine            = (*Engine)(nil)
	_ BackfillEngine                   = (*Engine)(nil)
	_ worldReaders                     = (*Engine)(nil)
)
