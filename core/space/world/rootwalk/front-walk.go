package rootwalk

import (
	"context"
	"reflect"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/byteslice"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/block/refscan"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world/refwalk"
	"github.com/sirupsen/logrus"
)

// frontWalkMore is the non-nil FrontProof.Next sentinel signaling that more
// Spaces or nodes remain in the active online front walk pass.
var frontWalkMore = []byte{1}

// byteSliceTypeName matches refwalk.TypeName(reflect.TypeFor[*byteslice.ByteSlice]())
// so frontVisited can skip already-marked raw leaf chunks without reading bytes.
var byteSliceTypeName = refwalk.TypeName(reflect.TypeFor[*byteslice.ByteSlice]())

// OpenFrontWalker builds a resumable online FrontWalkFunc over the Spaces in
// list that carry saved replay cursors. It walks each Space's named roots,
// Worlds, and payloads in bounded time slices via rootwalk.Session, verifying
// lists that blind AEAD byte-proving cannot decode (such as unencrypted gzip
// plugin manifests/blobs, plain-proto root blocks, and per-object transforms)
// and demoting typed held-only edges on format 13 stores.
//
// It returns nil when list holds no Space with a readable World replay cursor.
func OpenFrontWalker(
	ctx context.Context,
	le *logrus.Entry,
	blocks block.StoreOps,
	stored block_gc.StoredBlockReader,
	list *sobject.SharedObjectList,
	lookup refwalk.LookupBlockType,
	cursors func(ctx context.Context, id string) (kvtx.Store, error),
	getRoot func(ctx context.Context, spaceID, name string) (*block.BlockRef, error),
	publishedRoot string,
) (block_gc.FrontWalkFunc, error) {
	// Collect every Space in list that has a readable World replay cursor.
	var spaces []Space
	for _, entry := range list.GetSharedObjects() {
		id := entry.GetRef().GetProviderResourceRef().GetId()
		store, err := cursors(ctx, id)
		if err != nil {
			return nil, err
		}
		cursor, err := space_world.ReadReplayCursor(ctx, store)
		if err != nil {
			continue
		}
		if cursor.World().GetEmpty() {
			continue
		}
		spaceID := id
		spaces = append(spaces, Space{
			World: cursor.World(),
			GetRoot: func(ctx context.Context, name string) (*block.BlockRef, error) {
				return getRoot(ctx, spaceID, name)
			},
			RootBlocks:    blocks,
			Cursor:        cursor,
			PublishedRoot: publishedRoot,
		})
	}
	if len(spaces) == 0 {
		return nil, nil
	}
	return OpenFrontWalkerSpaces(le, blocks, stored, lookup, spaces), nil
}

// OpenFrontWalkerSpaces builds a resumable online FrontWalkFunc over the
// pre-resolved Spaces in spaces. Returns nil when spaces is empty.
func OpenFrontWalkerSpaces(
	le *logrus.Entry,
	blocks block.StoreOps,
	stored block_gc.StoredBlockReader,
	lookup refwalk.LookupBlockType,
	spaces []Space,
) block_gc.FrontWalkFunc {
	// Skip creating a walker when no Spaces are present.
	if len(spaces) == 0 {
		return nil
	}

	// Build one shared Walker with marked-leaf skipping across all Spaces.
	vis := &frontVisited{mem: refwalk.NewMemVisited()}
	walker := refwalk.NewWalker(le, blocks, lookup)
	walker.ScanUntyped()
	walker.VisitIn(vis)

	// Return a stateful slice runner that releases the Walker's World type
	// snapshot at the end of every slice so s4db checkpoints never stall.
	state := &frontWalkState{
		walker: walker,
		vis:    vis,
		blocks: blocks,
		stored: stored,
		spaces: spaces,
	}
	return state.step
}

// frontWalkState holds the resumable state of one online front walk pass.
type frontWalkState struct {
	walker     *refwalk.Walker
	vis        *frontVisited
	blocks     block.StoreOps
	curBlocks  block.StoreOps
	stored     block_gc.StoredBlockReader
	spaces     []Space
	spaceIdx   int
	session    *Session
	curRebuild *block_gc.ListRebuild
	curRead    uint64
}

// concurrentSnapshotOpener is implemented by stores whose read scopes can stay
// pinned across a bounded Stage 2 slice alongside MarkedBatch and ListRebuild
// writes without risking nested-transaction deadlock.
type concurrentSnapshotOpener interface {
	// SupportsConcurrentSnapshots reports whether read scopes may remain open
	// alongside concurrent reads and writes without deadlock.
	SupportsConcurrentSnapshots() bool
}

// markedBatchReader is optionally implemented by a slice-scoped block reader
// that can answer kindChildren verifier-mark queries from its pinned read
// snapshot, sharing the slice's background block cache.
type markedBatchReader interface {
	// MarkedBatch reports which blocks in refs carry the current verifier mark.
	MarkedBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error)
}

// visitor returns the rootwalk.Visitor bound to s.curRebuild and s.curRead so
// a Session resumed across slices always verifies into the active slice's
// ListRebuild.
func (s *frontWalkState) visitor() Visitor {
	return Visitor{
		Root:   s.visitRoot,
		Blocks: s.visitBlocks,
	}
}

// visitRoot verifies one decoded named-root block into the active rebuild.
func (s *frontWalkState) visitRoot(ctx context.Context, rb RootBlock) error {
	if !rb.Found || rb.DecodeErr != nil {
		return nil
	}
	s.curRead++
	return s.curRebuild.VerifyEdgesAs(ctx, rb.Ref, rb.Refs, nil, nil, rb.Type)
}

// visitBlocks verifies each decoded block in batch into the active rebuild.
func (s *frontWalkState) visitBlocks(ctx context.Context, batch []refwalk.Visit) error {
	for _, rd := range batch {
		// Skip absent, unsure, or undecodable blocks.
		if !rd.Found || rd.Unsure || rd.DecodeErr != nil {
			continue
		}
		s.curRead++

		// Read the stored child list when needed to verify an untyped scan,
		// reusing the list already fetched with the block when blocks and
		// stored are the same store.
		var list []*block.BlockRef
		var hasList bool
		if rd.Node.Untyped != "" && s.stored != nil {
			if rd.HasStored && sameStore(s.blocks, s.stored) {
				list, hasList = rd.StoredRefs, rd.RefsSource.Recorded()
			} else {
				sb, err := s.stored.GetStoredBlock(ctx, rd.Node.Ref)
				if err != nil {
					return err
				}
				if sb == nil {
					continue
				}
				list, hasList = sb.Refs, sb.RefsSource.Recorded()
			}
		}

		// Compute the verified walk, held, and scanned-extra edges.
		known := func(context.Context, refscan.Hit) (bool, error) { return false, nil }
		proof, err := refwalk.VerifyBlockRefs(ctx, rd, list, hasList, known)
		if err != nil {
			return err
		}
		if proof.Cause != "" {
			continue
		}
		if rd.Node.Untyped != "" && len(proof.Refs) != 0 && s.curBlocks != nil {
			walk, held, err := refwalk.PartitionAbsentRefs(ctx, proof.Refs, s.curBlocks.GetBlockExistsBatch, nil)
			if err != nil {
				return err
			}
			proof.Refs = walk
			proof.Held = append(proof.Held, held...)
		}

		// Record the verified edges into the active slice's ListRebuild.
		typ := ""
		if rd.Node.Ctor != nil {
			typ = reflect.TypeOf(rd.Node.Ctor()).String()
		}
		if err := s.curRebuild.VerifyEdgesAs(ctx, rd.Node.Ref, proof.Refs, proof.Held, proof.Named, typ); err != nil {
			return err
		}
	}
	return nil
}

// step advances the online front walk up to budget, flushes verified lists
// through rebuild, and returns the slice's proof tally.
func (s *frontWalkState) step(ctx context.Context, rebuild *block_gc.ListRebuild, budget time.Duration) (block_gc.FrontProof, error) {
	// Pin one bounded read snapshot across this slice when the underlying store
	// supports concurrent snapshots, releasing it before rebuild.Flush and
	// before step returns so no snapshot or cache ever spans slices.
	activeBlocks := s.blocks
	var releaseScope func()
	if capStore, ok := s.blocks.(concurrentSnapshotOpener); ok && capStore.SupportsConcurrentSnapshots() {
		scoped, release, err := s.blocks.BeginReadOperation(ctx)
		if err != nil {
			return block_gc.FrontProof{}, err
		}
		activeBlocks = scoped
		releaseScope = release
		s.walker.SetStore(scoped)
	}
	scopeReleased := false
	endScope := func() {
		// Close the walker's type snapshot and release the slice read scope once.
		if scopeReleased {
			return
		}
		scopeReleased = true
		s.vis.marked = nil
		s.walker.Close()
		if releaseScope != nil {
			s.walker.SetStore(s.blocks)
			releaseScope()
		}
		s.curBlocks = nil
	}
	defer endScope()

	// Bind this slice's rebuild, pinned mark reader (when blocks and stored
	// share the same Volume), and active block view.
	s.vis.rebuild = rebuild
	if sameStore(s.blocks, s.stored) {
		if mr, ok := activeBlocks.(markedBatchReader); ok {
			s.vis.marked = mr
		}
	}
	s.curRebuild = rebuild
	s.curBlocks = activeBlocks
	s.curRead = 0
	defer func() {
		s.vis.rebuild = nil
		s.curRebuild = nil
	}()

	// Step through Spaces until budget expires (after at least one step) or
	// every Space finishes.
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	vis := s.visitor()
	stepped := false
	for s.spaceIdx < len(s.spaces) {
		if err := ctx.Err(); err != nil {
			return block_gc.FrontProof{}, err
		}
		if s.session == nil {
			s.session = NewSession(s.walker, s.spaces[s.spaceIdx], vis)
		}
		var rem time.Duration
		if !deadline.IsZero() {
			rem = time.Until(deadline)
			if rem <= 0 {
				if stepped {
					break
				}
				rem = time.Nanosecond
			}
		}
		stepped = true
		done, err := s.session.Step(ctx, rem)
		if err != nil {
			return block_gc.FrontProof{}, err
		}
		if !done {
			break
		}
		s.session = nil
		s.spaceIdx++
	}

	// Release the slice's pinned read snapshot before flushing verified lists.
	endScope()

	// Flush this slice's verified lists and report progress. Release the
	// accumulated visited set once every Space in the pass has finished.
	flushed, err := rebuild.Flush(ctx)
	if err != nil {
		return block_gc.FrontProof{}, err
	}
	var next []byte
	if s.spaceIdx < len(s.spaces) {
		next = frontWalkMore
	} else {
		s.vis.mem = refwalk.NewMemVisited()
	}
	return block_gc.FrontProof{
		Read:    s.curRead,
		Proved:  flushed.Verified,
		Rebuild: flushed,
		Next:    next,
	}, nil
}

// frontVisited skips blocks already finished in this pass and already-marked
// raw ByteSlice leaf chunks (which by definition carry neither walk nor held
// refs and never have children or short lists to repair).
type frontVisited struct {
	mem     *refwalk.MemVisited
	rebuild *block_gc.ListRebuild
	marked  markedBatchReader
}

// Finished reports which keys in keys can be skipped by the online front walk.
func (v *frontVisited) Finished(ctx context.Context, keys []refwalk.VisitKey) ([]bool, error) {
	// Check the in-memory pass set first.
	done, err := v.mem.Finished(ctx, keys)
	if err != nil || v.rebuild == nil {
		return done, err
	}

	// Batch-check liveness marks only for unvisited ByteSlice leaves.
	var checkIdx []int
	var checkRefs []*block.BlockRef
	for i, k := range keys {
		if done[i] || k.Type != byteSliceTypeName {
			continue
		}
		checkIdx = append(checkIdx, i)
		checkRefs = append(checkRefs, k.Ref)
	}
	if len(checkRefs) == 0 {
		return done, nil
	}

	// Skip ByteSlice chunks whose stored child list is already marked, reusing
	// the slice's pinned read snapshot when available.
	var marked []bool
	if v.marked != nil {
		marked, err = v.marked.MarkedBatch(ctx, checkRefs)
	} else {
		marked, err = v.rebuild.MarkedBatch(ctx, checkRefs)
	}
	if err != nil {
		return nil, err
	}
	for j, i := range checkIdx {
		if marked[j] {
			done[i] = true
		}
	}
	return done, nil
}

// Finish records key as visited in this pass's in-memory set.
func (v *frontVisited) Finish(ctx context.Context, key refwalk.VisitKey) error {
	return v.mem.Finish(ctx, key)
}

// Reached reports whether ref was already walked typed or scanned in this pass.
func (v *frontVisited) Reached(ctx context.Context, ref *block.BlockRef) (typed, scanned bool, err error) {
	return v.mem.Reached(ctx, ref)
}

// sameStore reports whether blocks and stored refer to the exact same store
// instance, returning false for nil or non-comparable concrete types.
func sameStore(blocks block.StoreOps, stored block_gc.StoredBlockReader) bool {
	if blocks == nil || stored == nil {
		return false
	}
	tb, ts := reflect.TypeOf(blocks), reflect.TypeOf(stored)
	if tb != ts || !tb.Comparable() {
		return false
	}
	return any(blocks) == any(stored)
}
