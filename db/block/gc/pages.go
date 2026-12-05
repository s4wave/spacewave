package block_gc

import (
	"bytes"
	"context"
	"encoding/binary"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// Release and revive pages hold the children of a long list that a paged
// release or a paged revive has not reached yet, so each netting slice reads
// and writes a bounded part of the list.

// releasePageKey returns the key of release page page.
func (r *Records) releasePageKey(page uint64) []byte {
	return r.key(kindReleasePage, binary.BigEndian.AppendUint64(nil, page))
}

// putReleasePages writes children, sorted and distinct as a child list
// holds them, to release pages of releasePageChildren each.
func (r *Records) putReleasePages(ctx context.Context, children []*block.BlockRef) error {
	var page uint64
	for start := 0; start < len(children); start += releasePageChildren {
		end := min(start+releasePageChildren, len(children))
		if err := r.tx.Set(ctx, r.releasePageKey(page), EncodeChildren(children[start:end])); err != nil {
			return err
		}
		page++
	}
	return nil
}

// getReleasePage returns the children release page page holds, none when it
// is missing.
func (r *Records) getReleasePage(ctx context.Context, page uint64) ([]*block.BlockRef, error) {
	value, found, err := r.tx.Get(ctx, r.releasePageKey(page))
	if err != nil || !found {
		return nil, err
	}
	return DecodeChildren(value)
}

// deleteReleasePage deletes release page page.
func (r *Records) deleteReleasePage(ctx context.Context, page uint64) error {
	return r.tx.Delete(ctx, r.releasePageKey(page))
}

// Reviving reports whether a paged revive is in progress: the queue of
// revive pages is not empty.
func (x *LivenessState) Reviving() bool {
	return x.GetReviveNext() < x.GetReviveEnd()
}

// revivePageKey returns the key of revive page page.
func (r *Records) revivePageKey(page uint64) []byte {
	return r.key(kindRevivePage, binary.BigEndian.AppendUint64(nil, page))
}

// appendRevivePages appends children, block keys, to the queue of revive
// pages of state, which the caller writes, releasePageChildren to a page.
func (r *Records) appendRevivePages(ctx context.Context, state *LivenessState, children [][]byte) error {
	for start := 0; start < len(children); start += releasePageChildren {
		end := min(start+releasePageChildren, len(children))
		if err := r.tx.Set(ctx, r.revivePageKey(state.GetReviveEnd()), bytes.Join(children[start:end], nil)); err != nil {
			return err
		}
		state.ReviveEnd++
	}
	return nil
}

// getRevivePage returns the packed children of the head of the queue of
// revive pages of state, which must not be empty. A missing page is an
// error: its children may lack their holders, so every pass stops until a
// repair or an adoption.
func (r *Records) getRevivePage(ctx context.Context, state *LivenessState) ([]byte, error) {
	page := state.GetReviveNext()
	children, found, err := r.tx.Get(ctx, r.revivePageKey(page))
	if err == nil && !found {
		err = errors.Errorf("revive page %d of the queue up to %d is missing", page, state.GetReviveEnd())
	}
	return children, err
}

// setRevivePage rewrites the head of the queue of revive pages of state to
// the packed children left on it. Once none is left it deletes the page and
// takes it off the queue, and empties the queue to zero after its last page.
// The caller writes state.
func (r *Records) setRevivePage(ctx context.Context, state *LivenessState, children []byte) error {
	// Rewrite a page with children left.
	key := r.revivePageKey(state.GetReviveNext())
	if len(children) != 0 {
		return r.tx.Set(ctx, key, children)
	}

	// Take a finished page off the queue.
	if err := r.tx.Delete(ctx, key); err != nil {
		return err
	}
	if state.ReviveNext++; state.GetReviveNext() == state.GetReviveEnd() {
		state.ReviveNext, state.ReviveEnd = 0, 0
	}
	return nil
}

// scanReleasePending calls fn with each child of rel not moved yet, in block
// key order, from the release page holding its Next. Such a child still
// counts the freed block as a holder, as continueRelease describes.
func (r *Records) scanReleasePending(ctx context.Context, rel *Release, fn func(child *block.BlockRef) error) error {
	cur := newReleaseCursor(r, rel)
	for {
		child, err := cur.child(ctx)
		if err != nil || child == nil {
			return err
		}
		if err := fn(child); err != nil {
			return err
		}
		cur.next++
	}
}

// releaseCursor walks the children of a paged release not moved yet in block
// key order, the order of its block's child list, holding one release page
// at a time.
type releaseCursor struct {
	// rec are the liveness records it reads the pages from.
	rec *Records
	// rel is the release, nil when none is in progress.
	rel *Release
	// next is the position of the child at the cursor.
	next uint64
	// page holds the children of release page pageNo once read.
	page []*block.BlockRef
	// pageNo is the page page holds.
	pageNo uint64
}

// newReleaseCursor returns a cursor at the first child of rel not moved
// yet.
func newReleaseCursor(rec *Records, rel *Release) *releaseCursor {
	return &releaseCursor{rec: rec, rel: rel, next: rel.GetNext()}
}

// child returns the child at the cursor, or nil past the last one.
func (c *releaseCursor) child(ctx context.Context) (*block.BlockRef, error) {
	// Past the last child there is none.
	if c.next >= c.rel.GetChildren() {
		return nil, nil
	}

	// Read the page holding it, unless the cursor holds it already.
	no := c.next / releasePageChildren
	if c.page == nil || c.pageNo != no {
		page, err := c.rec.getReleasePage(ctx, no)
		if err != nil {
			return nil, err
		}
		c.page, c.pageNo = page, no
	}
	within := c.next % releasePageChildren
	if within >= uint64(len(c.page)) {
		return nil, errReleasePageMissing(c.rel, no)
	}
	return c.page[within], nil
}

// has reports whether the release references the block at key, moving the
// cursor past the children below it. Calls pass keys in ascending order, as
// ScanChildren yields them.
func (c *releaseCursor) has(ctx context.Context, key []byte) (bool, error) {
	for {
		child, err := c.child(ctx)
		if err != nil || child == nil {
			return false, err
		}
		switch cmp := bytes.Compare(BlockKey(child), key); {
		case cmp == 0:
			return true, nil
		case cmp > 0:
			return false, nil
		}
		c.next++
	}
}

// errReleasePageMissing reports that release page page of rel is missing or
// ends before the release's Next, naming its block, so an operator can find
// the damaged release. No child moves until a repair.
func errReleasePageMissing(rel *Release, page uint64) error {
	name := "a block of unknown key"
	if ref, _, err := ParseBlockKey(rel.GetBlock()); err == nil {
		name = ref.MarshalString()
	}
	return errors.Errorf("release of %s: page %d of its %d children is missing", name, page, rel.GetChildren())
}
