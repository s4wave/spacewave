package os_build_service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	os_build "github.com/s4wave/spacewave/os/build"
)

const (
	// defaultReadRunFileMaxBytes is the default bounded slice size (64 KiB).
	defaultReadRunFileMaxBytes = 64 * 1024
	// maxReadRunFileBytes caps a single ReadRunFile response at 1 MiB.
	maxReadRunFileBytes = 1024 * 1024
	// maxBrowseSpaceCacheEntries bounds how many terminal read-only child Spaces
	// remain mounted for sequential or pipelined ReadRunFile streaming.
	maxBrowseSpaceCacheEntries = 4
)

// BrowseRunTree lists sorted directory entries inside a verified child-Space
// UnixFS tree belonging to a build run (step input, step output, or artifact).
func (s *Service) BrowseRunTree(
	ctx context.Context,
	req *BrowseRunTreeRequest,
) (*BrowseRunTreeResponse, error) {
	// Enforce Space caller authorization and validate run identity.
	if err := s.requireCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return nil, errors.Wrap(ErrRunNotFound, "run_id is required")
	}
	cleanPath, err := cleanBrowsePath(req.GetPath())
	if err != nil {
		return nil, err
	}

	// Open the run's isolated child Space and resolve a verified UnixFS root BlockRef.
	childWS, rootRef, verified, release, err := s.resolveRunTreeRoot(
		ctx,
		req.GetRunId(),
		req.GetChildSpaceId(),
		req.GetRootRef(),
		req.GetStepName(),
		req.GetArtifactName(),
	)
	if err != nil {
		return nil, err
	}
	defer release()

	// Traverse to cleanPath inside childWS and list its directory entries.
	var entries []*RunTreeEntry
	if err := childWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Start over on a replay.
		entries = nil

		// Open the root FSTree and navigate to cleanPath when non-empty.
		_, bcs := cs.BuildTransactionAtRef(nil, rootRef)
		tree, terr := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if terr != nil {
			return errors.Wrap(terr, "open run unixfs root directory")
		}
		targetDir := tree
		if cleanPath != "" {
			sub, ent, lerr := resolveUnixFSChildTree(tree, cleanPath)
			if lerr != nil {
				return lerr
			}
			if sub == nil || ent == nil || ent.GetNodeType() != unixfs_block.NodeType_NodeType_DIRECTORY {
				return errors.Errorf("path %q is not a directory", cleanPath)
			}
			targetDir = sub
		}

		// Collect directory entries with metadata and sort dirs before files.
		for _, de := range targetDir.DirectoryEntries {
			name := de.GetName()
			if name == "" {
				continue
			}
			entryPath := name
			if cleanPath != "" {
				entryPath = cleanPath + "/" + name
			}
			isDir := de.GetNodeType() == unixfs_block.NodeType_NodeType_DIRECTORY
			var size int64
			var mode uint32
			var symTarget string
			if childTree, _, cerr := targetDir.LookupFollowDirent(name); cerr == nil && childTree != nil {
				if !isDir && de.GetNodeType() == unixfs_block.NodeType_NodeType_FILE {
					size = int64(childTree.FileSize()) //nolint:gosec // file sizes fit in int64
				}
				if perm, perr := childTree.GetPermissions(); perr == nil {
					mode = uint32(perm)
				}
				if de.GetNodeType() == unixfs_block.NodeType_NodeType_SYMLINK {
					if parts, isAbs, serr := childTree.Readlink(); serr == nil {
						symTarget = strings.Join(parts, "/")
						if isAbs {
							symTarget = "/" + symTarget
						}
					}
				}
			}
			entries = append(entries, &RunTreeEntry{
				Name:          name,
				Path:          entryPath,
				IsDir:         isDir,
				Size:          size,
				Mode:          mode,
				SymlinkTarget: symTarget,
			})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	slices.SortFunc(entries, func(a, b *RunTreeEntry) int {
		if a.GetIsDir() != b.GetIsDir() {
			if a.GetIsDir() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.GetName(), b.GetName())
	})
	return &BrowseRunTreeResponse{
		RootRef:  rootRef.MarshalString(),
		Path:     cleanPath,
		Verified: verified,
		Entries:  entries,
	}, nil
}

// ReadRunFile reads a bounded byte slice from a regular file inside a verified
// child-Space UnixFS tree belonging to a build run.
func (s *Service) ReadRunFile(
	ctx context.Context,
	req *ReadRunFileRequest,
) (*ReadRunFileResponse, error) {
	// Enforce Space caller authorization and validate run ID and file path.
	if err := s.requireCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return nil, errors.Wrap(ErrRunNotFound, "run_id is required")
	}
	cleanPath, err := cleanBrowsePath(req.GetPath())
	if err != nil {
		return nil, err
	}
	if cleanPath == "" {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "file path is required")
	}
	maxBytes := int(req.GetMaxBytes())
	if maxBytes <= 0 {
		maxBytes = defaultReadRunFileMaxBytes
	}
	if maxBytes > maxReadRunFileBytes {
		maxBytes = maxReadRunFileBytes
	}

	// Open the run's isolated child Space and resolve a verified UnixFS root BlockRef.
	childWS, rootRef, verified, release, err := s.resolveRunTreeRoot(
		ctx,
		req.GetRunId(),
		req.GetChildSpaceId(),
		req.GetRootRef(),
		req.GetStepName(),
		req.GetArtifactName(),
	)
	if err != nil {
		return nil, err
	}
	defer release()

	// Locate the regular file and read only the requested [offset, offset+maxBytes) slice.
	offset := req.GetOffset()
	var (
		data      []byte
		totalSize int64
		eof       bool
		digest    string
	)
	if err := childWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the root FSTree and resolve cleanPath to a regular file.
		_, bcs := cs.BuildTransactionAtRef(nil, rootRef)
		tree, terr := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if terr != nil {
			return errors.Wrap(terr, "open run unixfs root directory")
		}
		fileTree, ent, lerr := resolveUnixFSChildTree(tree, cleanPath)
		if lerr != nil {
			return lerr
		}
		if fileTree == nil || ent == nil || ent.GetNodeType() != unixfs_block.NodeType_NodeType_FILE {
			return errors.Errorf("path %q is not a regular file", cleanPath)
		}
		totalSize = int64(fileTree.FileSize()) //nolint:gosec // file sizes fit in int64
		if int64(offset) >= totalSize {        //nolint:gosec // checked against totalSize
			eof = true
			return nil
		}

		// Stream only the bounded slice starting at offset via the UnixFS file handle.
		fh, herr := fileTree.BuildFileHandle(ctx)
		if herr != nil {
			return herr
		}
		if offset > 0 {
			if _, serr := fh.Seek(int64(offset), io.SeekStart); serr != nil { //nolint:gosec // bounded by totalSize
				return serr
			}
		}

		// Read the exact bounded slice and fail closed if the handle truncates early.
		readLen := min(int64(maxBytes), totalSize-int64(offset)) //nolint:gosec // bounded by totalSize
		buf := make([]byte, readLen)
		n, rerr := io.ReadFull(fh, buf)
		if readLen > 0 && rerr != nil {
			return rerr
		}
		data = buf[:n]
		eof = int64(offset)+int64(n) >= totalSize //nolint:gosec // bounded by totalSize
		if offset == 0 && eof {
			sum := sha256.Sum256(data)
			digest = hex.EncodeToString(sum[:])
		}
		return nil
	}); err != nil {
		return nil, err
	}
	isBinary := bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)
	return &ReadRunFileResponse{
		RootRef:   rootRef.MarshalString(),
		Path:      cleanPath,
		Offset:    offset,
		TotalSize: totalSize,
		Eof:       eof,
		IsBinary:  isBinary,
		Data:      data,
		Sha256:    digest,
		Verified:  verified,
	}, nil
}

// resolveRunTreeRoot opens the run's child Space (enforcing parent ownership)
// and resolves either an explicitly requested root_ref (verified to belong to
// this run's task inputs, outputs, or artifacts) or a (step_name, artifact_name)
// pair.
// cachedBrowseSpace keeps one verified terminal child Space mounted across
// sequential or pipelined ReadRunFile chunks, ref-counted for safe concurrent use.
type cachedBrowseSpace struct {
	key      string
	childWS  world.WorldState
	plan     *os_build.Plan
	snap     *os_build.RunSnapshot
	release  func()
	refs     int
	evicted  bool
	lastUsed time.Time
}

// acquireCachedBrowseSpace returns an active ref-counted cached browse entry
// for (runID, childSpaceID) when present.
func (s *Service) acquireCachedBrowseSpace(runID, childSpaceID string) (*cachedBrowseSpace, func()) {
	// Look up the cached entry and increment its active reader count.
	key := strings.TrimSpace(runID) + "\x00" + strings.TrimSpace(childSpaceID)
	s.mu.Lock()
	if s.browseCacheClosed {
		s.mu.Unlock()
		return nil, nil
	}
	entry := s.browseCache[key]
	if entry == nil {
		s.mu.Unlock()
		return nil, nil
	}

	// Increment active reader ref count and refresh LRU timestamp.
	entry.refs++
	entry.lastUsed = s.nowFn()
	s.mu.Unlock()
	return entry, func() { s.releaseBrowseSpaceEntry(entry) }
}

// releaseBrowseSpaceEntry decrements entry's ref count and releases its mount
// once it has been evicted and no readers remain.
func (s *Service) releaseBrowseSpaceEntry(entry *cachedBrowseSpace) {
	// Decrement the active reader count and release an evicted mount when idle.
	var toRelease func()
	s.mu.Lock()
	entry.refs--
	if entry.evicted && entry.refs == 0 {
		toRelease = entry.release
		entry.release = nil
	}
	s.mu.Unlock()
	if toRelease != nil {
		toRelease()
	}
}

// storeCachedBrowseSpace inserts a verified terminal child Space into browseCache,
// returning a ref-counted release closure for the current caller and evicting
// the least-recently-used entry if the cache exceeds maxBrowseSpaceCacheEntries.
func (s *Service) storeCachedBrowseSpace(
	runID string,
	childSpaceID string,
	childWS world.WorldState,
	plan *os_build.Plan,
	snap *os_build.RunSnapshot,
	release func(),
) func() {
	// Install the entry or discard the duplicate mount if another caller raced us.
	key := strings.TrimSpace(runID) + "\x00" + strings.TrimSpace(childSpaceID)
	var evictReleases []func()
	s.mu.Lock()
	if s.browseCacheClosed || s.browseCache[key] != nil {
		s.mu.Unlock()
		return release
	}
	entry := &cachedBrowseSpace{
		key:      key,
		childWS:  childWS,
		plan:     plan,
		snap:     snap,
		release:  release,
		refs:     1,
		lastUsed: s.nowFn(),
	}
	s.browseCache[key] = entry

	// Evict the oldest entry when the bounded cache limit is exceeded.
	for len(s.browseCache) > maxBrowseSpaceCacheEntries {
		var oldestKey string
		var oldest *cachedBrowseSpace
		for k, cand := range s.browseCache {
			if k == key {
				continue
			}
			if oldest == nil || cand.lastUsed.Before(oldest.lastUsed) {
				oldestKey = k
				oldest = cand
			}
		}
		if oldest == nil {
			break
		}
		delete(s.browseCache, oldestKey)
		oldest.evicted = true
		if oldest.refs == 0 && oldest.release != nil {
			evictReleases = append(evictReleases, oldest.release)
			oldest.release = nil
		}
	}
	s.mu.Unlock()
	for _, fn := range evictReleases {
		fn()
	}
	return func() { s.releaseBrowseSpaceEntry(entry) }
}

// isDefinitivelyImmutableBrowseSnapshot reports whether rawSnap represents a
// finalized terminal run whose persisted audit and handoff gates have completed.
func isDefinitivelyImmutableBrowseSnapshot(rawSnap *os_build.RunSnapshot, rec *BuildRunRecord) bool {
	if rawSnap == nil || rec == nil || !rawSnap.Phase.IsTerminal() {
		return false
	}
	if rec.GetRequiresGraphAudit() && !rec.GetGraphAuditVerified() {
		return false
	}
	if rec.GetRequiresSystemSourcesHandoff() && !rec.GetHandoffCompleted() {
		return false
	}
	return true
}

// closeBrowseCache evicts every cached browse child Space and releases mounts
// with zero active readers.
func (s *Service) closeBrowseCache() {
	// Evict every cached mount and collect idle release hooks under lock.
	var toRelease []func()
	s.mu.Lock()
	s.browseCacheClosed = true
	for k, entry := range s.browseCache {
		delete(s.browseCache, k)
		entry.evicted = true
		if entry.refs == 0 && entry.release != nil {
			toRelease = append(toRelease, entry.release)
			entry.release = nil
		}
	}
	s.mu.Unlock()
	for _, fn := range toRelease {
		fn()
	}
}

func (s *Service) resolveRunTreeRoot(
	ctx context.Context,
	runID string,
	childSpaceID string,
	wantRootRef string,
	stepName string,
	artifactName string,
) (world.WorldState, *block.BlockRef, bool, func(), error) {
	// Reuse an already-mounted verified terminal child Space when available.
	var (
		childWS world.WorldState
		plan    *os_build.Plan
		rawSnap *os_build.RunSnapshot
		release func()
	)
	if cached, rel := s.acquireCachedBrowseSpace(runID, childSpaceID); cached != nil {
		childWS = cached.childWS
		plan = cached.plan
		rawSnap = cached.snap
		release = rel
	} else {
		// Open child Space World and inspect the run state.
		var rec *BuildRunRecord
		var err error
		childWS, plan, rec, release, err = s.resolveChildWorldAndPlan(ctx, runID, childSpaceID)
		if err != nil {
			return nil, nil, false, nil, err
		}
		if run, ok := s.getRun(runID); ok {
			rawSnap = run.rawSnapshot()
		}
		if rawSnap == nil {
			rawSnap, err = os_build.InspectRun(ctx, childWS, plan)
			if err != nil {
				release()
				return nil, nil, false, nil, err
			}
			applyPersistedRunRecordState(rawSnap, rec, true)
			if attachErr := attachPersistedHandoffOutputs(ctx, childWS, rawSnap, rec); attachErr != nil {
				release()
				return nil, nil, false, nil, attachErr
			}
			if isDefinitivelyImmutableBrowseSnapshot(rawSnap, rec) {
				release = s.storeCachedBrowseSpace(runID, childSpaceID, childWS, plan, rawSnap, release)
			}
		}
	}
	verified := rawSnap.Phase == os_build.PhaseSucceeded && rawSnap.OutputsVerified

	// If root_ref is specified, verify it belongs to one of this run's task inputs/outputs.
	if trimmedRef := strings.TrimSpace(wantRootRef); trimmedRef != "" {
		if matched := findAllowedRunRef(rawSnap, trimmedRef); matched != nil {
			return childWS, matched, verified, release, nil
		}
		release()
		return nil, nil, false, nil, errors.Wrapf(ErrAccessDenied, "root_ref %q does not belong to run %q", trimmedRef, runID)
	}

	// Otherwise resolve by (step_name, artifact_name), defaulting to PrimaryOutputTree.
	treeName := strings.TrimSpace(artifactName)
	if treeName == "" {
		treeName = plan.PrimaryOutputTree
	}
	ref, err := findTaskOutputRef(rawSnap, plan, strings.TrimSpace(stepName), treeName)
	if err != nil {
		release()
		return nil, nil, false, nil, err
	}
	return childWS, ref, verified, release, nil
}

// findAllowedRunRef returns the matching BlockRef if wantRef is present among
// rawSnap's task inputs, task outputs, or verified artifacts.
func findAllowedRunRef(rawSnap *os_build.RunSnapshot, wantRef string) *block.BlockRef {
	if rawSnap == nil {
		return nil
	}
	for _, ts := range rawSnap.Tasks {
		if ts == nil {
			continue
		}
		for _, ref := range ts.OutputRefs {
			if ref != nil && !ref.GetEmpty() && ref.MarshalString() == wantRef {
				return ref
			}
		}
		for _, ref := range ts.InputRefs {
			if ref != nil && !ref.GetEmpty() && ref.MarshalString() == wantRef {
				return ref
			}
		}
	}
	return nil
}

// resolveUnixFSChildTree walks cleanPath segment by segment from root and
// returns the target child's FSTree and Dirent.
func resolveUnixFSChildTree(root *unixfs_block.FSTree, cleanPath string) (*unixfs_block.FSTree, *unixfs_block.Dirent, error) {
	// Walk every path segment using LookupFollowDirent.
	cur := root
	var lastEnt *unixfs_block.Dirent
	for seg := range strings.SplitSeq(cleanPath, "/") {
		if seg == "" {
			continue
		}
		next, ent, err := cur.LookupFollowDirent(seg)
		if err != nil {
			return nil, nil, err
		}
		if next == nil || ent == nil {
			return nil, nil, errors.Errorf("path %q not found", cleanPath)
		}
		cur = next
		lastEnt = ent
	}
	return cur, lastEnt, nil
}

// cleanBrowsePath normalizes a relative UnixFS path and rejects traversal.
func cleanBrowsePath(raw string) (string, error) {
	// Reject backslashes and parent-directory traversal segments.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" || trimmed == "." {
		return "", nil
	}
	if strings.Contains(trimmed, "\\") {
		return "", errors.Wrapf(os_build.ErrInvalidSpec, "invalid browse path %q", raw)
	}
	if slices.Contains(strings.Split(trimmed, "/"), "..") {
		return "", errors.Wrapf(os_build.ErrInvalidSpec, "path traversal rejected in %q", raw)
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+trimmed), "/")
	if cleaned == "." {
		return "", nil
	}
	return cleaned, nil
}
