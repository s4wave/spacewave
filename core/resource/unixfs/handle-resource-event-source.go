package resource_unixfs

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	flowgraph_eventsource "github.com/s4wave/spacewave/sdk/flowgraph/eventsource"
)

const (
	// EventSourcePathParameter selects one exact relative file path to watch.
	EventSourcePathParameter = "path"
	// EventSourceGlobParameter selects a slash-delimited glob (supporting "**") to watch.
	EventSourceGlobParameter = "glob"
	// EventSourceExcludeParameter lists comma-separated glob patterns to ignore.
	EventSourceExcludeParameter = "exclude"
)

// eventScanDir caches one scanned directory's block reference and entries so
// edits rescan only the directories on the changed path.
type eventScanDir struct {
	// ref is the directory node's block reference when scanned.
	ref *block.BlockRef
	// entries lists matched files and subdirectories in path order.
	entries []eventScanEntry
	// children indexes subdirectory scans by entry name for O(1) lookup.
	children map[string]*eventScanDir
}

// eventScanEntry holds one matched file's block ref or one subdirectory scan.
type eventScanEntry struct {
	// name is the entry name within its parent directory.
	name string
	// fileRef is the canonical BlockRef string for a matched regular file.
	fileRef string
	// dir is the cached scan of a subdirectory, or nil for a file entry.
	dir *eventScanDir
}

// eventPathFilter evaluates path, glob, and exclude rules from WatchEventsRequest.
type eventPathFilter struct {
	// exactPath matches one cleaned relative file path when non-empty.
	exactPath string
	// glob matches relative file paths when non-empty.
	glob string
	// excludes ignores any relative path matching one of these globs.
	excludes []string
}

// newEventPathFilter builds a path filter from EventSource node parameters.
func newEventPathFilter(params map[string]string) eventPathFilter {
	// Parse exact path and glob filters after normalizing leading slashes.
	f := eventPathFilter{
		exactPath: cleanRelativeFilter(params[EventSourcePathParameter]),
		glob:      cleanRelativeFilter(params[EventSourceGlobParameter]),
	}

	// Split optional comma-separated exclusion globs.
	if raw := strings.TrimSpace(params[EventSourceExcludeParameter]); raw != "" {
		for part := range strings.SplitSeq(raw, ",") {
			if cleaned := cleanRelativeFilter(part); cleaned != "" {
				f.excludes = append(f.excludes, cleaned)
			}
		}
	}
	return f
}

// cleanRelativeFilter trims whitespace and leading slashes from a relative path or glob.
func cleanRelativeFilter(raw string) string {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" || trimmed == "." {
		return ""
	}
	return path.Clean(trimmed)
}

// matchesFile reports whether relPath should emit file-change events.
func (f eventPathFilter) matchesFile(relPath string) bool {
	// Reject excluded paths first so in-place outputs never loop.
	for _, ex := range f.excludes {
		if matchGlob(ex, relPath) {
			return false
		}
	}

	// Apply exact path or glob filter when configured.
	if f.exactPath != "" {
		return relPath == f.exactPath
	}
	if f.glob != "" {
		return matchGlob(f.glob, relPath)
	}
	return true
}

// mayContainMatches reports whether descending into dirPrefix can reach any
// path matched by an exactPath filter.
func (f eventPathFilter) mayContainMatches(dirPrefix string) bool {
	if f.exactPath == "" {
		return true
	}
	return strings.HasPrefix(f.exactPath, dirPrefix)
}

// WatchEvents implements EventSourceService on a UnixFS World object. It scans
// only directories whose block reference changed, compares matched regular
// files by their content-addressed BlockRef, and emits one keyed SourceEvent
// (key = relative path) per created or modified matching file.
func (r *FSHandleResource) WatchEvents(
	req *flowgraph_eventsource.WatchEventsRequest,
	strm flowgraph_eventsource.SRPCEventSourceService_WatchEventsStream,
) error {
	// Restore the last delivered file map from the run's stored cursor.
	ctx := strm.Context()
	filter := newEventPathFilter(req.GetParameters())
	delivered, err := decodeUnixfsEventCursor(req.GetCursor())
	if err != nil {
		return err
	}

	// Scan changed subtrees on each revision and emit keyed file-change batches.
	var root *eventScanDir
	var current map[string]string
	return r.watchChanges(
		ctx,
		func(handle *unixfs.FSHandle) error {
			// Rescan changed directories and collect matched file BlockRefs.
			var scanErr error
			root, _, scanErr = scanEventDir(ctx, handle, root, "", filter)
			if scanErr != nil {
				return scanErr
			}
			current = make(map[string]string)
			root.collect("", current)
			return nil
		},
		func() error {
			// Emit events for added or modified matched files and advance cursor on any diff.
			events := diffEventFiles(delivered, current)
			if len(events) == 0 && maps.Equal(delivered, current) {
				return nil
			}
			nextCursor, err := encodeUnixfsEventCursor(current)
			if err != nil {
				return err
			}
			if err := strm.Send(&flowgraph_eventsource.WatchEventsResponse{
				Events:     events,
				NextCursor: nextCursor,
			}); err != nil {
				return err
			}
			delivered = maps.Clone(current)
			return nil
		},
	)
}

// scanEventDir walks handle, reusing prev whenever the directory's BlockRef is
// unchanged, and returns the updated scan plus how many directories were listed.
func scanEventDir(
	ctx context.Context,
	handle *unixfs.FSHandle,
	prev *eventScanDir,
	prefix string,
	filter eventPathFilter,
) (*eventScanDir, int, error) {
	// Skip listing the directory when its BlockRef equals the previous scan.
	var prevRef *block.BlockRef
	if prev != nil {
		prevRef = prev.ref
	}
	entries, ref, changed, err := readWatchEntries(ctx, handle, prevRef)
	if err != nil {
		if errors.Is(err, unixfs_errors.ErrReleased) || ctx.Err() != nil {
			return nil, 0, err
		}
		return &eventScanDir{}, 0, nil
	}
	if !changed {
		return prev, 0, nil
	}

	// Walk changed subdirectories and record matched regular files with their BlockRefs.
	listedDirs := 1
	dir := &eventScanDir{ref: ref}
	for _, ent := range entries {
		name := ent.GetName()
		if ent.GetIsSymlink() {
			continue
		}
		if ent.GetIsDir() {
			childPrefix := prefix + name + "/"
			if !filter.mayContainMatches(childPrefix) {
				continue
			}
			child, childListed, err := scanEventChild(ctx, handle, name, prev.child(name), childPrefix, filter)
			if err != nil {
				return nil, listedDirs, err
			}
			listedDirs += childListed
			if dir.children == nil {
				dir.children = make(map[string]*eventScanDir)
			}
			dir.children[name] = child
			dir.entries = append(dir.entries, eventScanEntry{name: name, dir: child})
			continue
		}
		relPath := prefix + name
		if !filter.matchesFile(relPath) {
			continue
		}
		fileRef := ""
		if ent.ref != nil {
			fileRef = ent.ref.MarshalString()
		}
		dir.entries = append(dir.entries, eventScanEntry{name: name, fileRef: fileRef})
	}

	// Order entries deterministically by path key.
	slices.SortFunc(dir.entries, func(a, b eventScanEntry) int {
		return cmp.Compare(a.pathKey(), b.pathKey())
	})
	return dir, listedDirs, nil
}

// scanEventChild opens and scans subdirectory name below handle.
func scanEventChild(
	ctx context.Context,
	handle *unixfs.FSHandle,
	name string,
	prev *eventScanDir,
	prefix string,
	filter eventPathFilter,
) (*eventScanDir, int, error) {
	// Look up the child directory handle and release it after scanning.
	child, err := handle.Lookup(ctx, name)
	if err != nil {
		if errors.Is(err, unixfs_errors.ErrReleased) || ctx.Err() != nil {
			return nil, 0, err
		}
		return &eventScanDir{}, 0, nil
	}
	defer child.Release()

	return scanEventDir(ctx, child, prev, prefix, filter)
}

// child returns the cached subdirectory scan for name, or nil when absent.
func (d *eventScanDir) child(name string) *eventScanDir {
	if d == nil {
		return nil
	}
	return d.children[name]
}

// collect writes every matched file path and BlockRef string below d into out.
func (d *eventScanDir) collect(prefix string, out map[string]string) {
	if d == nil {
		return
	}
	for _, ent := range d.entries {
		if ent.dir != nil {
			ent.dir.collect(prefix+ent.name+"/", out)
			continue
		}
		out[prefix+ent.name] = ent.fileRef
	}
}

// pathKey orders directory entries deterministically.
func (e eventScanEntry) pathKey() string {
	if e.dir != nil {
		return e.name + "/"
	}
	return e.name
}

// diffEventFiles builds sorted keyed SourceEvents for every file whose BlockRef
// is new or changed relative to prev.
func diffEventFiles(prev, current map[string]string) []*flowgraph_eventsource.SourceEvent {
	var events []*flowgraph_eventsource.SourceEvent
	for _, relPath := range slices.Sorted(maps.Keys(current)) {
		ref := current[relPath]
		if oldRef, ok := prev[relPath]; ok && oldRef == ref {
			continue
		}
		events = append(events, &flowgraph_eventsource.SourceEvent{
			EventId: relPath + "@" + ref,
			Key:     relPath,
		})
	}
	return events
}

// decodeUnixfsEventCursor parses the opaque cursor bytes into a file-ref map.
func decodeUnixfsEventCursor(raw []byte) (map[string]string, error) {
	// Treat an empty cursor as an empty initial file-ref map.
	out := make(map[string]string)
	if len(raw) == 0 {
		return out, nil
	}

	// Parse the JSON cursor object with fastjson without reflection.
	var p fastjson.Parser
	v, err := p.ParseBytes(raw)
	if err != nil {
		return nil, err
	}
	filesVal := v.Get("files")
	if filesVal == nil {
		return out, nil
	}

	// Copy every path-to-BlockRef entry from the cursor's files object.
	obj, err := filesVal.Object()
	if err != nil {
		return nil, err
	}
	obj.Visit(func(k []byte, val *fastjson.Value) {
		out[string(k)] = string(val.GetStringBytes())
	})
	return out, nil
}

// encodeUnixfsEventCursor encodes a file-ref map into deterministic cursor bytes.
func encodeUnixfsEventCursor(files map[string]string) ([]byte, error) {
	// Build a deterministically ordered fastjson object for the cursor.
	var arena fastjson.Arena
	root := arena.NewObject()
	filesObj := arena.NewObject()
	for _, relPath := range slices.Sorted(maps.Keys(files)) {
		filesObj.Set(relPath, arena.NewString(files[relPath]))
	}
	root.Set("files", filesObj)
	return root.MarshalTo(nil), nil
}

// matchGlob matches a slash-separated relative path against pattern, supporting
// "**" as a zero-or-more path-segment wildcard alongside path.Match wildcards.
func matchGlob(pattern, relPath string) bool {
	// Walk slash-separated segments directly without allocating split slices.
	return matchGlobRemaining(pattern, true, relPath, true)
}

// nextPathSegment splits the leading slash-separated segment from s.
func nextPathSegment(s string) (seg, rest string, hasMore bool) {
	if before, after, ok := strings.Cut(s, "/"); ok {
		return before, after, true
	}
	return s, "", false
}

// matchGlobRemaining recursively matches remaining slash-separated segments.
func matchGlobRemaining(pat string, hasPat bool, rel string, hasRel bool) bool {
	for hasPat {
		patSeg, patRest, patMore := nextPathSegment(pat)
		if patSeg == "**" {
			// Collapse consecutive "**" segments and try zero or more path segments.
			for patMore {
				nextSeg, nextRest, nextMore := nextPathSegment(patRest)
				if nextSeg != "**" {
					break
				}
				patRest, patMore = nextRest, nextMore
			}
			if !patMore {
				return true
			}
			curRel, curHasRel := rel, hasRel
			for {
				if matchGlobRemaining(patRest, true, curRel, curHasRel) {
					return true
				}
				if !curHasRel {
					return false
				}
				_, nextRel, nextHasRel := nextPathSegment(curRel)
				curRel, curHasRel = nextRel, nextHasRel
			}
		}
		if !hasRel {
			return false
		}
		relSeg, relRest, relMore := nextPathSegment(rel)
		ok, err := path.Match(patSeg, relSeg)
		if err != nil || !ok {
			return false
		}
		pat, hasPat = patRest, patMore
		rel, hasRel = relRest, relMore
	}
	return !hasRel
}

// _ is a type assertion confirming FSHandleResource serves EventSourceService.
var _ flowgraph_eventsource.SRPCEventSourceServiceServer = (*FSHandleResource)(nil)
