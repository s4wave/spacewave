package os_build_service

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
	os_space "github.com/s4wave/spacewave/os/space"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

var (
	// ErrUnverifiedDownload is returned when a missing archive has no trusted
	// pinned SHA-256 digest in Buildroot/SkiffOS package metadata.
	ErrUnverifiedDownload = errors.New("os/build/service: download lacks trusted pinned sha256")
	// ErrCorruptDownload is returned when a fetched archive's SHA-256 digest
	// does not match its trusted pinned metadata digest.
	ErrCorruptDownload = errors.New("os/build/service: downloaded archive sha256 mismatch")
	// ErrDownloadFetchFailed is returned when fetching a missing archive fails.
	ErrDownloadFetchFailed = errors.New("os/build/service: download fetch failed")
)

const (
	// downloadsCacheTypeID is the World type for per-Space growing downloads caches.
	downloadsCacheTypeID = "unixfs/fs-node"
	// downloadsCacheKeyPrefix namespaces newly created Space downloads cache objects.
	downloadsCacheKeyPrefix = "os/downloads-cache/"
)

// EffectiveDownloadsMode resolves ws's downloads mode without migrating saved
// workspaces: an explicit mode wins; otherwise an existing fixed pin stays in
// FIXED_SNAPSHOT mode and workspaces without a pin default to SHARED_CACHE.
func EffectiveDownloadsMode(ws *os_workspace.SkiffOSWorkspace) os_workspace.DownloadsMode {
	if ws == nil {
		return os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE
	}
	if mode := ws.GetDownloadsMode(); mode != os_workspace.DownloadsMode_DOWNLOADS_MODE_UNKNOWN {
		return mode
	}
	if strings.TrimSpace(ws.GetDownloadsSourceKey()) != "" {
		return os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT
	}
	return os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE
}

// ParseBuildrootHashContent parses Buildroot .hash file lines of the form
// "<algo> <hex_digest> <filename>" and returns a map of filename -> lowercase
// 64-hex SHA-256 or 128-hex SHA-512 digest (preferring sha256 when both exist).
func ParseBuildrootHashContent(content []byte) map[string]string {
	// Parse each non-comment line and keep valid sha256 and sha512 digests.
	out := make(map[string]string)
	for rawLine := range strings.SplitSeq(string(content), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		algo := strings.ToLower(fields[0])
		digest := strings.ToLower(fields[1])
		filename := path.Base(fields[2])
		if filename == "" || filename == "." || filename == "/" {
			continue
		}
		switch algo {
		case "sha256":
			if os_workspace.IsLowerHex(digest, 64) {
				out[filename] = digest
			}
		case "sha512":
			if os_workspace.IsLowerHex(digest, 128) && out[filename] == "" {
				out[filename] = digest
			}
		}
	}
	return out
}

// isValidPinnedDigestHex reports whether s is a valid 64-hex SHA-256 or 128-hex SHA-512 digest.
func isValidPinnedDigestHex(s string) bool {
	return os_workspace.IsLowerHex(s, 64) || os_workspace.IsLowerHex(s, 128)
}

// verifyPinnedArchiveDigest verifies raw against a 64-hex SHA-256 or 128-hex SHA-512 digest.
func verifyPinnedArchiveDigest(raw []byte, expected string) (string, bool) {
	if len(expected) == 128 {
		sum := sha512.Sum512(raw)
		actual := hex.EncodeToString(sum[:])
		return actual, actual == expected
	}
	sum := sha256.Sum256(raw)
	actual := hex.EncodeToString(sum[:])
	return actual, actual == expected
}

// DownloadsCacheResult records the resolved downloads cache key and frozen
// immutable UnixFS root BlockRef for one build plan.
type DownloadsCacheResult struct {
	// CacheKey is the Space World object key holding the growing UnixFS cache.
	CacheKey string
	// FrozenRef is the immutable UnixFS root BlockRef frozen for this plan.
	FrozenRef *block.BlockRef
	// AddedCount is the number of newly verified archives merged into the cache.
	AddedCount int
	// ReusedCount is the number of required archives already present in the cache.
	ReusedCount int
}

// EnsureDownloadsInCache verifies every missing DownloadRequirement against its
// trusted pinned SHA-256 hash outside the sandbox, merges newly verified
// archives into the Space's growing UnixFS cache safely under concurrent writers,
// and returns the immutable frozen UnixFS root BlockRef for the plan.
func EnsureDownloadsInCache(
	ctx context.Context,
	parentEngine world.Engine,
	parentWS world.WorldState,
	wsKey string,
	cacheKey string,
	reqs []*DownloadRequirement,
	fetcher DownloadFetcher,
	now time.Time,
) (*DownloadsCacheResult, error) {
	// Resolve or allocate a Space downloads cache object key.
	if parentEngine == nil || parentWS == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "parent world engine and state are required")
	}
	resolvedKey, err := resolveDownloadsCacheKey(ctx, parentWS, wsKey, cacheKey)
	if err != nil {
		return nil, err
	}

	// Inspect the current UnixFS cache root to see which archives are already cached.
	existingRoot, exists, err := readDownloadsCacheRoot(ctx, parentWS, resolvedKey)
	if err != nil {
		return nil, err
	}
	missing, reusedCount, err := findMissingCacheArchives(ctx, parentWS, existingRoot, exists, reqs)
	if err != nil {
		return nil, err
	}

	// If every required archive is already cached and the cache object exists,
	// return the existing immutable root with zero network calls and zero writes.
	if len(missing) == 0 && exists && existingRoot != nil && !existingRoot.GetEmpty() {
		return &DownloadsCacheResult{
			CacheKey:    resolvedKey,
			FrozenRef:   existingRoot.CloneVT(),
			ReusedCount: reusedCount,
		}, nil
	}

	// Fetch and verify every missing archive OUTSIDE any World lock with bounded concurrency.
	toMerge, err := fetchAndVerifyMissingArchives(ctx, missing, fetcher)
	if err != nil {
		return nil, err
	}

	// Merge the archives into the growing cache, starting over from its new tree
	// whenever another planner changed the cache first, so no entry is lost.
	var frozenRef *block.BlockRef
	for {
		frozenRef, err = mergeDownloadsIntoCache(ctx, parentEngine, resolvedKey, toMerge, timestamp.New(now))
		if !errors.Is(err, errDownloadsCacheChanged) {
			break
		}
	}
	if err != nil {
		return nil, errors.Wrap(err, "merge verified downloads into space cache")
	}

	return &DownloadsCacheResult{
		CacheKey:    resolvedKey,
		FrozenRef:   frozenRef.CloneVT(),
		AddedCount:  len(toMerge),
		ReusedCount: reusedCount,
	}, nil
}

// errDownloadsCacheChanged is returned when another planner replaced the cache
// tree a merge was built on.
var errDownloadsCacheChanged = errors.New("os/build/service: downloads cache changed during the merge")

// mergeDownloadsIntoCache adds archives to the cacheKey tree and returns its new
// root. The archives can be gigabytes, so their blocks are written to staged
// storage and only the new root is set while holding the World writer. It
// returns errDownloadsCacheChanged if the cache no longer has the tree it read.
func mergeDownloadsIntoCache(
	ctx context.Context,
	engine world.Engine,
	cacheKey string,
	archives []verifiedDownloadArchive,
	pbTS *timestamp.Timestamp,
) (*block.BlockRef, error) {
	// Hold the staged blocks until the cache object refers to them.
	stage, err := engine.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	defer stage.Release()

	// Build the merged tree on the cache's current tree, or on an empty one.
	base, _, err := world.LookupRootRef(ctx, engine, cacheKey)
	if err != nil {
		return nil, err
	}
	merged, err := world.AccessObject(ctx, stage.AccessWorldState, base, func(bcs *block.Cursor) error {
		// Open the root directory, creating it for a new cache.
		if base.GetRootRef().GetEmpty() {
			bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0o755, pbTS), true)
		}
		tree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}

		// Add every archive the tree lacks.
		for _, item := range archives {
			if err := upsertArchiveInTree(ctx, tree, item.relPath, item.data, pbTS); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Point the cache at the merged tree if it still has the tree it was built on.
	err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		return replaceDownloadsCacheRoot(ctx, ws, cacheKey, base, merged)
	})
	if err != nil {
		return nil, err
	}
	return merged.GetRootRef(), nil
}

// replaceDownloadsCacheRoot sets the root of cacheKey from base to merged and
// records its World type. A nil base means the cache must not exist yet. It
// returns errDownloadsCacheChanged if the cache has another root.
func replaceDownloadsCacheRoot(
	ctx context.Context,
	ws world.WorldState,
	cacheKey string,
	base *bucket.ObjectRef,
	merged *bucket.ObjectRef,
) error {
	// Look up the cache object.
	obj, exists, err := ws.GetObject(ctx, cacheKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}

	// Create the object or replace the root the merge was built on.
	if !exists {
		if base != nil {
			return errDownloadsCacheChanged
		}
		created, err := ws.CreateObject(ctx, cacheKey, merged)
		world.ReleaseObjectState(created)
		if err != nil {
			return err
		}
	} else {
		current, _, err := obj.GetRootRef(ctx)
		if err != nil {
			return err
		}
		if base == nil || !current.EqualsRef(base) {
			return errDownloadsCacheChanged
		}
		if _, err := obj.SetRootRef(ctx, merged, current); err != nil {
			return err
		}
	}
	return world_types.SetObjectType(ctx, ws, cacheKey, downloadsCacheTypeID)
}

// verifiedDownloadArchive holds one verified archive payload ready for UnixFS merge.
type verifiedDownloadArchive struct {
	relPath string
	data    []byte
}

// fetchAndVerifyMissingArchives validates every missing requirement's pinned
// digest, fetches missing archives outside any World lock with bounded
// concurrency, verifies each payload digest, and returns sorted entries.
func fetchAndVerifyMissingArchives(
	ctx context.Context,
	missing []*DownloadRequirement,
	fetcher DownloadFetcher,
) ([]verifiedDownloadArchive, error) {
	// Fail closed immediately if any missing requirement lacks a pinned digest.
	if fetcher == nil {
		fetcher = &HTTPDownloadFetcher{}
	}
	for _, req := range missing {
		expected := strings.ToLower(strings.TrimSpace(req.GetSha256()))
		if !isValidPinnedDigestHex(expected) {
			return nil, errors.Wrapf(
				ErrUnverifiedDownload,
				"archive %q (package %q) has no trusted pinned sha256/sha512 digest",
				req.GetFilename(),
				req.GetPackageName(),
			)
		}
	}

	// Queue all missing archive indices for bounded parallel HTTP fetch.
	const maxWorkers = 6
	workers := min(len(missing), maxWorkers)
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan int, len(missing))
	for i := range missing {
		jobs <- i
	}
	close(jobs)

	// Run bounded workers and stop early on the first fetch or digest error.
	results := make([]verifiedDownloadArchive, len(missing))
	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup
	recordErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}
	for range workers {
		wg.Go(func() {
			for idx := range jobs {
				if fetchCtx.Err() != nil {
					return
				}
				entry, ferr := fetchAndVerifyOneArchive(fetchCtx, missing[idx], fetcher)
				if ferr != nil {
					recordErr(ferr)
					return
				}
				results[idx] = entry
			}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	// Sort verified entries by relative path for deterministic UnixFS merge order.
	slices.SortFunc(results, func(a, b verifiedDownloadArchive) int {
		return strings.Compare(a.relPath, b.relPath)
	})
	return results, nil
}

// fetchAndVerifyOneArchive downloads and verifies one archive against its pinned digest.
func fetchAndVerifyOneArchive(
	ctx context.Context,
	req *DownloadRequirement,
	fetcher DownloadFetcher,
) (verifiedDownloadArchive, error) {
	// Fetch raw bytes outside any lock and verify against the pinned SHA-256 or SHA-512 digest.
	expected := strings.ToLower(strings.TrimSpace(req.GetSha256()))
	raw, err := fetcher.FetchArchive(ctx, req)
	if err != nil {
		return verifiedDownloadArchive{}, err
	}
	if actual, ok := verifyPinnedArchiveDigest(raw, expected); !ok {
		return verifiedDownloadArchive{}, errors.Wrapf(
			ErrCorruptDownload,
			"archive %q expected digest %s, got %s",
			req.GetFilename(),
			expected,
			actual,
		)
	}
	return verifiedDownloadArchive{
		relPath: cacheArchiveRelPath(req),
		data:    raw,
	}, nil
}

// resolveExistingDownloadsCacheKey returns an existing Space downloads cache
// object key if one is configured or already exists in parentWS, or "" if none.
func resolveExistingDownloadsCacheKey(
	ctx context.Context,
	parentWS world.WorldState,
	explicitKey string,
) (string, error) {
	// Honor an explicit downloads_cache_key first, else find the Space's shared cache object.
	if trimmed := strings.TrimSpace(explicitKey); trimmed != "" {
		return os_space.ValidateObjectKey(trimmed)
	}
	keys, err := world_types.ListObjectsWithType(ctx, parentWS, downloadsCacheTypeID)
	if err != nil {
		return "", err
	}
	slices.Sort(keys)
	for _, k := range keys {
		if strings.HasPrefix(k, downloadsCacheKeyPrefix) {
			return k, nil
		}
	}
	return "", nil
}

// resolveDownloadsCacheKey validates an explicit cache key or allocates a new
// Space-scoped downloads cache key.
func resolveDownloadsCacheKey(
	ctx context.Context,
	parentWS world.WorldState,
	_ string,
	explicitKey string,
) (string, error) {
	// Reuse an explicit or existing Space downloads cache key when present.
	if existing, err := resolveExistingDownloadsCacheKey(ctx, parentWS, explicitKey); err == nil && existing != "" {
		return existing, nil
	} else if err != nil && strings.TrimSpace(explicitKey) != "" {
		return "", err
	}
	return downloadsCacheKeyPrefix + ulid.NewULID(), nil
}

// readDownloadsCacheRoot reads the current immutable UnixFS root BlockRef of cacheKey.
func readDownloadsCacheRoot(
	ctx context.Context,
	parentWS world.WorldState,
	cacheKey string,
) (*block.BlockRef, bool, error) {
	// Look up cacheKey in parentWS and extract its current root BlockRef.
	obj, exists, err := parentWS.GetObject(ctx, cacheKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, false, err
	}
	if !exists || obj == nil {
		return nil, false, nil
	}
	ref, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, false, err
	}
	return ref.GetRootRef(), true, nil
}

// findMissingCacheArchives returns the subset of reqs not yet present in existingRoot.
func findMissingCacheArchives(
	ctx context.Context,
	parentWS world.WorldState,
	existingRoot *block.BlockRef,
	exists bool,
	reqs []*DownloadRequirement,
) ([]*DownloadRequirement, int, error) {
	// If no cache root exists yet, every unique archive is missing.
	dedup := dedupeDownloadRequirements(reqs)
	if !exists || existingRoot == nil || existingRoot.GetEmpty() {
		return dedup, 0, nil
	}

	// Open the existing read-only UnixFS cache tree and check each requirement.
	var missing []*DownloadRequirement
	reused := 0
	if err := parentWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Start over on a replay.
		missing, reused = nil, 0

		// Open the existing UnixFS root tree and classify each archive as reused or missing.
		_, bcs := cs.BuildTransactionAtRef(nil, existingRoot)
		tree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}
		for _, req := range dedup {
			relPath := cacheArchiveRelPath(req)
			if _, ent, lerr := lookupUnixFSPath(tree, relPath); lerr == nil && ent != nil && ent.GetNodeType() != unixfs_block.NodeType_NodeType_DIRECTORY {
				reused++
				continue
			}
			// Also check flat filename for compatibility with imported dl trees.
			if flat := path.Base(relPath); flat != relPath {
				if _, ent, lerr := lookupUnixFSPath(tree, flat); lerr == nil && ent != nil && ent.GetNodeType() != unixfs_block.NodeType_NodeType_DIRECTORY {
					reused++
					continue
				}
			}
			missing = append(missing, req)
		}
		return nil
	}); err != nil {
		return nil, 0, errors.Wrap(err, "inspect existing downloads cache tree")
	}
	return missing, reused, nil
}

// dedupeDownloadRequirements returns unique requirements keyed by cacheArchiveRelPath.
func dedupeDownloadRequirements(reqs []*DownloadRequirement) []*DownloadRequirement {
	seen := make(map[string]struct{}, len(reqs))
	out := make([]*DownloadRequirement, 0, len(reqs))
	for _, r := range reqs {
		if r == nil || strings.TrimSpace(r.GetFilename()) == "" {
			continue
		}
		key := cacheArchiveRelPath(r)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, r)
	}
	return out
}

// cacheArchiveRelPath returns the clean Buildroot dl-relative path for req
// ("<package>/<filename>" when package_name is set, else "<filename>").
func cacheArchiveRelPath(req *DownloadRequirement) string {
	fname := path.Base(strings.TrimSpace(req.GetFilename()))
	pkg := strings.TrimSpace(req.GetPackageName())
	if pkg == "" || strings.ContainsAny(pkg, "/\\.") {
		return fname
	}
	return pkg + "/" + fname
}

// upsertArchiveInTree writes data at relPath inside tree if not already present,
// creating intermediate directories as needed without removing existing entries.
func upsertArchiveInTree(
	ctx context.Context,
	root *unixfs_block.FSTree,
	relPath string,
	data []byte,
	pbTS *timestamp.Timestamp,
) error {
	// Skip if an identical entry was already added by a concurrent planner.
	if _, ent, err := lookupUnixFSPath(root, relPath); err == nil && ent != nil && ent.GetNodeType() != unixfs_block.NodeType_NodeType_DIRECTORY {
		return nil
	}

	// Ensure intermediate directories exist and write the verified regular file.
	parts := strings.Split(strings.Trim(path.Clean(relPath), "/"), "/")
	cur := root
	for i := 0; i < len(parts)-1; i++ {
		dirName := parts[i]
		dirs, err := cur.Mkdir(0o755, pbTS, dirName)
		if err != nil {
			return errors.Wrapf(err, "ensure cache dir %q", dirName)
		}
		cur = dirs[dirName]
	}
	fileName := parts[len(parts)-1]
	fileTree, err := cur.Mknod(fileName, unixfs_block.NodeType_NodeType_FILE, nil, 0o644, pbTS)
	if err != nil {
		return errors.Wrapf(err, "create cache file %q", relPath)
	}
	return fileTree.InitFileWithBytes(ctx, data)
}

// ensureSharedDownloadsForGraph populates the Space's growing UnixFS downloads
// cache for SHARED_CACHE workspaces, verifies every missing archive against its
// pinned Buildroot .hash file, and freezes the resulting immutable UnixFS root
// into the disposable child Space as materialized["dl"].
func ensureSharedDownloadsForGraph(
	ctx context.Context,
	parentEngine world.Engine,
	parentWS world.WorldState,
	child *os_build.ChildSpace,
	resolved *ResolvedWorkspace,
	materialized map[string]*block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
	toolRoot *os_build.ToolRoot,
	fetcher DownloadFetcher,
	ts time.Time,
) error {
	// Skip fixed-snapshot workspaces or graphs that declare no downloads.
	if parentEngine == nil || parentWS == nil || child == nil || resolved == nil || graph == nil {
		return nil
	}
	if EffectiveDownloadsMode(resolved.Workspace) != os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE {
		return nil
	}
	if fetcher == nil && resolved.Workspace.GetDownloadsMode() != os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE {
		return nil
	}
	reqs := collectGraphDownloadRequirements(ctx, parentWS, child.WorldState, resolved, materialized, graph, toolRoot)
	if len(reqs) == 0 {
		return nil
	}

	// Ensure every required archive is verified and stored in the Space's growing cache.
	res, err := EnsureDownloadsInCache(
		ctx,
		parentEngine,
		parentWS,
		resolved.WorkspaceKey,
		resolved.DownloadsCacheKey,
		reqs,
		fetcher,
		ts,
	)
	if err != nil {
		return err
	}
	if res == nil || res.FrozenRef == nil || res.FrozenRef.GetEmpty() {
		return nil
	}

	// Freeze the immutable UnixFS root into the child Space and update Spec.Inputs.
	pin := res.FrozenRef.MarshalString()
	prevRef := findResolvedSourceRootRef(resolved.Sources, "dl")
	if prevRef == nil || prevRef.MarshalString() != pin || materialized["dl"] == nil || materialized["dl"].GetEmpty() {
		copied, merr := child.MaterializePinnedInputs(ctx, parentWS, []os_build.PinnedInput{{
			Name:      "dl",
			SourceKey: res.CacheKey,
			RootRef:   res.FrozenRef,
			Digest:    pin,
		}}, ts)
		if merr != nil {
			return merr
		}
		materialized["dl"] = copied["dl"]
	}
	upsertFrozenDownloadsInput(resolved, res.CacheKey, res.FrozenRef, pin)
	return nil
}

// collectGraphDownloadRequirements builds DownloadRequirements from graph and
// attaches trusted pinned SHA-256 digests parsed from Buildroot .hash files.
func collectGraphDownloadRequirements(
	ctx context.Context,
	parentWS world.WorldState,
	childWS world.WorldState,
	resolved *ResolvedWorkspace,
	materialized map[string]*block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
	toolRoot *os_build.ToolRoot,
) []*DownloadRequirement {
	// Collect unique hash file paths referenced by packages that declare downloads.
	hashPaths := make(map[string]struct{})
	var rawReqs []*DownloadRequirement
	for _, pkgName := range graph.Order {
		node := graph.Nodes[pkgName]
		if node == nil || len(node.Downloads) == 0 {
			continue
		}
		for _, hp := range node.Hashes {
			if trimmed := strings.TrimSpace(hp); trimmed != "" {
				hashPaths[trimmed] = struct{}{}
			}
		}
		dlDir := strings.TrimSpace(node.DlDir)
		if dlDir == "" {
			dlDir = pkgName
		}
		for _, dl := range node.Downloads {
			rawReqs = append(rawReqs, &DownloadRequirement{
				PackageName: dlDir,
				Filename:    dl.Source,
				Source:      dl.Source,
				Uris:        slices.Clone(dl.URIs),
			})
		}
	}
	if len(rawReqs) == 0 {
		return nil
	}

	// Parse trusted SHA-256 digests from pinned source trees and verified toolRoot.
	trustedHashes := loadTrustedBuildrootHashes(ctx, parentWS, childWS, resolved, materialized, hashPaths, toolRoot)
	for _, req := range rawReqs {
		fname := path.Base(strings.TrimSpace(req.GetFilename()))
		if sha := trustedHashes[fname]; sha != "" {
			req.Sha256 = sha
		}
	}
	return rawReqs
}

// loadTrustedBuildrootHashes reads and parses Buildroot .hash files from pinned
// UnixFS/Git source trees and the verified read-only toolRoot.
func loadTrustedBuildrootHashes(
	ctx context.Context,
	parentWS world.WorldState,
	childWS world.WorldState,
	resolved *ResolvedWorkspace,
	materialized map[string]*block.BlockRef,
	hashPaths map[string]struct{},
	toolRoot *os_build.ToolRoot,
) map[string]string {
	// Gather parent and child UnixFS roots for buildroot/skiffos source trees.
	out := make(map[string]string)
	if len(hashPaths) == 0 {
		return out
	}
	var parentRoots, childRoots []*block.BlockRef
	for _, name := range []string{"buildroot", "skiffos"} {
		if pRef := findResolvedSourceRootRef(resolved.Sources, name); pRef != nil && parentWS != nil {
			parentRoots = append(parentRoots, pRef)
			continue
		}
		if cRef := materialized[name]; cRef != nil && !cRef.GetEmpty() && childWS != nil {
			childRoots = append(childRoots, cRef)
		}
	}

	// Parse matching .hash files from parent/child UnixFS trees first.
	readHashFilesFromWorld(ctx, parentWS, parentRoots, hashPaths, out)
	readHashFilesFromWorld(ctx, childWS, childRoots, hashPaths, out)

	// Also parse any custom .hash files pinned in the workspace's composed cfg overrides.
	for _, src := range resolved.Sources {
		if src.Kind != sourceKindOverrides || src.OverrideFS == nil {
			continue
		}
		for fname, f := range src.OverrideFS {
			if !strings.HasSuffix(strings.ToLower(fname), ".hash") || f == nil {
				continue
			}
			for archive, digest := range ParseBuildrootHashContent(f.Data) {
				if out[archive] == "" {
					out[archive] = digest
				}
			}
		}
	}

	// Fall back to the verified read-only toolRoot's /opt/buildroot for remaining files.
	if toolRoot != nil && strings.TrimSpace(toolRoot.HostPath) != "" {
		brRoot := filepath.Join(toolRoot.HostPath, "opt", "buildroot")
		for hp := range hashPaths {
			cleaned := strings.TrimPrefix(path.Clean("/"+hp), "/")
			if cleaned == "" || strings.Contains(cleaned, "..") {
				continue
			}
			full := filepath.Join(brRoot, filepath.FromSlash(cleaned))
			raw, err := os.ReadFile(full) //nolint:gosec // verified read-only toolRoot path
			if err != nil {
				continue
			}
			for fname, digest := range ParseBuildrootHashContent(raw) {
				if out[fname] == "" {
					out[fname] = digest
				}
			}
		}
	}
	return out
}

// readHashFilesFromWorld reads Buildroot .hash files from roots in ws into out.
func readHashFilesFromWorld(
	ctx context.Context,
	ws world.WorldState,
	roots []*block.BlockRef,
	hashPaths map[string]struct{},
	out map[string]string,
) {
	// Skip when no world state or source roots are available.
	if ws == nil || len(roots) == 0 {
		return
	}
	var parsed map[string]string
	_ = ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Reset callback-local digests on each replay attempt.
		parsed = make(map[string]string)
		trees := make([]*unixfs_block.FSTree, 0, len(roots)*2)
		for _, ref := range roots {
			_, bcs := cs.BuildTransactionAtRef(nil, ref)
			tree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
			if err != nil {
				continue
			}
			trees = append(trees, tree)
			if brSub, _, lerr := lookupUnixFSPath(tree, "buildroot"); lerr == nil && brSub != nil {
				trees = append(trees, brSub)
			}
		}
		for hp := range hashPaths {
			raw := readFileBytesFromTrees(ctx, trees, hp)
			if len(raw) == 0 {
				continue
			}
			for fname, digest := range ParseBuildrootHashContent(raw) {
				if out[fname] == "" && parsed[fname] == "" {
					parsed[fname] = digest
				}
			}
		}
		return nil
	})
	for fname, digest := range parsed {
		if out[fname] == "" {
			out[fname] = digest
		}
	}
}

// readFileBytesFromTrees reads a bounded regular file (up to 1 MiB) from trees.
func readFileBytesFromTrees(ctx context.Context, trees []*unixfs_block.FSTree, relPath string) []byte {
	// Normalize relPath and reject traversal or absolute paths.
	trimmed := strings.TrimPrefix(strings.TrimSpace(relPath), "./")
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "..") {
		return nil
	}
	for _, tree := range trees {
		_, dirent, err := lookupUnixFSPath(tree, trimmed)
		if err != nil || dirent == nil || dirent.GetNodeRef().GetEmpty() {
			continue
		}
		fileTree, ferr := tree.OpenVersion(ctx, dirent.GetNodeRef())
		if ferr != nil {
			continue
		}
		fh, herr := fileTree.BuildFileHandle(ctx)
		if herr != nil {
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(fh, 1<<20))
		_ = fh.Close()
		if rerr == nil && len(raw) > 0 {
			return raw
		}
	}
	return nil
}

// upsertFrozenDownloadsInput updates or appends the immutable "dl" entry in
// resolved.Sources and resolved.Spec.Inputs after EnsureDownloadsInCache.
func upsertFrozenDownloadsInput(resolved *ResolvedWorkspace, cacheKey string, frozenRef *block.BlockRef, pin string) {
	// Update existing "dl" entry in resolved.Sources or append a new one.
	updatedSource := false
	for i := range resolved.Sources {
		if resolved.Sources[i].Name == "dl" {
			resolved.Sources[i].SourceKey = cacheKey
			resolved.Sources[i].Kind = sourceKindUnixFS
			resolved.Sources[i].Pin = pin
			resolved.Sources[i].RootRef = frozenRef.CloneVT()
			updatedSource = true
			break
		}
	}
	if !updatedSource {
		resolved.Sources = append(resolved.Sources, ResolvedInput{
			Name:      "dl",
			SourceKey: cacheKey,
			Kind:      sourceKindUnixFS,
			Pin:       pin,
			RootRef:   frozenRef.CloneVT(),
		})
	}

	// Update existing "dl" entry in resolved.Spec.Inputs or append a new one.
	frozenInput := os_build.PinnedInput{
		Name:      "dl",
		SourceKey: cacheKey,
		RootRef:   frozenRef.CloneVT(),
		Digest:    pin,
	}
	updatedInput := false
	for i := range resolved.Spec.Inputs {
		if resolved.Spec.Inputs[i].Name == "dl" {
			resolved.Spec.Inputs[i] = frozenInput
			updatedInput = true
			break
		}
	}
	if !updatedInput {
		resolved.Spec.Inputs = append(resolved.Spec.Inputs, frozenInput)
	}
}
