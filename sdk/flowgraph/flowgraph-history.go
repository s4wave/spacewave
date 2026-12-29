package s4wave_flowgraph

import (
	"context"
	"maps"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// ReadFlowgraphChanges reads up to limit revisions of the graph at key from
// the World changelog, newest first. A zero limit reads every retained
// revision. A World without a changelog keeps no history and reports so.
//
// Each revision ends with a World change to the graph's object and includes
// the placement edges changed since the preceding revision. UpdateFlowgraph
// writes the object last, so each revision is one authored edit.
func ReadFlowgraphChanges(ctx context.Context, ws world.WorldState, key string, limit uint32) (*ListFlowgraphChangesResponse, error) {
	// Replay the retained changelog under the World read scope.
	resp := &ListFlowgraphChangesResponse{}
	err := ws.AccessWorldState(ctx, nil, func(root *bucket_lookup.Cursor) error {
		// Report a World that keeps no changelog.
		_, rootBcs := root.BuildTransaction(nil)
		worldRoot, err := world_block.UnmarshalWorld(ctx, rootBcs)
		if err != nil {
			return err
		}
		if worldRoot.GetLastChangeDisable() {
			resp.ChangelogDisabled = true
			return nil
		}

		// Replay the retained entries oldest first.
		entries, err := world_block.ReadChangeLogEntriesFromCursor(ctx, rootBcs, world_block.ChangeLogReadOptions{})
		if err != nil {
			return err
		}
		h := &historyReader{ctx: ctx, root: root, key: key}
		for _, entry := range slices.Backward(entries) {
			for _, change := range entry.Changes {
				if err := h.apply(entry.Seqno, change); err != nil {
					return err
				}
			}
		}
		h.closeRevision(h.seqno, false)
		resp.Changes, resp.Complete = h.changes, h.complete
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Return the newest revisions first, up to the limit.
	slices.Reverse(resp.Changes)
	if limit != 0 && len(resp.Changes) > int(limit) {
		resp.Changes = resp.Changes[:limit]
		resp.Complete = false
	}
	return resp, nil
}

// RestoreFlowgraphRevision restores the graph at key to the revision recorded
// at target_seqno in the World changelog by committing a new revision. It
// leaves earlier history and existing runs untouched, starts no run, and
// repeats no effects. It returns ErrChangelogDisabled when the World keeps no
// changelog. Call it in a write transaction.
func RestoreFlowgraphRevision(
	ctx context.Context,
	ws world.WorldState,
	b bus.Bus,
	engineID, key string,
	request *RestoreFlowgraphRevisionRequest,
) (*RestoreFlowgraphRevisionResponse, error) {
	// Require a target changelog seqno before reading the changelog.
	targetSeqno := request.GetTargetSeqno()
	if targetSeqno == 0 {
		return nil, errors.New("target_seqno is required")
	}

	// Replay the World changelog to recover the exact graph body and placements at targetSeqno.
	var (
		changelogDisabled bool
		found             bool
		missingBody       bool
		targetBody        *Flowgraph
		targetPlacements  map[string]*FlowgraphPlacements
	)
	err := ws.AccessWorldState(ctx, nil, func(root *bucket_lookup.Cursor) error {
		// Refuse restore when the Space keeps no changelog.
		_, rootBcs := root.BuildTransaction(nil)
		worldRoot, err := world_block.UnmarshalWorld(ctx, rootBcs)
		if err != nil {
			return err
		}
		if worldRoot.GetLastChangeDisable() {
			changelogDisabled = true
			return nil
		}

		// Replay every retained changelog entry oldest first, capturing targetSeqno.
		entries, err := world_block.ReadChangeLogEntriesFromCursor(ctx, rootBcs, world_block.ChangeLogReadOptions{})
		if err != nil {
			return err
		}
		h := &historyReader{ctx: ctx, root: root, key: key, targetSeqno: targetSeqno}
		for _, entry := range slices.Backward(entries) {
			for _, change := range entry.Changes {
				if err := h.apply(entry.Seqno, change); err != nil {
					return err
				}
			}
		}
		h.closeRevision(h.seqno, false)
		found, missingBody = h.targetFound, h.targetMissingBody
		targetBody, targetPlacements = h.targetBody, h.targetPlacements
		return nil
	})
	if err != nil {
		return nil, err
	}
	if changelogDisabled {
		return nil, ErrChangelogDisabled
	}
	if missingBody {
		return nil, errors.Errorf("flowgraph %q body at changelog seqno %d is no longer retained in the Space changelog", key, targetSeqno)
	}
	if !found || targetBody == nil {
		return nil, errors.Errorf("flowgraph %q has no retained changelog revision at seqno %d", key, targetSeqno)
	}

	// Diff the current graph against the restored revision and commit it as a new revision.
	previous, err := ReadFlowgraph(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	edit := buildRestoreEdit(previous, targetBody, targetPlacements, request.GetExpectedRevision())
	snapshot, err := UpdateBoundFlowgraph(ctx, ws, b, engineID, key, edit)
	if err != nil {
		return nil, err
	}
	return &RestoreFlowgraphRevisionResponse{
		Snapshot:          snapshot,
		RestoredFromSeqno: targetSeqno,
	}, nil
}

// buildRestoreEdit builds the UpdateFlowgraphRequest that transforms previous
// into targetBody and targetPlacements as a new authored revision.
func buildRestoreEdit(
	previous *FlowgraphSnapshot,
	targetBody *Flowgraph,
	targetPlacements map[string]*FlowgraphPlacements,
	expectedRevision uint64,
) *UpdateFlowgraphRequest {
	// Diff name, nodes, connections, and placements, clearing any active trial.
	edit := &UpdateFlowgraphRequest{
		ExpectedRevision: expectedRevision,
		ClearTrial:       previous.GetState().GetTrial().GetTrialId() != "",
	}
	if name := targetBody.GetName(); name != previous.GetState().GetName() {
		edit.Name = &name
	}
	edit.SetNodes, edit.RemoveNodeIds = diffEntries(previous.GetState().GetNodes(), targetBody.GetNodes())
	edit.SetConnections, edit.RemoveConnectionIds = diffEntries(previous.GetState().GetConnections(), targetBody.GetConnections())
	edit.SetPlacements, edit.RemovePlacementNodeIds = diffEntries(previous.GetPlacements(), targetPlacements)
	return edit
}

// historyReader replays World changes into one graph's revisions.
type historyReader struct {
	ctx context.Context
	// root is the World root, used to read object and body blocks.
	root *bucket_lookup.Cursor
	// key identifies the graph.
	key string
	// body is the graph body at the latest revision, nil until known.
	body *Flowgraph
	// placements holds the edges reached by replaying the changelog.
	placements map[string]*FlowgraphPlacements
	// edit collects the changes since the latest revision, nil when none.
	edit *UpdateFlowgraphRequest
	// seqno is the seqno of the newest change in edit.
	seqno uint64
	// changes contains the revisions, oldest first.
	changes []*FlowgraphChange
	// complete is set when changes start at the graph's creation.
	complete bool
	// targetSeqno optionally selects one changelog seqno whose snapshot to capture.
	targetSeqno uint64
	// targetFound reports whether targetSeqno matched a revision with a retained body.
	targetFound bool
	// targetMissingBody reports that targetSeqno matched a placement-only revision
	// whose preceding graph body was already truncated from the changelog.
	targetMissingBody bool
	// targetBody holds the cloned graph body at targetSeqno.
	targetBody *Flowgraph
	// targetPlacements holds the cloned placement map at targetSeqno.
	targetPlacements map[string]*FlowgraphPlacements
}

// apply adds one World change recorded at seqno.
func (h *historyReader) apply(seqno uint64, change *world_block.WorldChange) error {
	// Collect placement edges and skip changes to other objects.
	switch change.GetChangeType() {
	case world_block.WorldChangeType_WorldChange_GRAPH_SET, world_block.WorldChangeType_WorldChange_GRAPH_DELETE:
		return h.applyPlacement(seqno, change)
	case world_block.WorldChangeType_WorldChange_OBJECT_SET,
		world_block.WorldChangeType_WorldChange_OBJECT_INC_REV,
		world_block.WorldChangeType_WorldChange_OBJECT_REBUILD,
		world_block.WorldChangeType_WorldChange_OBJECT_DELETE:
		if change.GetKey() != h.key {
			return nil
		}
	default:
		return nil
	}

	// A deletion ends the graph's history, and so does a rebuilt root, whose
	// body the log does not have. A revision change keeps its body.
	switch change.GetChangeType() {
	case world_block.WorldChangeType_WorldChange_OBJECT_DELETE,
		world_block.WorldChangeType_WorldChange_OBJECT_REBUILD:
		*h = historyReader{ctx: h.ctx, root: h.root, key: h.key, targetSeqno: h.targetSeqno}
		return nil
	case world_block.WorldChangeType_WorldChange_OBJECT_INC_REV:
		h.closeRevision(seqno, false)
		return nil
	}

	// Start the history at the creation, or read the body it continues from.
	created := change.GetPrevObjectRef().GetEmpty()
	if created {
		h.changes, h.complete, h.edit = nil, true, nil
		h.body = &Flowgraph{}
		h.placements = nil
		h.targetFound, h.targetMissingBody, h.targetBody, h.targetPlacements = false, false, nil, nil
	}
	if h.body == nil {
		body, err := h.readBody(change.GetPrevObjectRef())
		if err != nil {
			return err
		}
		h.body = body
	}

	// Record the body changes as this revision's update.
	next, err := h.readBody(change.GetObjectRef())
	if err != nil {
		return err
	}
	edit := h.pending()
	if name := next.GetName(); name != h.body.GetName() {
		edit.Name = &name
	}
	edit.SetNodes, edit.RemoveNodeIds = diffEntries(h.body.GetNodes(), next.GetNodes())
	edit.SetConnections, edit.RemoveConnectionIds = diffEntries(h.body.GetConnections(), next.GetConnections())

	// Close the revision after recording the authored changes.
	h.body = next
	h.closeRevision(seqno, created)
	return nil
}

// applyPlacement adds a placement edge change of this graph to the edit.
func (h *historyReader) applyPlacement(seqno uint64, change *world_block.WorldChange) error {
	// A subject that is not an object key is no graph's edge.
	edge := world.QuadToGraphQuad(change.GetQuad())
	subject, err := world.GraphValueToKey(edge.GetSubject())
	if err != nil || subject != h.key {
		return nil
	}
	nodeID, placement, err := parsePlacementQuad(edge)
	if err != nil || placement == nil {
		return err
	}

	// Replay the complete placement set, including replacement in one revision.
	if h.placements == nil {
		h.placements = make(map[string]*FlowgraphPlacements)
	}
	if h.placements[nodeID] == nil {
		h.placements[nodeID] = &FlowgraphPlacements{}
	}
	group := h.placements[nodeID]
	group.Copies = slices.DeleteFunc(group.Copies, placement.EqualVT)
	if change.GetChangeType() == world_block.WorldChangeType_WorldChange_GRAPH_SET {
		group.Copies = append(group.Copies, placement)
	}

	// Record the resulting set so replayed edits retain surviving replicas.
	edit := h.pending()
	h.seqno = seqno
	edit.RemovePlacementNodeIds = slices.DeleteFunc(edit.RemovePlacementNodeIds, func(id string) bool { return id == nodeID })
	if edit.SetPlacements == nil {
		edit.SetPlacements = make(map[string]*FlowgraphPlacements)
	}
	group.Normalize()
	edit.SetPlacements[nodeID] = group.CloneVT()
	if len(group.Copies) == 0 {
		delete(edit.SetPlacements, nodeID)
		edit.RemovePlacementNodeIds = append(edit.RemovePlacementNodeIds, nodeID)
	}
	return nil
}

// pending returns the edit collecting changes since the latest revision.
func (h *historyReader) pending() *UpdateFlowgraphRequest {
	if h.edit == nil {
		h.edit = &UpdateFlowgraphRequest{}
	}
	return h.edit
}

// closeRevision records the pending edit as a revision at seqno. Without a
// creation, a revision with no pending edit records nothing.
func (h *historyReader) closeRevision(seqno uint64, created bool) {
	if h.edit == nil && !created {
		return
	}
	h.changes = append(h.changes, &FlowgraphChange{Seqno: seqno, Created: created, Edit: h.pending()})
	if h.targetSeqno != 0 && seqno == h.targetSeqno {
		if h.body == nil {
			h.targetMissingBody = true
		} else {
			h.targetFound = true
			h.targetMissingBody = false
			h.targetBody = h.body.CloneVT()
			h.targetPlacements = clonePlacementsMap(h.placements)
		}
	}
	h.edit = nil
}

// clonePlacementsMap returns a deep copy of placements with empty groups omitted.
func clonePlacementsMap(placements map[string]*FlowgraphPlacements) map[string]*FlowgraphPlacements {
	if len(placements) == 0 {
		return nil
	}
	out := make(map[string]*FlowgraphPlacements, len(placements))
	for id, group := range placements {
		if len(group.GetCopies()) == 0 {
			continue
		}
		cloned := group.CloneVT()
		cloned.Normalize()
		out[id] = cloned
	}
	return out
}

// readBody reads the graph body of the World object block at ref.
func (h *historyReader) readBody(ref *block.BlockRef) (*Flowgraph, error) {
	// Read the object block that the change recorded.
	_, objectBcs := h.root.BuildTransactionAtRef(nil, ref)
	object, err := world_block.UnmarshalObject(h.ctx, objectBcs)
	if err != nil {
		return nil, err
	}

	// Follow the object's root to its body.
	cursor, err := h.root.FollowRef(h.ctx, object.GetRootRef())
	if err != nil {
		return nil, err
	}
	defer cursor.Release()
	_, bodyBcs := cursor.BuildTransaction(nil)
	body, err := UnmarshalFlowgraph(h.ctx, bodyBcs)
	if body == nil {
		body = &Flowgraph{}
	}
	return body, err
}

// diffEntries returns the entries of next that differ from prev and the
// sorted IDs of prev missing from next.
func diffEntries[V interface{ EqualVT(V) bool }](prev, next map[string]V) (map[string]V, []string) {
	// Collect changed entries before listing removed IDs.
	var set map[string]V
	for id, entry := range next {
		if entry.EqualVT(prev[id]) {
			continue
		}
		if set == nil {
			set = make(map[string]V)
		}
		set[id] = entry
	}
	var removed []string
	for _, id := range slices.Sorted(maps.Keys(prev)) {
		if _, ok := next[id]; !ok {
			removed = append(removed, id)
		}
	}
	return set, removed
}
