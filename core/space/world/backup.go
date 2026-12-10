package space_world

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/kvtx"
)

// backupStoreID is the local state store holding this device's backup holds:
// the roots each running backup pinned and the roots of each backup's newest
// published index, each a HeldRoots message. Keys are backupPinPrefix or
// backupPublishedPrefix followed by the backup ID.
const backupStoreID = "world-backup"

// backupPinPrefix and backupPublishedPrefix prefix the hold rows of
// backupStoreID.
var (
	backupPinPrefix       = []byte("pin/")
	backupPublishedPrefix = []byte("published/")
)

// backupMove is the change an updateBackup makes to one backup's rows.
type backupMove int

// The backupMove values.
const (
	// backupPin sets the pin row.
	backupPin backupMove = iota
	// backupPublish sets the published row and drops the pin row.
	backupPublish
	// backupUnpin drops the pin row.
	backupUnpin
	// backupRelease drops both rows.
	backupRelease
)

// BackupHead is the root set a backup copies: the installed checkpoint's
// World and the installed head's retained roots.
type BackupHead struct {
	// World is the checkpoint's World root with its transform.
	World *bucket.ObjectRef
	// Seqno is the checkpoint's World seqno.
	Seqno uint64
	// Retained are the head's retained roots.
	Retained []*block.BlockRef
}

// GetWorld returns the World root, nil for a nil head.
func (h *BackupHead) GetWorld() *bucket.ObjectRef {
	if h == nil {
		return nil
	}
	return h.World
}

// Roots returns the World root followed by the retained roots.
func (h *BackupHead) Roots() []*block.BlockRef {
	return append([]*block.BlockRef{h.World.GetRootRef()}, h.Retained...)
}

// BackupEngine is a World engine that can hold the roots of off-device
// backups of its Space under the backup root.
//
// The served engine implements it: assert it inside world.AccessEngine.
type BackupEngine interface {
	// GetBackupHead returns the root set a backup copies, nil before the
	// first checkpoint installs, and a channel closed when it may change.
	GetBackupHead() (*BackupHead, <-chan struct{})
	// AccessBackupStateStore opens this device's local backup state store,
	// which holds no hold rows, for the caller's proofs and records.
	AccessBackupStateStore(ctx context.Context) (kvtx.Store, func(), error)
	// PinBackup holds head's roots under the backup root for backup id
	// until PublishBackup or ReleaseBackup, beside id's published roots.
	// It fails with block.ErrRootNotHeld when the roots are no longer held,
	// once a newer checkpoint released them: take a fresh head and retry.
	PinBackup(ctx context.Context, id string, head *BackupHead) error
	// PublishBackup moves id's hold to head's roots after an index of them
	// is published, releasing what id's earlier index held.
	PublishBackup(ctx context.Context, id string, head *BackupHead) error
	// UnpinBackup drops id's pin after a pass that published nothing,
	// keeping id's published roots held.
	UnpinBackup(ctx context.Context, id string) error
	// ReleaseBackup releases every root id holds.
	ReleaseBackup(ctx context.Context, id string) error
}

// _ is a type assertion
var _ BackupEngine = ((*Engine)(nil))

// backupLocalStoreID is the local state store the caller of
// AccessBackupStateStore owns.
const backupLocalStoreID = "world-backup-state"

// GetBackupHead returns the installed checkpoint's World and the installed
// head's retained roots, and the wait for their next change. It reads no
// blocks.
func (e *Engine) GetBackupHead() (*BackupHead, <-chan struct{}) {
	// Snapshot the installed checkpoint and its wait channel together.
	var head *BackupHead
	var waitCh <-chan struct{}
	e.a.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		// Skip a checkpoint that is not installed yet.
		waitCh = getWaitCh()
		world := e.a.checkpoint.GetHeadRef()
		if !e.a.installed || world.GetRootRef().GetEmpty() {
			return
		}

		// Copy its World and the head's retained roots.
		head = &BackupHead{World: world.CloneVT(), Seqno: e.a.checkpointSeqno}
		for _, retained := range e.a.headState.GetRetainedRoots() {
			head.Retained = append(head.Retained, retained.GetRootRef().Clone())
		}
	})
	return head, waitCh
}

// AccessBackupStateStore opens this device's local backup state store.
func (e *Engine) AccessBackupStateStore(ctx context.Context) (kvtx.Store, func(), error) {
	return e.a.so.AccessLocalStateStore(ctx, backupLocalStoreID, nil)
}

// PinBackup records id's pin, then holds every pinned and published root.
//
// Invariant: a root a hold row names stays held from the row's commit until
// a later move that no row names it. The pin's move appends head's roots to
// the held chain before its row commits, and a compaction holds exactly what
// the rows name, so a crash between them leaves more held, never less.
func (e *Engine) PinBackup(ctx context.Context, id string, head *BackupHead) error {
	return e.updateBackup(ctx, id, head, backupPin)
}

// PublishBackup replaces id's published row with head and drops its pin, then
// holds what the rows name. head's roots are held already by the pin.
func (e *Engine) PublishBackup(ctx context.Context, id string, head *BackupHead) error {
	return e.updateBackup(ctx, id, head, backupPublish)
}

// UnpinBackup drops id's pin row and holds what the remaining rows name.
func (e *Engine) UnpinBackup(ctx context.Context, id string) error {
	return e.updateBackup(ctx, id, nil, backupUnpin)
}

// ReleaseBackup drops id's rows and holds what the remaining rows name.
func (e *Engine) ReleaseBackup(ctx context.Context, id string) error {
	return e.updateBackup(ctx, id, nil, backupRelease)
}

// updateBackup writes id's hold rows and moves the backup root onto them,
// serialized against other backups' updates by backupMtx.
func (e *Engine) updateBackup(ctx context.Context, id string, head *BackupHead, move backupMove) error {
	// Validate the request and serialize the hold rows.
	if id == "" {
		return errors.New("backup id is required")
	}
	if (move == backupPin || move == backupPublish) && head.GetWorld().GetRootRef().GetEmpty() {
		return errors.New("backup head has no World root")
	}
	ctx = kvtx.WithOrderedCommitContext(block.WithBackground(ctx))
	release, err := e.a.backupMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Append a pin's roots to the held chain before its row names them.
	if move == backupPin {
		if err := e.appendBackupHold(ctx, head.Roots()); err != nil {
			return err
		}
	}

	// Commit the rows, then hold exactly what they name.
	if err := e.writeBackupRows(ctx, id, head, move); err != nil {
		return err
	}
	return e.compactBackupHold(ctx)
}

// appendBackupHold holds roots under the backup root beside what it holds,
// requiring them held now. The caller holds backupMtx, which serializes every
// move of the backup root.
func (e *Engine) appendBackupHold(ctx context.Context, roots []*block.BlockRef) error {
	// Store the kept pages of the roots, then take the root lock.
	roots = dedupRefs(roots)
	release, err := e.a.lockRoots(ctx, roots...)
	if err != nil {
		return err
	}
	defer release()

	// Link the block the root holds now, which keeps every earlier root.
	held := e.a.held[RootBackup]
	refs := slices.Clone(roots)
	if !held.GetEmpty() {
		refs = append(refs, held)
	}
	entry, err := refsEntry(&HeldRoots{Roots: roots, Prev: held}, refs)
	if err != nil {
		return err
	}
	return e.a.moveRootsLocked(ctx, []*block.PutBatchEntry{entry}, block.NamedRoot{Name: RootBackup, Ref: entry.Ref, RequireHeld: true})
}

// writeBackupRows commits id's rows as move changes them.
func (e *Engine) writeBackupRows(ctx context.Context, id string, head *BackupHead, move backupMove) error {
	// Encode the row before opening the store.
	var data []byte
	if move == backupPin || move == backupPublish {
		var err error
		data, err = (&HeldRoots{Roots: head.Roots()}).MarshalVT()
		if err != nil {
			return err
		}
	}
	pinKey := append(slices.Clone(backupPinPrefix), id...)
	publishedKey := append(slices.Clone(backupPublishedPrefix), id...)

	// Set or delete the rows in one transaction.
	store, release, err := e.a.so.AccessLocalStateStore(ctx, backupStoreID, nil)
	if err != nil {
		return err
	}
	defer release()
	open := func(ctx context.Context) (kvtx.Tx, error) { return store.NewTransaction(ctx, true) }
	return kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
		switch move {
		case backupPin:
			return tx.Set(ctx, pinKey, data)
		case backupPublish:
			if err := tx.Set(ctx, publishedKey, data); err != nil {
				return err
			}
			return tx.Delete(ctx, pinKey)
		case backupUnpin:
			return tx.Delete(ctx, pinKey)
		default:
			if err := tx.Delete(ctx, publishedKey); err != nil {
				return err
			}
			return tx.Delete(ctx, pinKey)
		}
	})
}

// compactBackupHold moves the backup root onto one block holding exactly the
// roots the rows name, or releases it when no row names one. The caller holds
// backupMtx.
func (e *Engine) compactBackupHold(ctx context.Context) error {
	// Read the rows' roots outside the root lock.
	roots, err := e.readBackupRoots(ctx)
	if err != nil {
		return err
	}
	if len(roots) == 0 {
		return e.a.moveRoots(ctx, nil, block.NamedRoot{Name: RootBackup})
	}

	// Hold them under one block, which the held chain keeps until the move.
	entry, err := refsEntry(&HeldRoots{Roots: roots}, roots)
	if err != nil {
		return err
	}
	return e.a.moveRoots(ctx, []*block.PutBatchEntry{entry}, block.NamedRoot{Name: RootBackup, Ref: entry.Ref, RequireHeld: true})
}

// readBackupRoots returns the roots every pin and published row names, once
// each. The rows are one per backup of this Space on this device.
func (e *Engine) readBackupRoots(ctx context.Context) ([]*block.BlockRef, error) {
	// Open a read transaction on the rows.
	store, release, err := e.a.so.AccessLocalStateStore(ctx, backupStoreID, nil)
	if err != nil {
		return nil, err
	}
	defer release()
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Collect each row's roots.
	var roots []*block.BlockRef
	for _, prefix := range [][]byte{backupPinPrefix, backupPublishedPrefix} {
		if err := tx.ScanPrefix(ctx, prefix, func(_, data []byte) error {
			row := &HeldRoots{}
			if err := row.UnmarshalVT(data); err != nil {
				return err
			}
			roots = append(roots, row.GetRoots()...)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return dedupRefs(roots), nil
}
