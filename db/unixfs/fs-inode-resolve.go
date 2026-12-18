package unixfs

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// accessInode retries the operation if the callback returns ErrReleased.
// caller must NOT hold rmtx.
// cb is called with rmtx UNLOCKED!
// cb may be nil.
func (i *fsInode) accessInode(ctx context.Context, cb accessInodeCb) error {
	// Track inode release errors while resolving its operations.
	var lastErr error
	handleErr := func(err error) error {
		// if err isn't ErrReleased, return err immediately.
		if err != unixfs_errors.ErrReleased {
			return err
		}

		// Prefer cancellation or a terminal inode error over another resolution attempt.
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = context.Canceled
		} else if relErr := i.releaseErr(); relErr != nil {
			err = relErr
		} else if i.parent != nil {
			if relErr := i.parent.releaseErr(); relErr != nil {
				err = relErr
			}
		}

		// if err isn't ErrReleased, return err immediately.
		if err != unixfs_errors.ErrReleased {
			return err
		}

		// return nil to indicate retry
		lastErr = err
		return nil
	}

	// Resolve the inode operations and run the requested callback.
	for range fsInodeTries {
		isRel, relErr := i.checkReleasedWithErr()
		if isRel {
			if relErr != nil {
				return relErr
			}
			return unixfs_errors.ErrReleased
		}

		// resolve the ops object
		opsCursor, ops, err := i.resolveOps(ctx)
		if err == nil && ops == nil {
			// try-again case
			continue
		}
		if err != nil {
			if herr := handleErr(err); herr != nil {
				return herr
			}
			continue
		}

		if cb == nil {
			return nil
		}

		err = cb(opsCursor, ops)
		if err != nil {
			if err == unixfs_errors.ErrReleased && !ops.CheckReleased() {
				return err
			}
			if herr := handleErr(err); herr != nil {
				return herr
			}
			continue
		}

		return nil
	}

	// Preserve the terminal resolution error when one was recorded.
	if lastErr != nil && lastErr != unixfs_errors.ErrReleased {
		return lastErr
	}

	return unixfs_errors.ErrInodeUnresolvable
}

// resolveOps resolves the inode operations.
// low-level op used by accessInode, use accessInode instead.
// caller must NOT hold rmtx.
// returns with rmtx UNLOCKED.
// may return errors.
func (i *fsInode) resolveOps(ctx context.Context) (FSCursor, FSCursorOps, error) {
	// Fast path: a resolved, live ops object needs only the read lock, so
	// concurrent accesses to one inode do not serialize. fsOps and fsCursors
	// change only under the write lock.
	rrel, err := i.rmtx.Lock(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	if fsOps := i.fsOps; fsOps != nil && !fsOps.CheckReleased() {
		cursor := i.fsCursors[len(i.fsCursors)-1]
		rrel()
		return cursor, fsOps, nil
	}
	rrel()

	// Slow path: lock rmtx to clear released ops or resolve them.
	rel, err := i.rmtx.Lock(ctx, true)
	if err != nil {
		return nil, nil, err
	}

	// note: it's ok to call rel() multiple times.
	defer rel()

	// check current ops object
	if fsOps := i.fsOps; fsOps != nil {
		if !fsOps.CheckReleased() {
			cursor := i.fsCursors[len(i.fsCursors)-1]
			return cursor, fsOps, nil
		} else {
			i.fsOps = nil
		}
	}

	// Fetch fsOps.
	// check if there is an existing fetch op and subscribe to it if so
	fsWait := i.fsWait
	if fsWait != nil {
		// Check if fsWait was already closed (finished).
		select {
		case <-fsWait:
			fsWait = nil
		default:
		}
	}

	// Wait for an existing inode resolution before starting another.
	waiting := fsWait != nil
	if waiting {
		// unlock rmtx for now
		rel()

		// wait for other resolve process to complete
		// then return the "try again" signal (nil, nil)
		select {
		case <-ctx.Done():
			return nil, nil, context.Canceled
		case <-fsWait:
			return nil, nil, nil
		}
	}

	// Perform the lookup
	fsWait = make(chan struct{})
	i.fsWait = fsWait

	// expects mtx to be locked on entry & released on exit.
	resolveErr := i.resolveOpsRoutineLocked(ctx, fsWait, rel)

	// note: rmtx is unlocked by resolveOpsRoutineLocked
	// return context.Canceled if context was canceled
	if ctx.Err() != nil {
		return nil, nil, context.Canceled
	}

	// A walk that ran out of tries fails this call and not the inode.
	if resolveErr != nil {
		return nil, nil, resolveErr
	}

	// return try-again signal otherwise
	return nil, nil, nil
}

// resolveOpsRoutineLocked is a separate goroutine to resolve the fsOps.
// rmtx must be held by caller.
// returns with rmtx UNLOCKED.
// should be called only by resolveOps.
//
// It returns ErrInodeUnresolvable when the walk ran out of tries, or its parent
// did, without publishing anything: the parent may hand out released cursors
// for a while, as it does during a rename, so the inode stays unresolved and
// the next access walks again with a fresh budget, instead of failing every
// later access. It returns nil when it published, found the inode released, or
// the caller was canceled. A terminal error releases the inode and is not
// returned, since the next access reads it from the inode.
func (i *fsInode) resolveOpsRoutineLocked(ctx context.Context, fsWait chan struct{}, rel func()) error {
	// Retain the parent location and publish completion of this resolution.
	iparent, iname := i.parent, i.name

	// when returning indicate the resolution finished
	defer close(fsWait)

	// note: rmtx is already locked by the caller.
	// if the fsOps already exists and is not released, return.
	if fsOps := i.fsOps; fsOps != nil {
		if fsOps.CheckReleased() {
			i.fsOps = nil
		} else {
			// job done: i.fsOps is set and not released
			return nil
		}
	}

	// Drop the released cursors and those above them, releasing each: a
	// cursor may report released before it has freed what it holds.
	cursorStack := i.fsCursors
	for i, v := range slices.Backward(cursorStack) {
		prevCursor := v
		if prevCursor.CheckReleased() {
			cursorStack = cursorStack[:i]
		}
	}
	for _, v := range slices.Backward(i.fsCursors[len(cursorStack):]) {
		v.Release()
	}
	i.fsCursors = cursorStack
	cursorStack = slices.Clone(cursorStack)

	// The cursors below owned are the inode's; this attempt pushes the ones
	// above it and releases them unless it publishes the stack. A root inode
	// cannot rebuild its own cursors, so the attempt never releases those.
	owned := len(cursorStack)
	releaseCreated := func() {
		for _, v := range slices.Backward(cursorStack[owned:]) {
			v.Release()
		}
	}

	// popReleased drops and releases a cursor that reported ErrReleased from
	// the top of the stack. The caller clears the error: an emptied stack
	// resolves the inode again through its parent's Lookup instead of failing
	// it. The stack is the walk's own clone, so clearing the slot does not
	// touch the inode's cursors.
	popReleased := func() {
		cursorStack[len(cursorStack)-1].Release()
		cursorStack[len(cursorStack)-1] = nil
		cursorStack = cursorStack[:len(cursorStack)-1]
		owned = min(owned, len(cursorStack))
	}

	// unlock rmtx
	rel()

	// Resolving the fsOps may take several tries, each a pass that may look
	// the inode up again. Bound the passes and stop on cancellation: a
	// parent that keeps returning released cursors must not spin forever.
	var fsOps FSCursorOps
	var err error
	for range fsInodeTries {
		if ctx.Err() != nil {
			err = context.Canceled
			break
		}

		// if there are 0 cursors remaining use lookup to get the first one
		if len(cursorStack) == 0 {
			// wait for the parent to be resolved
			if iparent != nil {
				err = iparent.accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
					// lookup this dirent
					iCursor, err := ops.Lookup(ctx, iname)
					if err == nil && iCursor == nil {
						err = unixfs_errors.ErrNotExist
					}
					if err != nil {
						return err
					}

					// push the cursor
					cursorStack = append(cursorStack, iCursor)
					return nil
				})
			} else {
				// this cursor is released and there's no parent.
				// return ErrInodeUnresolvable
				err = errors.Wrap(unixfs_errors.ErrInodeUnresolvable, "no parent inode")
			}
			if err != nil {
				// error fetching parent cursors.
				// a canceled caller learns nothing about the inode: leave it
				// for the next caller to resolve.
				// otherwise lock rmtx and release this inode + all children
				if ctx.Err() != nil {
					releaseCreated()
					return nil
				}

				// a live parent that ran out of tries fails this call only.
				if iparent != nil && errors.Is(err, unixfs_errors.ErrInodeUnresolvable) && !iparent.checkReleased() {
					releaseCreated()
					return unixfs_errors.ErrInodeUnresolvable
				}
				if rel, relErr := i.rmtx.Lock(ctx, true); relErr == nil {
					i.releaseWithChildrenLocked(err)
					i.fsWait = nil
					rel()
				}
				return nil
			}
		}

		// resolve the proxies as needed
		for len(cursorStack) != 0 {
			// A released inode never takes this attempt's cursors.
			if i.checkReleased() {
				releaseCreated()
				return nil
			}

			next := cursorStack[len(cursorStack)-1]
			var pcursor FSCursor
			pcursor, err = next.GetProxyCursor(ctx)
			if err != nil {
				if err != unixfs_errors.ErrReleased {
					break
				}
				popReleased()
				err = nil
				continue
			}
			if pcursor != nil {
				cursorStack = append(cursorStack, pcursor)
				continue
			}

			// no more proxies: return the ops
			fsOps, err = next.GetCursorOps(ctx)
			if err == nil && fsOps == nil {
				err = unixfs_errors.ErrNotExist
			}
			if err != nil {
				if err != unixfs_errors.ErrReleased {
					break
				}
				popReleased()
				err = nil
				continue
			}

			// done
			break
		}

		// if resolution returned an error, exit now.
		if err != nil {
			break
		}

		// if fsOps is set and not released, resolution is done.
		if fsOps != nil && !fsOps.CheckReleased() {
			break
		}

		// otherwise try again
		fsOps = nil
	}

	// A caller canceled mid-resolution learns nothing about the inode: release
	// the cursors this attempt created and leave the inode for the next caller
	// to resolve. Publishing the cancellation would fail every later access.
	if ctx.Err() != nil && (err != nil || fsOps == nil) {
		releaseCreated()
		return nil
	}

	// Every pass found only released cursors or ops: the parent has not
	// settled. Fail this call and leave the inode for the next to resolve.
	if err == nil && fsOps == nil {
		releaseCreated()
		return unixfs_errors.ErrInodeUnresolvable
	}

	// err is set if anything failed.
	rel, relErr := i.rmtx.Lock(ctx, true)
	if relErr != nil {
		// context canceled
		// Release the created cursors to prevent leaks.
		releaseCreated()
		return nil
	}
	defer rel()

	// A release during the walk freed only the cursors the inode held then;
	// the released inode never takes this attempt's cursors.
	if i.checkReleased() {
		releaseCreated()
		return nil
	}

	// Publish the resolved cursors and operations under the inode lock.
	i.fsCursors, i.fsOps, i.fsWait = cursorStack, fsOps, nil
	if err != nil {
		i.releaseWithChildrenLocked(err)
	}
	return nil
}
