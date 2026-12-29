package space_backup

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/scrub"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/packfile"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	"github.com/sirupsen/logrus"
)

// unixfsTypeIDs lists the World object type IDs restored as UnixFS trees.
var unixfsTypeIDs = []string{
	unixfs_block.FSNodeTypeID,
	unixfs_block.FSObjectTypeID,
	unixfs_block.FSHostVolumeTypeID,
}

// MountedBackup holds a read-only mount of one unsealed backup Snapshot over
// a single shared OpenReadOnly PackStore and mounted World engine. Sharing one
// PackStore keeps the in-memory pack index warm across every restored object
// so ListObjects runs O(1) times regardless of object count.
type MountedBackup struct {
	// le receives diagnostic logs.
	le *logrus.Entry
	// indexKey is the snapshot object key relative to the backup prefix.
	indexKey string
	// snapshot is the unsealed backup Snapshot.
	snapshot *Snapshot
	// store is the single shared read-only PackStore backing engine.
	store *block_store_s3.PackStore
	// engine is the read-only World engine mounted over store.
	engine *world_block.Engine
	// closed tracks whether Close has released resources.
	closed bool
}

// Mount resolves snapshotName (or the newest index when empty), reads and
// unseals the Index, and opens a single shared OpenReadOnly PackStore and
// read-only World engine over it.
func Mount(
	ctx context.Context,
	le *logrus.Entry,
	objects block_store_s3.ObjectStore,
	bucketName, prefix, snapshotName string,
	unseal func(*Index) (*Snapshot, error),
) (*MountedBackup, error) {
	// Validate inputs before touching the object store.
	if objects == nil || unseal == nil {
		return nil, errors.New("object store and unseal function are required")
	}

	// Select and read the requested or newest backup index.
	var key string
	var err error
	if snapshotName != "" {
		key, err = IndexKeyOf(prefix, snapshotName)
	} else {
		key, err = NewestIndexKey(ctx, objects, bucketName, prefix)
	}
	if err != nil {
		return nil, err
	}
	index, err := ReadIndex(ctx, objects, bucketName, key)
	if err != nil {
		return nil, err
	}

	// Unseal the snapshot and mount it over one shared PackStore.
	snapshot, err := unseal(index)
	if err != nil {
		return nil, err
	}
	mounted, err := MountSnapshot(ctx, le, objects, bucketName, prefix, strings.TrimPrefix(key, prefix), snapshot)
	if err != nil {
		ScrubSnapshotSecrets(snapshot)
		return nil, err
	}
	return mounted, nil
}

// MountSnapshot mounts an already-unsealed Snapshot over one shared
// OpenReadOnly PackStore and read-only World engine.
func MountSnapshot(
	ctx context.Context,
	le *logrus.Entry,
	objects block_store_s3.ObjectStore,
	bucketName, prefix, indexKey string,
	snapshot *Snapshot,
) (*MountedBackup, error) {
	// Validate the object store and snapshot before opening the pack store.
	if objects == nil {
		return nil, errors.New("object store is required")
	}
	if snapshot.GetWorld().GetRootRef().GetRootRef().GetEmpty() {
		return nil, errors.New("backup snapshot names no world root")
	}
	if err := ValidateSnapshotSecrets(snapshot); err != nil {
		return nil, err
	}
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}

	// Open one shared read-only PackStore and mount the World root over it.
	store := OpenReadOnly(le, objects, bucketName, prefix)
	engine, err := world_block.OpenSnapshot(ctx, le, store, snapshot.GetWorld().GetRootRef())
	if err != nil {
		store.Close()
		return nil, err
	}
	return &MountedBackup{
		le:       le,
		indexKey: indexKey,
		snapshot: snapshot,
		store:    store,
		engine:   engine,
	}, nil
}

// IndexKey returns the mounted snapshot key relative to the backup prefix.
func (m *MountedBackup) IndexKey() string {
	return m.indexKey
}

// Snapshot returns the unsealed backup Snapshot.
func (m *MountedBackup) Snapshot() *Snapshot {
	return m.snapshot
}

// Engine returns the read-only World engine mounted over the shared PackStore.
func (m *MountedBackup) Engine() *world_block.Engine {
	return m.engine
}

// PackStore returns the single shared OpenReadOnly PackStore.
func (m *MountedBackup) PackStore() *block_store_s3.PackStore {
	return m.store
}

// Secrets returns cloned copies of all decrypted SecretBackupEntry records in
// the snapshot. Callers should scrub each payload value once done.
func (m *MountedBackup) Secrets() []*SecretBackupEntry {
	entries := m.snapshot.GetSecrets()
	out := make([]*SecretBackupEntry, len(entries))
	for i, entry := range entries {
		out[i] = entry.CloneVT()
	}
	return out
}

// Secret returns a cloned copy of the decrypted SecretBackupEntry for
// objectKey, if present in the snapshot.
func (m *MountedBackup) Secret(objectKey string) (*SecretBackupEntry, bool) {
	for _, entry := range m.snapshot.GetSecrets() {
		if entry.GetObjectKey() == objectKey {
			return entry.CloneVT(), true
		}
	}
	return nil, false
}

// SkippedSecrets returns cloned copies of all unauthorized secrets recorded as
// skipped at backup time.
func (m *MountedBackup) SkippedSecrets() []*SkippedSecret {
	skipped := m.snapshot.GetSkippedSecrets()
	out := make([]*SkippedSecret, len(skipped))
	for i, entry := range skipped {
		out[i] = entry.CloneVT()
	}
	return out
}

// Close scrubs in-memory secret bytes, closes the read-only World engine, and
// releases the shared PackStore.
func (m *MountedBackup) Close() error {
	// Make repeated Close calls a safe no-op.
	if m.closed {
		return nil
	}
	m.closed = true

	// Scrub secret payloads and close the engine before releasing the store.
	ScrubSnapshotSecrets(m.snapshot)
	var err error
	if m.engine != nil {
		err = m.engine.Close()
	}
	if m.store != nil {
		m.store.Close()
	}
	return err
}

// Inventory lists all UnixFS trees, git/repo objects, and spacewave/secret
// objects present in the mounted World root.
func (m *MountedBackup) Inventory(ctx context.Context) (*SpaceInventory, error) {
	// Open one read transaction on the mounted read-only World.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	return m.inventoryTx(ctx, tx)
}

// RestoreUnixFS extracts one UnixFS directory object from the mounted backup
// into destDir using opts (such as PreserveXattrs and PreserveLinkTarget).
func (m *MountedBackup) RestoreUnixFS(
	ctx context.Context,
	objectKey, destDir string,
	opts unixfs_sync.SyncOptions,
) error {
	// Reject restoring onto a symbolic link target.
	if err := rejectSymlinkTarget(destDir); err != nil {
		return err
	}

	// Open one read transaction and extract the requested UnixFS directory.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return m.restoreUnixFSTx(ctx, tx, objectKey, destDir, opts)
}

// RestoreGitRepo extracts one git/repo World object into an on-disk Git
// repository at destDir. When bare is false and HEAD resolves to a commit, the
// working tree is checked out as well.
func (m *MountedBackup) RestoreGitRepo(ctx context.Context, objectKey, destDir string, bare bool) error {
	// Reject restoring onto a symbolic link target.
	if err := rejectSymlinkTarget(destDir); err != nil {
		return err
	}

	// Open one read transaction and extract the requested Git repository.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return m.restoreGitRepoTx(ctx, tx, objectKey, destDir, bare)
}

// RestoreAll restores every UnixFS tree and git/repo object in the mounted
// backup into destDir over the single shared PackStore and read transaction,
// and delivers each sealed Secret to opts.OnSecret when set.
func (m *MountedBackup) RestoreAll(
	ctx context.Context,
	destDir string,
	opts RestoreOptions,
) (*RestoreResult, error) {
	// Validate and create the destination root without traversing a symlink.
	if destDir == "" {
		return nil, errors.New("restore destination directory is required")
	}
	if err := rejectSymlinkTarget(destDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return nil, errors.Wrap(err, "create restore destination")
	}
	canonDest, err := canonicalizeBaseDir(destDir)
	if err != nil {
		return nil, errors.Wrap(err, "canonicalize restore destination")
	}

	// Open one read transaction and inventory the Space World.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	inv, err := m.inventoryTx(ctx, tx)
	if err != nil {
		return nil, err
	}

	// Reject overlapping ancestor/descendant object keys before creating any files.
	if err := validateDisjointObjectKeys(inv.UnixFSKeys); err != nil {
		return nil, errors.Wrap(err, "unixfs object keys")
	}
	if err := validateDisjointObjectKeys(inv.GitRepoKeys); err != nil {
		return nil, errors.Wrap(err, "git repo object keys")
	}

	// Restore every UnixFS object under destDir/unixfs/.
	result := &RestoreResult{
		IndexKey:       m.indexKey,
		Seqno:          m.snapshot.GetWorld().GetSeqno(),
		UnixFS:         make(map[string]string, len(inv.UnixFSKeys)),
		GitRepos:       make(map[string]string, len(inv.GitRepoKeys)),
		Secrets:        make([]string, 0, len(m.snapshot.GetSecrets())),
		SkippedSecrets: m.SkippedSecrets(),
	}
	unixfsBase, err := confinedDestPath(canonDest, "unixfs")
	if err != nil {
		return nil, errors.Wrap(err, "unixfs restore root")
	}
	for _, key := range inv.UnixFSKeys {
		target, err := confinedDestPath(unixfsBase, key)
		if err != nil {
			return nil, errors.Wrapf(err, "unixfs object %s", key)
		}
		if err := m.restoreUnixFSTx(ctx, tx, key, target, opts.UnixFSOptions); err != nil {
			return nil, errors.Wrapf(err, "restore unixfs %s", key)
		}
		result.UnixFS[key] = target
	}

	// Restore every git/repo object under destDir/git/.
	gitBase, err := confinedDestPath(canonDest, "git")
	if err != nil {
		return nil, errors.Wrap(err, "git restore root")
	}
	for _, key := range inv.GitRepoKeys {
		target, err := confinedDestPath(gitBase, key)
		if err != nil {
			return nil, errors.Wrapf(err, "git repo %s", key)
		}
		if err := m.restoreGitRepoTx(ctx, tx, key, target, opts.BareGitRepos); err != nil {
			return nil, errors.Wrapf(err, "restore git repo %s", key)
		}
		result.GitRepos[key] = target
	}

	// Deliver cloned sealed secrets to opts.OnSecret without writing them to disk.
	for _, entry := range m.snapshot.GetSecrets() {
		result.Secrets = append(result.Secrets, entry.GetObjectKey())
		if opts.OnSecret != nil {
			cloned := entry.CloneVT()
			cbErr := opts.OnSecret(cloned)
			scrub.Scrub(cloned.GetPayload().GetValue())
			if cbErr != nil {
				return nil, errors.Wrapf(cbErr, "restore secret %s", entry.GetObjectKey())
			}
		}
	}
	return result, nil
}

// inventoryTx lists restorable objects from an open read transaction.
func (m *MountedBackup) inventoryTx(ctx context.Context, tx world.WorldState) (*SpaceInventory, error) {
	// Read type counts from the World root alone before listing present types.
	counts, err := tx.ListTypeCounts(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list world type counts")
	}
	inv := &SpaceInventory{
		TypeCounts: make(map[string]uint64, len(counts)),
	}
	for _, tc := range counts {
		inv.TypeCounts[tc.GetTypeId()] = tc.GetCount()
	}

	// List every present UnixFS type.
	unixfsSeen := make(map[string]struct{})
	for _, typeID := range unixfsTypeIDs {
		if inv.TypeCounts[typeID] == 0 {
			continue
		}
		keys, err := world_types.ListObjectsWithType(ctx, tx, typeID)
		if err != nil {
			return nil, errors.Wrapf(err, "list %s objects", typeID)
		}
		for _, key := range keys {
			if _, ok := unixfsSeen[key]; !ok {
				unixfsSeen[key] = struct{}{}
				inv.UnixFSKeys = append(inv.UnixFSKeys, key)
			}
		}
	}
	slices.Sort(inv.UnixFSKeys)

	// List present git/repo and spacewave/secret objects.
	if inv.TypeCounts[git_block.RepoTypeID] > 0 {
		keys, err := world_types.ListObjectsWithType(ctx, tx, git_block.RepoTypeID)
		if err != nil {
			return nil, errors.Wrap(err, "list git/repo objects")
		}
		slices.Sort(keys)
		inv.GitRepoKeys = keys
	}
	if inv.TypeCounts[s4wave_secret.SecretTypeID] > 0 {
		keys, err := world_types.ListObjectsWithType(ctx, tx, s4wave_secret.SecretTypeID)
		if err != nil {
			return nil, errors.Wrap(err, "list spacewave/secret objects")
		}
		slices.Sort(keys)
		inv.SecretKeys = keys
	}
	return inv, nil
}

// restoreUnixFSTx syncs one UnixFS directory from an open read transaction.
func (m *MountedBackup) restoreUnixFSTx(
	ctx context.Context,
	tx world.WorldState,
	objectKey, destDir string,
	opts unixfs_sync.SyncOptions,
) error {
	// Resolve the UnixFS handle and require a directory root.
	handle, err := unixfs_world.BuildFSFromUnixfsRef(ctx, m.le, tx, "", &unixfs_world.UnixfsRef{ObjectKey: objectKey}, false, false, time.Time{})
	if err != nil {
		return err
	}
	defer handle.Release()
	nodeType, err := handle.GetNodeType(ctx)
	if err != nil {
		return err
	}
	if !nodeType.GetIsDirectory() {
		return errors.Errorf("unixfs object %s is not a directory", objectKey)
	}

	// Create the destination directory and sync files, symlinks, and xattrs.
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return err
	}
	return unixfs_sync.SyncWithOptions(ctx, destDir, handle, unixfs_sync.DeleteMode_DeleteMode_NONE, nil, opts)
}

// restoreGitRepoTx extracts one git/repo object from an open read transaction
// into an on-disk Git repository at destDir.
func (m *MountedBackup) restoreGitRepoTx(
	ctx context.Context,
	tx world.WorldState,
	objectKey, destDir string,
	bare bool,
) error {
	// Resolve the git/repo object root reference and always release objState.
	objState, found, err := tx.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return err
	}
	if !found {
		return errors.Wrap(world.ErrObjectNotFound, objectKey)
	}
	objRef, _, err := objState.GetRootRef(ctx)
	if err != nil {
		return err
	}

	// Read the repository without mutating the snapshot World and write it to disk.
	return git_world.ReadRepo(ctx, tx.AccessWorldState, objRef, func(repo *git.Repository) error {
		return extractGitRepoToDisk(repo, destDir, bare)
	})
}

// extractGitRepoToDisk initializes a Git repository at destDir and copies all
// objects, references, shallow boundaries, and (unless bare) the HEAD working
// tree from repo.
func extractGitRepoToDisk(repo *git.Repository, destDir string, bare bool) error {
	// Initialize the destination Git repository on disk.
	if err := os.MkdirAll(filepath.Dir(destDir), 0o700); err != nil {
		return errors.Wrap(err, "create git parent directory")
	}
	local, err := git.PlainInit(destDir, bare)
	if err != nil {
		return errors.Wrap(err, "init restored git repository")
	}

	// Collect every loose and packed object hash from the backup repository.
	objIter, err := repo.Storer.IterEncodedObjects(plumbing.AnyObject)
	if err != nil {
		return errors.Wrap(err, "iterate git objects")
	}
	seen := make(map[plumbing.Hash]struct{})
	var hashes []plumbing.Hash
	err = objIter.ForEach(func(obj plumbing.EncodedObject) error {
		h := obj.Hash()
		if _, ok := seen[h]; !ok {
			seen[h] = struct{}{}
			hashes = append(hashes, h)
		}
		return nil
	})
	objIter.Close()
	if err != nil {
		return errors.Wrap(err, "collect git object hashes")
	}

	// Encode all objects into one packfile (or fall back to loose writes).
	if len(hashes) > 0 {
		if pw, ok := local.Storer.(storer.PackfileWriter); ok {
			w, err := pw.PackfileWriter()
			if err != nil {
				return errors.Wrap(err, "open destination packfile writer")
			}
			if _, err := packfile.NewEncoder(w, repo.Storer, false).Encode(hashes, 10); err != nil {
				_ = w.Close()
				return errors.Wrap(err, "encode restored git packfile")
			}
			if err := w.Close(); err != nil {
				return errors.Wrap(err, "close restored git packfile")
			}
		} else {
			for _, h := range hashes {
				obj, err := repo.Storer.EncodedObject(plumbing.AnyObject, h)
				if err != nil {
					return errors.Wrapf(err, "read git object %s", h)
				}
				if _, err := local.Storer.SetEncodedObject(obj); err != nil {
					return errors.Wrapf(err, "write git object %s", h)
				}
			}
		}
	}

	// Restore every reference, including HEAD.
	refIter, err := repo.Storer.IterReferences()
	if err != nil {
		return errors.Wrap(err, "iterate git references")
	}
	err = refIter.ForEach(func(ref *plumbing.Reference) error {
		return local.Storer.SetReference(ref)
	})
	refIter.Close()
	if err != nil {
		return errors.Wrap(err, "restore git references")
	}
	if headRef, err := repo.Storer.Reference(plumbing.HEAD); err == nil {
		if err := local.Storer.SetReference(headRef); err != nil {
			return errors.Wrap(err, "restore git HEAD")
		}
	}

	// Restore shallow commit markers when present.
	shallow, err := repo.Storer.Shallow()
	if err != nil {
		return errors.Wrap(err, "read git shallow commits")
	}
	if len(shallow) > 0 {
		if err := local.Storer.SetShallow(shallow); err != nil {
			return errors.Wrap(err, "restore git shallow commits")
		}
	}

	// Check out HEAD into the working tree for non-bare repositories.
	if bare {
		return nil
	}
	head, err := local.Head()
	if err != nil || head.Hash().IsZero() {
		return nil
	}
	wt, err := local.Worktree()
	if err != nil {
		return errors.Wrap(err, "open restored git worktree")
	}
	if err := wt.Reset(&git.ResetOptions{Commit: head.Hash(), Mode: git.HardReset}); err != nil {
		return errors.Wrap(err, "checkout restored git worktree")
	}
	return nil
}

// cleanObjectKey validates objectKey as a clean, relative, slash-separated
// path with no empty, ".", "..", or backslash segments.
func cleanObjectKey(objectKey string) (string, error) {
	// Reject empty keys, NUL bytes, backslashes, and absolute paths.
	if objectKey == "" ||
		strings.ContainsRune(objectKey, 0) ||
		strings.ContainsRune(objectKey, '\\') ||
		strings.HasPrefix(objectKey, "/") {
		return "", errors.Errorf("invalid object key %q", objectKey)
	}

	// Reject any empty, dot, or parent-traversal segment before path.Clean.
	for segment := range strings.SplitSeq(objectKey, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", errors.Errorf("invalid segment in object key %q", objectKey)
		}
	}
	clean := path.Clean(objectKey)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", errors.Errorf("object key %q escapes restore root", objectKey)
	}
	return clean, nil
}

// validateDisjointObjectKeys rejects duplicate or overlapping object keys
// where one key is a path ancestor of another (such as "a" and "a/sub/evil"),
// preventing a symlink restored inside an ancestor tree from redirecting a
// descendant restore outside the restore root.
func validateDisjointObjectKeys(keys []string) error {
	// Normalize every key and reject duplicates first.
	seen := make(map[string]struct{}, len(keys))
	cleaned := make([]string, len(keys))
	for i, key := range keys {
		clean, err := cleanObjectKey(key)
		if err != nil {
			return err
		}
		if _, dup := seen[clean]; dup {
			return errors.Errorf("duplicate normalized object key %q", key)
		}
		seen[clean] = struct{}{}
		cleaned[i] = clean
	}

	// Check every key's proper path ancestors against the normalized key set.
	for _, clean := range cleaned {
		for dir := path.Dir(clean); dir != "." && dir != "/"; dir = path.Dir(dir) {
			if _, overlap := seen[dir]; overlap {
				return errors.Errorf("overlapping object keys %q and %q", dir, clean)
			}
		}
	}
	return nil
}

// rejectSymlinkTarget returns an error if target already exists as a symlink.
func rejectSymlinkTarget(target string) error {
	// Inspect target without following symlinks; missing paths are allowed.
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.Errorf("restore destination %q is a symlink", target)
	}
	return nil
}

// canonicalizeBaseDir resolves baseDir to an absolute canonical path while
// verifying that baseDir itself is not a symlink.
func canonicalizeBaseDir(baseDir string) (string, error) {
	// Convert to an absolute path and reject a symlink at baseDir itself.
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	if err := rejectSymlinkTarget(absBase); err != nil {
		return "", err
	}

	// Walk up to the deepest existing ancestor to resolve system symlinks
	// cleanly even before baseDir is created.
	cur := absBase
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", evalErr
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return absBase, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// confinedDestPath joins objectKey below canonical baseDir, verifies lexical
// confinement, and checks every existing path component below baseDir with
// os.Lstat and filepath.EvalSymlinks so no symlink ancestor or leaf can escape
// baseDir.
func confinedDestPath(baseDir, objectKey string) (string, error) {
	// Validate objectKey and canonicalize baseDir.
	cleanKey, err := cleanObjectKey(objectKey)
	if err != nil {
		return "", err
	}
	canonBase, err := canonicalizeBaseDir(baseDir)
	if err != nil {
		return "", err
	}

	// Walk every path component below canonBase and reject any existing symlink.
	cur := canonBase
	for segment := range strings.SplitSeq(cleanKey, "/") {
		cur = filepath.Join(cur, segment)
		info, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.Errorf("restore path for %q traverses symlink %q", objectKey, cur)
		}
		resolved, err := filepath.EvalSymlinks(cur)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(canonBase, resolved)
		if err != nil {
			return "", err
		}
		cleanRel := path.Clean(filepath.ToSlash(rel))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") {
			return "", errors.Errorf("restore path for %q escapes restore root", objectKey)
		}
	}

	// Confirm the final lexical path stays strictly below canonBase.
	candidate := filepath.Join(canonBase, filepath.FromSlash(cleanKey))
	rel, err := filepath.Rel(canonBase, candidate)
	if err != nil {
		return "", err
	}
	cleanRel := path.Clean(filepath.ToSlash(rel))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") {
		return "", errors.Errorf("object key %q escapes restore root", objectKey)
	}
	return candidate, nil
}
