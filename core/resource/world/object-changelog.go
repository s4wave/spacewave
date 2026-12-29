package resource_world

import (
	"context"
	"strings"

	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

const (
	// defaultObjectChangelogLimit is the page size of a request that names none.
	defaultObjectChangelogLimit = 25
	// maxObjectChangelogLimit is the largest page a request may ask for.
	maxObjectChangelogLimit = 100
	// objectChangelogScanLimit bounds the changelog entries one page reads.
	// Retention keeps two segments of ChangeLogSegmentLen entries, so a page
	// that reaches this limit has read every retained entry.
	objectChangelogScanLimit = 2 * world_block.ChangeLogSegmentLen
)

// ListObjectChangelog lists one page of the World changelog entries that
// touch an object, newest first.
func (r *WorldStateResource) ListObjectChangelog(
	ctx context.Context,
	req *s4wave_world.ListObjectChangelogRequest,
) (*s4wave_world.ListObjectChangelogResponse, error) {
	return listObjectChangelog(ctx, r.ws, req)
}

// listObjectChangelog walks the retained World changelog from before_seqno
// down to after_seqno and returns up to limit entries whose changes touch the
// object key. next_cursor is the before_seqno of the following page, or zero
// when no older matching entries remain.
func listObjectChangelog(
	ctx context.Context,
	ws world.WorldState,
	req *s4wave_world.ListObjectChangelogRequest,
) (*s4wave_world.ListObjectChangelogResponse, error) {
	// Require an object key and clamp the page size.
	key := req.GetObjectKey()
	if key == "" {
		return nil, world.ErrEmptyObjectKey
	}
	limit := int(req.GetLimit())
	if limit == 0 {
		limit = defaultObjectChangelogLimit
	}
	limit = min(limit, maxObjectChangelogLimit)

	// Walk the changelog, collecting matches until one past the page.
	page := &objectChangelogPage{
		key:   key,
		iri:   world.KeyToGraphValue(key).String(),
		limit: limit,
		resp:  &s4wave_world.ListObjectChangelogResponse{},
	}
	opts := world_block.ChangeLogWalkOptions{
		BeforeSeqno: req.GetBeforeSeqno(),
		AfterSeqno:  req.GetAfterSeqno(),
	}
	err := ws.AccessWorldState(ctx, nil, func(root *bucket_lookup.Cursor) error {
		_, rootBcs := root.BuildTransaction(nil)
		disabled, err := world_block.WalkChangeLogFromCursor(ctx, rootBcs, opts, page.visit)
		page.resp.ChangelogDisabled = disabled
		return err
	})
	if err != nil {
		return nil, err
	}

	// Point the next page below the last row, or below the last entry read.
	resp := page.resp
	switch {
	case page.hasMore:
		resp.NextCursor = resp.Entries[len(resp.Entries)-1].GetSeqno()
	case resp.ScanTruncated:
		resp.NextCursor = page.lastSeqno
	}
	return resp, nil
}

// objectChangelogPage collects one page of an object's changelog entries.
type objectChangelogPage struct {
	// key is the object key the page lists.
	key string
	// iri is key as a graph IRI value.
	iri string
	// limit is the page size.
	limit int
	// resp accumulates the page.
	resp *s4wave_world.ListObjectChangelogResponse
	// examined counts the entries read.
	examined int
	// lastSeqno is the seqno of the last entry read.
	lastSeqno uint64
	// hasMore is set once a match past the page is seen.
	hasMore bool
}

// visit adds entry to the page when it touches the object, and stops the walk
// at one match past the page or at the scan limit.
func (p *objectChangelogPage) visit(entry *world_block.ChangeLogEntry) (bool, error) {
	// Record the entry as read.
	p.examined++
	p.lastSeqno = entry.Seqno

	// Add a matching entry, or stop when the page is already full.
	if out := objectChangelogEntry(entry, p.key, p.iri); out != nil {
		if len(p.resp.Entries) == p.limit {
			p.hasMore = true
			return false, nil
		}
		p.resp.Entries = append(p.resp.Entries, out)
	}

	// Stop once the scan limit is read.
	if p.examined >= objectChangelogScanLimit {
		p.resp.ScanTruncated = true
		return false, nil
	}
	return true, nil
}

// objectChangelogEntry summarizes the changes in entry that touch key, given
// also as its IRI graph value, or returns nil when none do.
func objectChangelogEntry(entry *world_block.ChangeLogEntry, key, iri string) *s4wave_world.ObjectChangelogEntry {
	// Collect the changes that touch the object.
	var matched []*world_block.WorldChange
	for _, change := range entry.Changes {
		if changeTouchesObject(change, key, iri) {
			matched = append(matched, change)
		}
	}
	if len(matched) == 0 {
		return nil
	}

	// Summarize the first change and judge undo data across every match.
	first := matched[0]
	out := &s4wave_world.ObjectChangelogEntry{
		Seqno:        entry.Seqno,
		ChangeKind:   objectChangeKind(first.GetChangeType()),
		UndoComplete: true,
		Summary:      describeObjectChange(first, key, iri),
		ChangeCount:  uint32(len(matched)), //nolint:gosec
	}
	for _, change := range matched {
		out.UndoComplete = out.UndoComplete && worldChangeUndoComplete(change)
		out.ObjectRev = max(out.ObjectRev, change.GetObjectRev())
	}
	return out
}

// changeTouchesObject reports whether change names key, as the object it
// writes or renames, or as a graph quad's subject or object.
func changeTouchesObject(change *world_block.WorldChange, key, iri string) bool {
	switch change.GetChangeType() {
	case world_block.WorldChangeType_WorldChange_GRAPH_SET,
		world_block.WorldChangeType_WorldChange_GRAPH_DELETE:
		q := change.GetQuad()
		return graphValueIs(q.GetSubject(), key, iri) || graphValueIs(q.GetObj(), key, iri)
	default:
		return change.GetKey() == key || change.GetNewKey() == key
	}
}

// graphValueIs reports whether a stored graph value names key, in either its
// raw or IRI form.
func graphValueIs(value, key, iri string) bool {
	return value == key || value == iri
}

// objectChangeKind maps a stored WorldChangeType to its public ObjectChangeKind.
// Rebuilt roots report as object sets with UndoComplete false.
func objectChangeKind(changeType world_block.WorldChangeType) s4wave_world.ObjectChangeKind {
	if changeType == world_block.WorldChangeType_WorldChange_OBJECT_REBUILD {
		return s4wave_world.ObjectChangeKind_OBJECT_CHANGE_KIND_SET
	}
	return s4wave_world.ObjectChangeKind(changeType)
}

// describeObjectChange says in a few words what change did to the object.
func describeObjectChange(change *world_block.WorldChange, key, iri string) string {
	switch change.GetChangeType() {
	case world_block.WorldChangeType_WorldChange_OBJECT_SET:
		if change.GetPrevObjectRef().GetEmpty() {
			return "Created"
		}
		return "Updated"
	case world_block.WorldChangeType_WorldChange_OBJECT_REBUILD:
		return "Updated"
	case world_block.WorldChangeType_WorldChange_OBJECT_INC_REV:
		return "Revision incremented"
	case world_block.WorldChangeType_WorldChange_OBJECT_DELETE:
		return "Deleted"
	case world_block.WorldChangeType_WorldChange_OBJECT_RENAME:
		if change.GetNewKey() == key {
			return "Renamed from " + change.GetKey()
		}
		return "Renamed to " + change.GetNewKey()
	case world_block.WorldChangeType_WorldChange_GRAPH_SET,
		world_block.WorldChangeType_WorldChange_GRAPH_DELETE:
		verb := "Linked"
		if change.GetChangeType() == world_block.WorldChangeType_WorldChange_GRAPH_DELETE {
			verb = "Unlinked"
		}
		q := change.GetQuad()
		other, dir := q.GetObj(), "→"
		if !graphValueIs(q.GetSubject(), key, iri) {
			other, dir = q.GetSubject(), "←"
		}
		return verb + " " + trimGraphIRI(q.GetPredicate()) + " " + dir + " " + trimGraphIRI(other)
	default:
		return "Changed"
	}
}

// trimGraphIRI strips the angle brackets of an IRI graph value.
func trimGraphIRI(value string) string {
	if strings.HasPrefix(value, "<") && strings.HasSuffix(value, ">") {
		return value[1 : len(value)-1]
	}
	return value
}

// worldChangeUndoComplete reports whether change records every input its undo
// needs. Revision increments record no decrement and rebuilt roots no version,
// so they never do.
func worldChangeUndoComplete(change *world_block.WorldChange) bool {
	switch change.GetChangeType() {
	case world_block.WorldChangeType_WorldChange_OBJECT_SET:
		return !change.GetObjectRef().GetEmpty()
	case world_block.WorldChangeType_WorldChange_OBJECT_DELETE:
		return !change.GetPrevObjectRef().GetEmpty()
	case world_block.WorldChangeType_WorldChange_OBJECT_RENAME:
		return change.GetKey() != "" && change.GetNewKey() != ""
	case world_block.WorldChangeType_WorldChange_GRAPH_SET,
		world_block.WorldChangeType_WorldChange_GRAPH_DELETE:
		return change.GetQuad().SizeVT() != 0
	default:
		return false
	}
}
