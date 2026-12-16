package world_block

import (
	"context"
	"encoding/binary"
	"io"
	"slices"
	"strconv"

	"github.com/aperturerobotics/cayley/graph"
	cayley_kv "github.com/aperturerobotics/cayley/graph/kv"
	"github.com/aperturerobotics/cayley/graph/proto"
	"github.com/aperturerobotics/cayley/graph/refs"
	cayley_hkv "github.com/aperturerobotics/cayley/kv"
	cayley_flat "github.com/aperturerobotics/cayley/kv/flat"
	cayley_opts "github.com/aperturerobotics/cayley/kv/options"
	"github.com/aperturerobotics/cayley/quad"
	"github.com/aperturerobotics/cayley/quad/pquads"
	b58 "github.com/mr-tron/base58/base58"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_cayley_nodegraph "github.com/s4wave/spacewave/db/kvtx/cayley/nodegraph"
	kvtx_hidalgo "github.com/s4wave/spacewave/db/kvtx/hidalgo"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// typeListBatchSize bounds the postings buffered, across type boundaries,
// before one batched KV read resolves their liveness and subject IRIs. Each
// tree level of that read reaches the block store as one batch, so a larger
// chunk puts more nearby extents in one batch, which a remote pack store
// merges into one range request.
//
// The log keys of a large type's postings land on about one leaf block per
// two postings, spread over the whole log, so the gain grows slowly with the
// chunk: replaying a cold listing's misses against a 500 kB merge gap gives
// 1.45 blocks per request for leaf batches of 9.5k blocks (16384 postings),
// 1.57 for 76k blocks (131072 postings) and 1.70 for one batch of every miss.
// The larger chunk reads about 6% more range bytes. Its decoded leaf pages,
// at about 3 KiB each, hold some hundreds of MiB during the read.
var typeListBatchSize = 131072

// ObjectTypeProgress reports progress during ReadObjectTypes.
type ObjectTypeProgress struct {
	// TypeID is the last type whose postings were scanned, empty at start.
	TypeID string
	// TypesDone is the number of requested types scanned so far.
	TypesDone int
	// TypesTotal is the total number of requested types.
	TypesTotal int
	// TypesPresent is the number of requested types that exist in the graph.
	TypesPresent int
	// TypesFailed is the number of requested types whose listing hit missing blocks.
	TypesFailed int
	// Objects is the number of live typed objects resolved so far.
	Objects int
}

// ReadObjectTypes maps every live object of any type in typeIDs to its type ID
// using batched KV lookups and sequential index scans so remote stores resolve
// each tree level in merged range reads rather than one point lookup per object.
// Types whose listing hits unavailable blocks are returned sorted in failed;
// context cancellation and non-availability transport errors return an error.
func (t *WorldState) ReadObjectTypes(
	ctx context.Context,
	typeIDs []string,
	onProgress func(ObjectTypeProgress),
) (map[string]string, []string, error) {
	// Sort and deduplicate the requested types before opening the graph.
	sorted := slices.Clone(typeIDs)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	objects := make(map[string]string)
	if len(sorted) == 0 {
		return objects, nil, nil
	}

	// Hold one storage read operation across the whole type scan.
	ctx, graphHd, release, err := t.beginGraphRead(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, context.Cause(ctx)
		}
		if block.IsNotAvailable(err) {
			return objects, sorted, nil
		}
		return nil, nil, err
	}
	defer release()

	// Dispatch to the format's batched scanner.
	switch qs := graphHd.QuadStore.(type) {
	case *cayley_kv.QuadStore:
		return t.readObjectTypesCayleyKV(ctx, qs, sorted, objects, onProgress)
	case *kvtx_cayley_nodegraph.QuadStore:
		return t.readObjectTypesNodeGraph(ctx, qs, sorted, objects, onProgress)
	default:
		return t.readObjectTypesFallback(ctx, sorted, objects, onProgress)
	}
}

// kvTypePosting holds one index posting collected during a Cayley KV scan.
type kvTypePosting struct {
	// typeID is the requested object type.
	typeID string
	// subjID is the subject node primitive ID.
	subjID uint64
	// quadIDs are the link primitive IDs stored in the posting.
	quadIDs []uint64
}

// readObjectTypesCayleyKV reads all requested object types from a Cayley KV
// graph using one batched value lookup for every type, sequential ops-index
// scans, and combined batched log lookups for both liveness and subject IRIs.
func (t *WorldState) readObjectTypesCayleyKV(
	ctx context.Context,
	qs *cayley_kv.QuadStore,
	sorted []string,
	objects map[string]string,
	onProgress func(ObjectTypeProgress),
) (map[string]string, []string, error) {
	// Locate the complete reverse index; fall back if a custom layout lacks it.
	ind, ok := findCompleteOpsIndex(qs)
	if !ok {
		return t.readObjectTypesFallback(ctx, sorted, objects, onProgress)
	}

	// Open one flat-upgraded read transaction over the graph tree.
	hkv := cayley_flat.Upgrade(kvtx_hidalgo.NewKV(kvtx.NewTxStore(t.graphTree)))
	ftx, err := hkv.Tx(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	defer ftx.Close()

	// Resolve TypePred and all requested type IRIs in one batched KV lookup.
	lookupKeys := make([]cayley_hkv.Key, len(sorted)+1)
	lookupKeys[0] = cayleyValKey(world_types.TypePred)
	for i, typeID := range sorted {
		lookupKeys[i+1] = cayleyValKey(world_types.BuildTypeQuadValue(typeID))
	}
	vals, err := ftx.GetBatch(ctx, lookupKeys)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, context.Cause(ctx)
		}
		if block.IsNotAvailable(err) {
			return t.readObjectTypesFallback(ctx, sorted, objects, onProgress)
		}
		return nil, nil, err
	}

	// Stop immediately when the graph holds no type edges at all.
	predID := decodeUvarintValue(vals[0])
	if predID == 0 {
		reportTypeProgress(onProgress, "", len(sorted), len(sorted), 0, 0, 0)
		return objects, nil, nil
	}

	// Keep only types that exist in the graph.
	type typeEntry struct {
		typeID string
		nodeID uint64
	}
	present := make([]typeEntry, 0, len(sorted))
	for i, typeID := range sorted {
		if id := decodeUvarintValue(vals[i+1]); id != 0 {
			present = append(present, typeEntry{typeID: typeID, nodeID: id})
		}
	}
	if len(present) == 0 {
		reportTypeProgress(onProgress, "", len(sorted), len(sorted), 0, 0, 0)
		return objects, nil, nil
	}

	// Scan each present type's contiguous ops postings and flush combined log
	// lookups in large chunks so Okra merges remote block fetches.
	var (
		pending []kvTypePosting
		failed  []string
		failSet = make(map[string]struct{})
	)
	markFailed := func(typeID string) {
		if _, exists := failSet[typeID]; !exists {
			failSet[typeID] = struct{}{}
			failed = append(failed, typeID)
		}
	}
	flush := func() error {
		// Resolve the buffered chunk in one combined GetBatch.
		if len(pending) == 0 {
			return nil
		}
		err := resolveCayleyKVPostings(ctx, ftx, pending, objects)
		if err == nil {
			pending = pending[:0]
			return nil
		}
		if ctx.Err() != nil || !block.IsNotAvailable(err) {
			return err
		}

		// Isolate unavailable blocks per type so other types in the chunk survive.
		byType := groupKVPostingsByType(pending)
		pending = pending[:0]
		for _, typeID := range byType.order {
			perErr := resolveCayleyKVPostings(ctx, ftx, byType.groups[typeID], objects)
			if perErr == nil {
				continue
			}
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if !block.IsNotAvailable(perErr) {
				return perErr
			}
			markFailed(typeID)
		}
		return nil
	}

	// Walk each present type's posting prefix sequentially.
	for idx, entry := range present {
		pref := ind.Key([]uint64{entry.nodeID, predID})
		prefixLast := pref[len(pref)-1]
		it := ftx.Scan(ctx, cayley_opts.WithPrefixKV(pref))
		var scanErr error
		for it.Next(ctx) {
			key := it.Key()
			if len(key) != len(pref) || len(key[len(key)-1]) < len(prefixLast) {
				scanErr = errors.New("kv: unexpected ops index key shape")
				break
			}
			subjID, perr := parseBase62Uint64(key[len(key)-1][len(prefixLast):])
			if perr != nil {
				scanErr = perr
				break
			}
			quadIDs, perr := decodeVarintList(it.Val())
			if perr != nil {
				scanErr = perr
				break
			}
			pending = append(pending, kvTypePosting{typeID: entry.typeID, subjID: subjID, quadIDs: quadIDs})
			if len(pending) >= typeListBatchSize {
				if ferr := flush(); ferr != nil {
					it.Close()
					return nil, nil, ferr
				}
				reportTypeProgress(onProgress, entry.typeID, idx, len(sorted), len(present), len(failed), len(objects))
			}
		}
		if scanErr == nil {
			scanErr = it.Err()
		}
		it.Close()
		if scanErr != nil {
			if ctx.Err() != nil {
				return nil, nil, context.Cause(ctx)
			}
			if !block.IsNotAvailable(scanErr) {
				return nil, nil, scanErr
			}
			markFailed(entry.typeID)
		}
		reportTypeProgress(onProgress, entry.typeID, idx+1, len(sorted), len(present), len(failed), len(objects))
	}

	// Flush any remaining postings and report final counts.
	if err := flush(); err != nil {
		return nil, nil, err
	}
	slices.Sort(failed)
	reportTypeProgress(onProgress, "", len(sorted), len(sorted), len(present), len(failed), len(objects))
	return objects, failed, nil
}

// kvPostingGroups groups buffered postings by typeID in first-seen order.
type kvPostingGroups struct {
	// order preserves deterministic per-type processing order.
	order []string
	// groups maps typeID to its buffered postings.
	groups map[string][]kvTypePosting
}

// groupKVPostingsByType partitions postings by typeID.
func groupKVPostingsByType(postings []kvTypePosting) kvPostingGroups {
	g := kvPostingGroups{groups: make(map[string][]kvTypePosting)}
	for _, p := range postings {
		if _, ok := g.groups[p.typeID]; !ok {
			g.order = append(g.order, p.typeID)
		}
		g.groups[p.typeID] = append(g.groups[p.typeID], p)
	}
	return g
}

// resolveCayleyKVPostings resolves both quad liveness and subject IRIs for
// postings in one deduplicated GetBatch on Cayley KV's primitive log.
func resolveCayleyKVPostings(
	ctx context.Context,
	ftx cayley_hkv.Tx,
	postings []kvTypePosting,
	objects map[string]string,
) error {
	// Deduplicate all link and subject primitive IDs into one batch.
	idIndex := make(map[uint64]int, len(postings)*2)
	keys := make([]cayley_hkv.Key, 0, len(postings)*2)
	addID := func(id uint64) {
		if id == 0 {
			return
		}
		if _, ok := idIndex[id]; ok {
			return
		}
		idIndex[id] = len(keys)
		keys = append(keys, cayley_hkv.Key{[]byte("l"), []byte(strconv.FormatUint(id, 10))})
	}
	for _, p := range postings {
		addID(p.subjID)
		for _, qid := range p.quadIDs {
			addID(qid)
		}
	}
	if len(keys) == 0 {
		return nil
	}

	// Fetch every primitive in one sorted Okra batch.
	vals, err := ftx.GetBatch(ctx, keys)
	if err != nil {
		return err
	}

	// Unmarshal each present primitive once.
	prims := make([]*proto.Primitive, len(vals))
	for i, raw := range vals {
		if len(raw) == 0 {
			continue
		}
		prim := &proto.Primitive{}
		if err := prim.UnmarshalVT(raw); err != nil {
			return err
		}
		prims[i] = prim
	}

	// Record each live posting's subject object key.
	for _, p := range postings {
		live := false
		for _, qid := range p.quadIDs {
			if idx, ok := idIndex[qid]; ok && prims[idx] != nil && !prims[idx].Deleted {
				live = true
				break
			}
		}
		if !live {
			continue
		}
		sidx, ok := idIndex[p.subjID]
		if !ok || prims[sidx] == nil || !prims[sidx].IsNode() {
			continue
		}
		qv, err := pquads.UnmarshalValue(ctx, prims[sidx].Value)
		if err != nil {
			return err
		}
		iri, ok := qv.(quad.IRI)
		if !ok {
			return errors.New("type subject is not an object key")
		}
		objects[string(iri)] = p.typeID
	}
	return nil
}

// nodeTypeEdge holds one subject ref collected during a node-graph scan.
type nodeTypeEdge struct {
	// typeID is the requested object type.
	typeID string
	// subjRef is the subject node reference.
	subjRef graph.Ref
}

// readObjectTypesNodeGraph reads all requested object types from a node-graph
// store using one batched RefsOf lookup, sequential in-edge scans, and chunked
// ValuesOf lookups for subject IRIs.
func (t *WorldState) readObjectTypesNodeGraph(
	ctx context.Context,
	qs *kvtx_cayley_nodegraph.QuadStore,
	sorted []string,
	objects map[string]string,
	onProgress func(ObjectTypeProgress),
) (map[string]string, []string, error) {
	// Resolve TypePred and all requested type IRIs in one batch.
	vals := make([]quad.Value, len(sorted)+1)
	vals[0] = world_types.TypePred
	for i, typeID := range sorted {
		vals[i+1] = world_types.BuildTypeQuadValue(typeID)
	}
	resolved, err := qs.RefsOf(ctx, vals)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, context.Cause(ctx)
		}
		if block.IsNotAvailable(err) {
			return t.readObjectTypesFallback(ctx, sorted, objects, onProgress)
		}
		return nil, nil, err
	}

	// Stop immediately when the graph has no type predicate node.
	predRef := resolved[0]
	if predRef == nil {
		reportTypeProgress(onProgress, "", len(sorted), len(sorted), 0, 0, 0)
		return objects, nil, nil
	}

	// Keep only types present in the graph.
	type typeRefEntry struct {
		typeID string
		ref    graph.Ref
	}
	present := make([]typeRefEntry, 0, len(sorted))
	for i, typeID := range sorted {
		if resolved[i+1] != nil {
			present = append(present, typeRefEntry{typeID: typeID, ref: resolved[i+1]})
		}
	}
	if len(present) == 0 {
		reportTypeProgress(onProgress, "", len(sorted), len(sorted), 0, 0, 0)
		return objects, nil, nil
	}

	// Scan each present type's incoming type edges and batch-resolve subject names.
	var (
		pending []nodeTypeEdge
		failed  []string
		failSet = make(map[string]struct{})
	)
	markFailed := func(typeID string) {
		if _, exists := failSet[typeID]; !exists {
			failSet[typeID] = struct{}{}
			failed = append(failed, typeID)
		}
	}
	flush := func() error {
		// Resolve the buffered chunk in one ValuesOf batch.
		if len(pending) == 0 {
			return nil
		}
		err := resolveNodeGraphEdges(ctx, qs, pending, objects)
		if err == nil {
			pending = pending[:0]
			return nil
		}
		if ctx.Err() != nil || !block.IsNotAvailable(err) {
			return err
		}

		// Isolate unavailable blocks per type when a chunk hits a missing block.
		groups := make(map[string][]nodeTypeEdge)
		var order []string
		for _, e := range pending {
			if _, ok := groups[e.typeID]; !ok {
				order = append(order, e.typeID)
			}
			groups[e.typeID] = append(groups[e.typeID], e)
		}
		pending = pending[:0]
		for _, typeID := range order {
			perErr := resolveNodeGraphEdges(ctx, qs, groups[typeID], objects)
			if perErr == nil {
				continue
			}
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if !block.IsNotAvailable(perErr) {
				return perErr
			}
			markFailed(typeID)
		}
		return nil
	}

	// Walk each present type's contiguous incoming edge range.
	for idx, entry := range present {
		var last graph.Ref
		err := qs.IterateEdges(ctx, entry.ref, predRef, quad.Object, nil, false, func(subject, _ graph.Ref) (bool, error) {
			// Skip duplicate subjects from labeled edges.
			if last != nil && subject.Key() == last.Key() {
				return true, nil
			}
			last = subject

			// Buffer the edge and flush once the chunk reaches typeListBatchSize.
			pending = append(pending, nodeTypeEdge{typeID: entry.typeID, subjRef: subject})
			if len(pending) >= typeListBatchSize {
				if ferr := flush(); ferr != nil {
					return false, ferr
				}
				reportTypeProgress(onProgress, entry.typeID, idx, len(sorted), len(present), len(failed), len(objects))
			}
			return true, nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, context.Cause(ctx)
			}
			if !block.IsNotAvailable(err) {
				return nil, nil, err
			}
			markFailed(entry.typeID)
		}
		reportTypeProgress(onProgress, entry.typeID, idx+1, len(sorted), len(present), len(failed), len(objects))
	}

	// Flush the final chunk and report final counts.
	if err := flush(); err != nil {
		return nil, nil, err
	}
	slices.Sort(failed)
	reportTypeProgress(onProgress, "", len(sorted), len(sorted), len(present), len(failed), len(objects))
	return objects, failed, nil
}

// resolveNodeGraphEdges resolves a chunk of node-graph subject refs in one batch.
func resolveNodeGraphEdges(
	ctx context.Context,
	qs *kvtx_cayley_nodegraph.QuadStore,
	edges []nodeTypeEdge,
	objects map[string]string,
) error {
	// Resolve all subject refs in one ValuesOf batch.
	srefs := make([]graph.Ref, len(edges))
	for i, e := range edges {
		srefs[i] = e.subjRef
	}
	names, err := qs.ValuesOf(ctx, srefs)
	if err != nil {
		return err
	}

	// Record each resolved subject IRI under its type ID.
	for i, v := range names {
		iri, ok := v.(quad.IRI)
		if !ok {
			return errors.New("type subject is not an object key")
		}
		objects[string(iri)] = edges[i].typeID
	}
	return nil
}

// readObjectTypesFallback lists each requested type through IterateObjectsWithType.
func (t *WorldState) readObjectTypesFallback(
	ctx context.Context,
	sorted []string,
	objects map[string]string,
	onProgress func(ObjectTypeProgress),
) (map[string]string, []string, error) {
	// Iterate each type sequentially and record per-type availability failures.
	var failed []string
	for i, typeID := range sorted {
		err := world_types.IterateObjectsWithType(ctx, t, typeID, func(key string) (bool, error) {
			objects[key] = typeID
			return true, nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, context.Cause(ctx)
			}
			if !block.IsNotAvailable(err) {
				return nil, nil, err
			}
			failed = append(failed, typeID)
		}
		reportTypeProgress(onProgress, typeID, i+1, len(sorted), len(sorted), len(failed), len(objects))
	}
	return objects, failed, nil
}

// reportTypeProgress invokes onProgress when non-nil.
func reportTypeProgress(
	onProgress func(ObjectTypeProgress),
	typeID string,
	done, total, present, failed, objects int,
) {
	if onProgress == nil {
		return
	}
	onProgress(ObjectTypeProgress{
		TypeID:       typeID,
		TypesDone:    done,
		TypesTotal:   total,
		TypesPresent: present,
		TypesFailed:  failed,
		Objects:      objects,
	})
}

// findCompleteOpsIndex finds the complete (Object, Predicate, Subject) index in qs.
func findCompleteOpsIndex(qs *cayley_kv.QuadStore) (cayley_kv.QuadIndex, bool) {
	want := []quad.Direction{quad.Object, quad.Predicate, quad.Subject}
	for _, ind := range qs.Layout() {
		if ind.State == cayley_kv.QuadIndexState_COMPLETE && slices.Equal(ind.Dirs, want) {
			return ind, true
		}
	}
	return cayley_kv.QuadIndex{}, false
}

// cayleyValKey returns Cayley KV's value-hash lookup key for v.
func cayleyValKey(v quad.Value) cayley_hkv.Key {
	h := refs.HashOf(v)
	return cayley_hkv.Key{[]byte{'v'}, []byte(b58.Encode(h[:]))}
}

// decodeUvarintValue decodes a Cayley KV varint node ID, or 0 for empty.
func decodeUvarintValue(raw []byte) uint64 {
	if len(raw) == 0 {
		return 0
	}
	v, _ := binary.Uvarint(raw)
	return v
}

// decodeVarintList decodes Cayley KV's packed uvarint posting list.
func decodeVarintList(b []byte) ([]uint64, error) {
	var out []uint64
	for len(b) > 0 {
		v, n := binary.Uvarint(b)
		if n == 0 {
			return out, io.ErrUnexpectedEOF
		}
		if n < 0 {
			return out, errors.New("varint: overflow")
		}
		out = append(out, v)
		b = b[n:]
	}
	return out, nil
}

// parseBase62Uint64 decodes a base62 Cayley KV posting key suffix.
func parseBase62Uint64(b []byte) (uint64, error) {
	// Require at least one digit.
	if len(b) == 0 {
		return 0, io.ErrUnexpectedEOF
	}

	// Accumulate base62 digits with overflow check.
	var out uint64
	for _, c := range b {
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'z':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'Z':
			d = uint64(c-'A') + 36
		default:
			return 0, errors.New("kv: invalid base62 index key")
		}
		if out > (^uint64(0)-d)/62 {
			return 0, errors.New("kv: out-of-range index key")
		}
		out = out*62 + d
	}
	return out, nil
}
