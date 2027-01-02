// Package space_backup_restore mounts sealed Space backups read-only over a
// shared PackStore, extracts UnixFS trees and Git repositories to disk, and
// rehydrates fresh writable Spaces.
package space_backup_restore

import (
	"cmp"
	"context"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_browse "github.com/s4wave/spacewave/core/space/backup/browse"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/unixfs"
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
	snapshot *space_backup.Snapshot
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
	unseal func(*space_backup.Index) (*space_backup.Snapshot, error),
) (*MountedBackup, error) {
	// Validate inputs before touching the object store.
	if objects == nil || unseal == nil {
		return nil, errors.New("object store and unseal function are required")
	}

	// Select and read the requested or newest backup index.
	var key string
	var err error
	if snapshotName != "" {
		key, err = space_backup.IndexKeyOf(prefix, snapshotName)
	} else {
		key, err = space_backup.NewestIndexKey(ctx, objects, bucketName, prefix)
	}
	if err != nil {
		return nil, err
	}
	index, err := space_backup.ReadIndex(ctx, objects, bucketName, key)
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
		space_backup.ScrubSnapshotSecrets(snapshot)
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
	snapshot *space_backup.Snapshot,
) (*MountedBackup, error) {
	// Validate the object store and snapshot before opening the pack store.
	if objects == nil {
		return nil, errors.New("object store is required")
	}
	if snapshot.GetWorld().GetRootRef().GetRootRef().GetEmpty() {
		return nil, errors.New("backup snapshot names no world root")
	}
	if err := space_backup.ValidateSnapshotSecrets(snapshot); err != nil {
		return nil, err
	}
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}

	// Open one shared read-only PackStore and mount the World root over it.
	store := space_backup.OpenReadOnly(le, objects, bucketName, prefix)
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

// Seqno returns the World sequence number recorded in the mounted snapshot.
func (m *MountedBackup) Seqno() uint64 {
	return m.snapshot.GetWorld().GetSeqno()
}

// Snapshot returns the unsealed backup Snapshot.
func (m *MountedBackup) Snapshot() *space_backup.Snapshot {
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
func (m *MountedBackup) Secrets() []*space_backup.SecretBackupEntry {
	entries := m.snapshot.GetSecrets()
	out := make([]*space_backup.SecretBackupEntry, len(entries))
	for i, entry := range entries {
		out[i] = entry.CloneVT()
	}
	return out
}

// Secret returns a cloned copy of the decrypted SecretBackupEntry for
// objectKey, if present in the snapshot.
func (m *MountedBackup) Secret(objectKey string) (*space_backup.SecretBackupEntry, bool) {
	for _, entry := range m.snapshot.GetSecrets() {
		if entry.GetObjectKey() == objectKey {
			return entry.CloneVT(), true
		}
	}
	return nil, false
}

// SkippedSecrets returns cloned copies of all unauthorized secrets recorded as
// skipped at backup time.
func (m *MountedBackup) SkippedSecrets() []*space_backup.SkippedSecret {
	skipped := m.snapshot.GetSkippedSecrets()
	out := make([]*space_backup.SkippedSecret, len(skipped))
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
	space_backup.ScrubSnapshotSecrets(m.snapshot)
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

// ListWorldObjects lists every typed World object in the mounted backup,
// classifying each as unixfs, git, secret, or other without dumping secret
// values.
func (m *MountedBackup) ListWorldObjects(ctx context.Context) ([]space_backup_browse.WorldObjectEntry, error) {
	// Open one read transaction and read all present World type counts.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	counts, err := tx.ListTypeCounts(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list world type counts")
	}

	// Collect every object key and its attached type IDs.
	typesByKey := make(map[string]map[string]struct{})
	for _, tc := range counts {
		if tc.GetCount() == 0 {
			continue
		}
		typeID := tc.GetTypeId()
		keys, err := world_types.ListObjectsWithType(ctx, tx, typeID)
		if err != nil {
			return nil, errors.Wrapf(err, "list %s objects", typeID)
		}
		for _, key := range keys {
			typeSet := typesByKey[key]
			if typeSet == nil {
				typeSet = make(map[string]struct{}, 2)
				typesByKey[key] = typeSet
			}
			typeSet[typeID] = struct{}{}
		}
	}

	// Index sealed and skipped secret keys for read-only status summaries.
	sealedSecrets := make(map[string]struct{}, len(m.snapshot.GetSecrets()))
	for _, entry := range m.snapshot.GetSecrets() {
		sealedSecrets[entry.GetObjectKey()] = struct{}{}
	}
	skippedSecrets := make(map[string]string, len(m.snapshot.GetSkippedSecrets()))
	for _, entry := range m.snapshot.GetSkippedSecrets() {
		skippedSecrets[entry.GetObjectKey()] = entry.GetReason()
	}

	// Build sorted WorldObjectEntry records across all discovered objects.
	keys := slices.Sorted(maps.Keys(typesByKey))
	out := make([]space_backup_browse.WorldObjectEntry, 0, len(keys))
	for _, key := range keys {
		types := slices.Sorted(maps.Keys(typesByKey[key]))
		kind := classifyWorldObjectKind(types)
		summary := ""
		switch kind {
		case space_backup_browse.ObjectKindSecret:
			if reason := skippedSecrets[key]; reason != "" {
				summary = "skipped: " + reason
			} else if _, ok := sealedSecrets[key]; ok {
				summary = "sealed (value hidden)"
			} else {
				summary = "metadata only"
			}
		case space_backup_browse.ObjectKindOther:
			summary = strings.Join(types, ", ")
		}
		out = append(out, space_backup_browse.WorldObjectEntry{
			Key:     key,
			Kind:    kind,
			Types:   types,
			Summary: summary,
		})
	}
	return out, nil
}

// ListUnixFSDir lists the entries of a directory inside a UnixFS World object.
// subPath is a slash-separated path relative to the object root (empty for root).
func (m *MountedBackup) ListUnixFSDir(ctx context.Context, objectKey, subPath string) ([]space_backup_browse.UnixFSEntry, error) {
	// Open a read transaction and resolve the requested UnixFS handle.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	dirHandle, err := m.openUnixFSPathTx(ctx, tx, objectKey, subPath)
	if err != nil {
		return nil, err
	}
	defer dirHandle.Release()

	// Verify the target is a directory before reading its children.
	nodeType, err := dirHandle.GetNodeType(ctx)
	if err != nil {
		return nil, err
	}
	if !nodeType.GetIsDirectory() {
		return nil, errors.Errorf("unixfs path %s is not a directory", path.Join(objectKey, subPath))
	}

	// Read every directory entry and enrich it with mode, size, mtime, and link target.
	var entries []space_backup_browse.UnixFSEntry
	err = dirHandle.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		// Look up the child inode and populate file metadata.
		name := ent.GetName()
		item := space_backup_browse.UnixFSEntry{
			Name:      name,
			IsDir:     ent.GetIsDirectory(),
			IsSymlink: ent.GetIsSymlink(),
		}
		child, lookupErr := dirHandle.Lookup(ctx, name)
		if lookupErr != nil {
			return lookupErr
		}
		defer child.Release()
		if info, infoErr := child.GetFileInfo(ctx); infoErr == nil && info != nil {
			item.Mode = info.Mode()
			item.ModTime = info.ModTime()
			if !item.IsDir && info.Size() > 0 {
				item.Size = uint64(info.Size()) //nolint:gosec // guarded by info.Size() > 0.
			}
		}

		// Read the symlink target when applicable and append the entry.
		if item.IsSymlink {
			if target, isAbs, linkErr := child.Readlink(ctx, ""); linkErr == nil {
				joined := strings.Join(target, "/")
				if isAbs {
					joined = "/" + joined
				}
				item.LinkTarget = joined
			}
		}
		entries = append(entries, item)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Sort directories before files, then alphabetically by name.
	slices.SortFunc(entries, func(a, b space_backup_browse.UnixFSEntry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return entries, nil
}

// ReadUnixFSFile reads up to maxBytes from a regular file inside a UnixFS World
// object (or the entire file when maxBytes <= 0). It returns the read bytes,
// the file's total byte size, and whether the output was truncated.
func (m *MountedBackup) ReadUnixFSFile(
	ctx context.Context,
	objectKey, filePath string,
	maxBytes int64,
) ([]byte, uint64, bool, error) {
	// Open a read transaction and resolve the target file handle.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Discard()
	fileHandle, err := m.openUnixFSPathTx(ctx, tx, objectKey, filePath)
	if err != nil {
		return nil, 0, false, err
	}
	defer fileHandle.Release()

	// Verify the target is a regular file and inspect its total size.
	nodeType, err := fileHandle.GetNodeType(ctx)
	if err != nil {
		return nil, 0, false, err
	}
	if !nodeType.GetIsFile() {
		return nil, 0, false, errors.Errorf("unixfs path %s is not a regular file", path.Join(objectKey, filePath))
	}
	totalSize, err := fileHandle.GetSize(ctx)
	if err != nil {
		return nil, 0, false, err
	}

	// Read sequentially until EOF or maxBytes is reached.
	limit := totalSize
	truncated := false
	if maxBytes > 0 && uint64(maxBytes) < limit {
		limit = uint64(maxBytes) //nolint:gosec // guarded by maxBytes > 0.
		truncated = true
	}
	out := make([]byte, 0, min(limit, 64<<10))
	buf := make([]byte, 32<<10)
	var offset int64
	for uint64(len(out)) < limit {
		want := min(uint64(len(buf)), limit-uint64(len(out)))
		n, readErr := fileHandle.ReadAt(ctx, offset, buf[:want])
		if n > 0 {
			out = append(out, buf[:n]...)
			offset += n
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, totalSize, truncated, readErr
		}
		if n == 0 {
			break
		}
	}
	return out, totalSize, truncated, nil
}

// CopyUnixFSFile streams the entire contents of a regular file inside a UnixFS
// World object to dst without writing anything to the backup store.
func (m *MountedBackup) CopyUnixFSFile(
	ctx context.Context,
	objectKey, filePath string,
	dst io.Writer,
) (int64, error) {
	// Open a read transaction and resolve the target file handle.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return 0, err
	}
	defer tx.Discard()
	fileHandle, err := m.openUnixFSPathTx(ctx, tx, objectKey, filePath)
	if err != nil {
		return 0, err
	}
	defer fileHandle.Release()

	// Verify the target is a regular file before streaming.
	nodeType, err := fileHandle.GetNodeType(ctx)
	if err != nil {
		return 0, err
	}
	if !nodeType.GetIsFile() {
		return 0, errors.Errorf("unixfs path %s is not a regular file", path.Join(objectKey, filePath))
	}

	// Stream chunks sequentially from offset 0 until EOF.
	buf := make([]byte, 64<<10)
	var offset int64
	for {
		n, readErr := fileHandle.ReadAt(ctx, offset, buf)
		if n > 0 {
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return offset, writeErr
			}
			offset += n
		}
		if errors.Is(readErr, io.EOF) {
			return offset, nil
		}
		if readErr != nil {
			return offset, readErr
		}
		if n == 0 {
			return offset, nil
		}
	}
}

// InspectGitRepo returns HEAD and all references of a git/repo World object
// without writing anything to disk.
func (m *MountedBackup) InspectGitRepo(ctx context.Context, objectKey string) (*space_backup_browse.GitRepoSummary, error) {
	// Open one read transaction and inspect the requested Git repository.
	tx, err := m.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	return inspectGitRepoTx(ctx, tx, objectKey)
}

// InspectSecret returns metadata about a spacewave/secret World object without
// revealing its secret payload value.
func (m *MountedBackup) InspectSecret(objectKey string) *space_backup_browse.SecretSummary {
	// Check whether the snapshot carries a sealed payload for objectKey.
	for _, entry := range m.snapshot.GetSecrets() {
		if entry.GetObjectKey() == objectKey {
			return &space_backup_browse.SecretSummary{
				ObjectKey:    objectKey,
				Sealed:       true,
				PayloadBytes: len(entry.GetPayload().GetValue()),
			}
		}
	}

	// Check whether the secret was recorded as skipped during backup.
	for _, entry := range m.snapshot.GetSkippedSecrets() {
		if entry.GetObjectKey() == objectKey {
			return &space_backup_browse.SecretSummary{
				ObjectKey:  objectKey,
				Skipped:    true,
				SkipReason: entry.GetReason(),
			}
		}
	}
	return &space_backup_browse.SecretSummary{ObjectKey: objectKey}
}

// openUnixFSPathTx resolves objectKey and an optional slash-separated subPath
// within an open read transaction. The caller must Release the returned handle.
func (m *MountedBackup) openUnixFSPathTx(
	ctx context.Context,
	tx world.WorldState,
	objectKey, subPath string,
) (*unixfs.FSHandle, error) {
	// Open the UnixFS object root handle.
	rootHandle, err := unixfs_world.BuildFSFromUnixfsRef(
		ctx, m.le, tx, "", &unixfs_world.UnixfsRef{ObjectKey: objectKey}, false, false, time.Time{},
	)
	if err != nil {
		return nil, err
	}

	// Return the root handle directly when no subpath is requested.
	trimmed := strings.Trim(strings.TrimSpace(subPath), "/")
	if trimmed == "" || trimmed == "." {
		return rootHandle, nil
	}

	// Traverse down to the requested subpath and release the root handle.
	clean := path.Clean(trimmed)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		rootHandle.Release()
		return nil, errors.Errorf("invalid unixfs path %q", subPath)
	}
	target, _, err := rootHandle.LookupPath(ctx, clean)
	rootHandle.Release()
	if err != nil {
		if target != nil {
			target.Release()
		}
		return nil, errors.Wrapf(err, "unixfs path %s", path.Join(objectKey, clean))
	}
	if target == nil {
		return nil, errors.Errorf("unixfs path %s not found", path.Join(objectKey, clean))
	}
	return target, nil
}

// classifyWorldObjectKind maps a World object's attached type IDs to its
// primary browse category.
func classifyWorldObjectKind(types []string) string {
	for _, t := range types {
		switch t {
		case unixfs_block.FSNodeTypeID, unixfs_block.FSObjectTypeID, unixfs_block.FSHostVolumeTypeID:
			return space_backup_browse.ObjectKindUnixFS
		}
	}
	if slices.Contains(types, gitRepoTypeID) {
		return space_backup_browse.ObjectKindGitRepo
	}
	if slices.Contains(types, s4wave_secret.SecretTypeID) {
		return space_backup_browse.ObjectKindSecret
	}
	return space_backup_browse.ObjectKindOther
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
	return restoreGitRepoTx(ctx, tx, objectKey, destDir, bare)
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
		if err := restoreGitRepoTx(ctx, tx, key, target, opts.BareGitRepos); err != nil {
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
	if inv.TypeCounts[gitRepoTypeID] > 0 {
		keys, err := world_types.ListObjectsWithType(ctx, tx, gitRepoTypeID)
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
			for _, t := range slices.Backward(tail) {
				resolved = filepath.Join(resolved, t)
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
