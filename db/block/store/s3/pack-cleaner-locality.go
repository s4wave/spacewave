//go:build !tinygo

package block_store_s3

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/writer"
	"github.com/sirupsen/logrus"
)

// selectScatteredPack streams the l/ rows and returns the registered,
// non-faulted pack with the largest external structure spread (>= 1), or ""
// when none is scattered.
func (s *PackStore) selectScatteredPack(ctx context.Context) (string, uint32, error) {
	// Stream l/ rows once without holding an in-memory copy of the table.
	var bestID string
	var bestSpread uint32
	err := s.index.scanLiveRows(ctx, func(id string, row liveRow) {
		if row.spread == 0 || row.live == 0 {
			return
		}
		if state, known := s.index.heldState(id); !known || state != PackRegistered || s.cleaner.faulted(id) {
			return
		}
		if row.spread > bestSpread || (row.spread == bestSpread && (bestID == "" || id < bestID)) {
			bestID, bestSpread = id, row.spread
		}
	})
	return bestID, bestSpread, err
}

// regroupScattered picks the most scattered pack and copies its top structure
// subtrees (non-leaf blocks only) in graph order into one output pack via
// writer.PackGraph. Old copies remain dead for normal liveness cleaning.
func (s *PackStore) regroupScattered(ctx context.Context, live liveFunc, now time.Time) error {
	// Require a Volume child-list source and remaining daily copy budget.
	children := s.cleaner.childListLookup()
	if children == nil || s.cleaner.budgetRemaining(now) == 0 {
		return nil
	}
	packID, spread, err := s.selectScatteredPack(ctx)
	if err != nil || packID == "" {
		return err
	}

	// Collect the pack's live structure blocks and find its top roots.
	topRoots, err := s.packTopStructure(ctx, packID, live, children)
	if err != nil {
		var fault *packFault
		if errors.As(err, &fault) {
			s.noteFault(packID, err)
			return nil
		}
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if len(topRoots) == 0 {
		return s.index.clearLiveSpread(ctx, packID)
	}

	// Walk depth-first through child lists, taking only structure blocks.
	refs, err := s.walkStructureSubtrees(ctx, topRoots, children)
	if err != nil {
		return err
	}
	if len(refs) == 0 {
		return s.index.clearLiveSpread(ctx, packID)
	}

	// Skip regrouping if the structure blocks already live in a single pack.
	distinctPacks, err := s.countStructurePacks(ctx, refs)
	if err != nil {
		return err
	}
	if distinctPacks < 2 {
		return s.index.clearLiveSpread(ctx, packID)
	}

	// Filter to tracked blocks and copy them into one graph-ordered pack.
	batch, err := s.readStructureBlocks(ctx, refs, live, now)
	if err != nil {
		return err
	}
	if len(batch) == 0 {
		return s.index.clearLiveSpread(ctx, packID)
	}
	if err := s.writeStructureBatch(ctx, batch); err != nil {
		return err
	}
	if err := s.index.clearLiveSpread(ctx, packID); err != nil {
		return err
	}
	s.le.WithFields(logrus.Fields{
		"pack":   packID,
		"spread": spread,
		"blocks": len(batch),
	}).Info("pack cleaner: regrouped scattered structure into one pack")
	return nil
}

// packTopStructure returns the live structure blocks of packID that no other
// block in packID names as a child.
func (s *PackStore) packTopStructure(
	ctx context.Context,
	packID string,
	live liveFunc,
	children childListFunc,
) ([]*block.BlockRef, error) {
	// Recheck the pack's live entries from its tail.
	liveEntries, _, _, err := s.recheckVictim(ctx, packID, live)
	if err != nil || len(liveEntries) == 0 {
		return nil, err
	}

	// Record all keys in packID and find structure blocks and internal children.
	inPack := make(map[string]struct{}, len(liveEntries))
	refs := make([]*block.BlockRef, len(liveEntries))
	for i, ie := range liveEntries {
		h, err := packfile.ParseBlockKey(ie.GetKey())
		if err != nil {
			return nil, err
		}
		refs[i] = block.NewBlockRef(h)
		inPack[refs[i].MarshalString()] = struct{}{}
	}

	// Mark internal children and collect structure blocks.
	namedInPack := make(map[string]struct{})
	var structRefs []*block.BlockRef
	for _, ref := range refs {
		kids, src, err := children(ctx, ref)
		if err != nil {
			return nil, err
		}
		if src == block.RefsUnknown || len(kids) == 0 {
			continue
		}
		structRefs = append(structRefs, ref)
		for _, kid := range kids {
			ks := kid.MarshalString()
			if _, ok := inPack[ks]; ok {
				namedInPack[ks] = struct{}{}
			}
		}
	}

	// Return structure blocks not named by another block in packID.
	var tops []*block.BlockRef
	for _, ref := range structRefs {
		if _, named := namedInPack[ref.MarshalString()]; !named {
			tops = append(tops, ref)
		}
	}
	if len(tops) == 0 {
		return structRefs, nil
	}
	return tops, nil
}

// walkStructureSubtrees walks depth-first from roots through child lists,
// keeping only blocks with a non-empty child list up to the output pack budget.
func (s *PackStore) walkStructureSubtrees(
	ctx context.Context,
	roots []*block.BlockRef,
	children childListFunc,
) ([]*block.BlockRef, error) {
	// Bound the walk by the cleaner's output block cap.
	maxBlocks := int(writer.DefaultMaxBlocksPerPack)
	visited := make(map[string]struct{}, len(roots))
	stack := make([]*block.BlockRef, 0, len(roots))
	for _, root := range slices.Backward(roots) {
		stack = append(stack, root)
	}

	// Traverse depth-first, recording only non-leaf structure blocks.
	var out []*block.BlockRef
	for len(stack) > 0 && len(out) < maxBlocks {
		ref := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		key := ref.MarshalString()
		if _, seen := visited[key]; seen {
			continue
		}
		visited[key] = struct{}{}

		kids, src, err := children(ctx, ref)
		if err != nil {
			return nil, err
		}
		if src == block.RefsUnknown || len(kids) == 0 {
			continue
		}
		out = append(out, ref)
		for _, kid := range slices.Backward(kids) {
			if _, seen := visited[kid.MarshalString()]; !seen {
				stack = append(stack, kid)
			}
		}
	}
	return out, nil
}

// countStructurePacks returns the number of distinct packs currently holding
// refs according to their h rows.
func (s *PackStore) countStructurePacks(ctx context.Context, refs []*block.BlockRef) (int, error) {
	// Read h rows in one snapshot and count distinct pack numbers.
	packs := make(map[uint32]struct{})
	err := s.index.readRows(ctx, refs, func(_ int, v hashValue) {
		packs[v.num] = struct{}{}
	})
	return len(packs), err
}

// readStructureBlocks verifies refs with live and reads each surviving block
// in the background class, paced and charged against the daily copy budget.
func (s *PackStore) readStructureBlocks(
	ctx context.Context,
	refs []*block.BlockRef,
	live liveFunc,
	now time.Time,
) (map[string]*block.StoredBlock, error) {
	// Ask the collector which structure refs are still tracked.
	alive, err := live(ctx, refs)
	if err != nil {
		return nil, err
	}
	if len(alive) != len(refs) {
		return nil, errors.Errorf("live returned %d results for %d blocks", len(alive), len(refs))
	}

	// Read each tracked block up to the output pack byte budget.
	maxBytes := uint64(s.maxPackBytes) //nolint:gosec // maxPackBytes is positive.
	target := s.cleaner.outputTargetBytes
	if target == 0 || target > maxBytes {
		target = maxBytes
	}
	out := make(map[string]*block.StoredBlock, len(refs))
	var totalBytes uint64
	for i, ref := range refs {
		if !alive[i] {
			continue
		}
		if s.cleaner.budgetRemaining(now) == 0 || (len(out) > 0 && totalBytes >= target) {
			break
		}
		if err := s.cleaner.paceRequest(ctx); err != nil {
			return nil, err
		}
		sb, err := s.GetStoredBlock(ctx, ref)
		s.cleaner.noteRequestResult(err)
		if err != nil {
			return nil, errors.Wrap(err, "read structure block for regroup")
		}
		if sb == nil {
			continue
		}
		s.cleaner.chargeCopyBytes(now, uint64(len(sb.Data)))
		totalBytes += uint64(len(sb.Data))
		k := string(packfile.BlockKey(ref.GetHash()))
		out[k] = preferBlock(out[k], sb)
	}
	return out, nil
}

// writeStructureBatch writes the regrouped structure blocks into one or more
// graph-ordered output packs through writer.PackGraph.
func (s *PackStore) writeStructureBatch(ctx context.Context, batch map[string]*block.StoredBlock) error {
	// Collect keys in deterministic order and flush through writeGraphPack.
	keys := make([]string, 0, len(batch))
	for k := range batch {
		keys = append(keys, k)
	}
	i := 0
	for i < len(keys) {
		if err := s.cleaner.paceRequest(ctx); err != nil {
			return err
		}
		entry, nextIdx, err := s.writeGraphPack(ctx, keys, batch, i)
		s.cleaner.noteRequestResult(err)
		if err != nil {
			return errors.Wrap(err, "pack cleaner: write regrouped structure pack")
		}
		if entry != nil {
			s.published(entry)
		}
		i = nextIdx
	}
	return nil
}
