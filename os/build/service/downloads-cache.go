package os_build_service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"slices"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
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
// 64-hex SHA-256 digest.
func ParseBuildrootHashContent(content []byte) map[string]string {
	// Parse each non-comment line and keep valid sha256 digests.
	out := make(map[string]string)
	for _, rawLine := range strings.Split(string(content), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if strings.ToLower(fields[0]) != "sha256" {
			continue
		}
		digest := strings.ToLower(fields[1])
		if !isValidSHA256Hex(digest) {
			continue
		}
		filename := path.Base(fields[2])
		if filename != "" && filename != "." && filename != "/" {
			out[filename] = digest
		}
	}
	return out
}

// isValidSHA256Hex reports whether s is a 64-character lowercase hexadecimal string.
func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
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

	// Fetch and SHA-256 verify every missing archive OUTSIDE any World lock.
	type verifiedArchive struct {
		relPath string
		data    []byte
	}
	var toMerge []verifiedArchive
	for _, req := range missing {
		expected := strings.ToLower(strings.TrimSpace(req.GetSha256()))
		if !isValidSHA256Hex(expected) {
			return nil, errors.Wrapf(
				ErrUnverifiedDownload,
				"archive %q (package %q) has no trusted pinned sha256 digest",
				req.GetFilename(),
				req.GetPackageName(),
			)
		}
		if fetcher == nil {
			fetcher = &HTTPDownloadFetcher{}
		}
		raw, ferr := fetcher.FetchArchive(ctx, req)
		if ferr != nil {
			return nil, ferr
		}
		sum := sha256.Sum256(raw)
		actual := hex.EncodeToString(sum[:])
		if actual != expected {
			return nil, errors.Wrapf(
				ErrCorruptDownload,
				"archive %q expected sha256 %s, got %s",
				req.GetFilename(),
				expected,
				actual,
			)
		}
		toMerge = append(toMerge, verifiedArchive{
			relPath: cacheArchiveRelPath(req),
			data:    raw,
		})
	}
	slices.SortFunc(toMerge, func(a, b verifiedArchive) int {
		return strings.Compare(a.relPath, b.relPath)
	})

	// Merge newly verified archives into the Space's growing UnixFS cache inside
	// a serialized World write transaction so concurrent planners never lose entries.
	pbTS := timestamp.New(now)
	var frozenRef *block.BlockRef
	if err := world.ExecTransaction(ctx, parentEngine, true, func(txCtx context.Context, ws world.WorldState) error {
		// Create the growing cache object if absent, otherwise merge into its latest root.
		existingObj, objExists, gerr := ws.GetObject(txCtx, resolvedKey)
		world.ReleaseObjectState(existingObj)
		if gerr != nil {
			return gerr
		}
		mergeIntoCursor := func(initRoot bool) func(bcs *block.Cursor) error {
			return func(bcs *block.Cursor) error {
				// Initialize root directory when newly created, then open FSTree for additive merge.
				if initRoot {
					rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0o755, pbTS)
					bcs.SetBlock(rootNode, true)
				}
				tree, terr := unixfs_block.NewFSTree(txCtx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
				if terr != nil {
					return terr
				}
				for _, item := range toMerge {
					if err := upsertArchiveInTree(txCtx, tree, item.relPath, item.data, pbTS); err != nil {
						return err
					}
				}
				return nil
			}
		}
		if !objExists {
			obj, ref, cerr := world.CreateWorldObject(txCtx, ws, resolvedKey, mergeIntoCursor(true))
			world.ReleaseObjectState(obj)
			if cerr != nil {
				return cerr
			}
			frozenRef = ref.GetRootRef()
		} else {
			objRef, _, aerr := world.AccessWorldObject(txCtx, ws, resolvedKey, true, mergeIntoCursor(false))
			if aerr != nil {
				return aerr
			}
			frozenRef = objRef.GetRootRef()
		}
		if err := world_types.SetObjectType(txCtx, ws, resolvedKey, downloadsCacheTypeID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return nil, errors.Wrap(err, "merge verified downloads into space cache")
	}

	return &DownloadsCacheResult{
		CacheKey:    resolvedKey,
		FrozenRef:   frozenRef.CloneVT(),
		AddedCount:  len(toMerge),
		ReusedCount: reusedCount,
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
		return ValidateWorldObjectKey(trimmed)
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
