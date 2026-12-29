package backup_restore

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	backup_macos_launchagent "github.com/s4wave/spacewave/core/backup/macos/launchagent"
	backup_macos_preferences "github.com/s4wave/spacewave/core/backup/macos/preferences"
	backup_macos_toolchain "github.com/s4wave/spacewave/core/backup/macos/toolchain"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	"github.com/sirupsen/logrus"
)

// WorldSource implements SnapshotSource over a Backup Space World engine
// (either a live Session Space World or a Phase 3 read-only MountedBackup).
type WorldSource struct {
	// spaceID identifies the Personal Backup Space.
	spaceID string
	// snapshotKey optionally selects a specific BackupSnapshot World object key.
	snapshotKey string
	// engine is the World engine holding the BackupSnapshot and UnixFS trees.
	engine world.Engine
	// le receives diagnostic logs during UnixFS restoration.
	le *logrus.Entry
	// mounted optionally supplies Phase 3 sealed secrets and skipped secrets.
	mounted *space_backup_restore.MountedBackup
	// readSecretPayload optionally reads a live Secret payload via Session RPC.
	readSecretPayload func(ctx context.Context, objectKey string) ([]byte, error)
	// brewfile holds an optional captured Brewfile document.
	brewfile string
	// hasBrewfile reports whether brewfile is populated.
	hasBrewfile bool
	// toolchains holds an optional captured toolchain manifest.
	toolchains *backup_macos_toolchain.Manifest
	// preferences holds optional captured macOS preference domains.
	preferences []backup_macos_preferences.Domain
	// launchAgents holds optional captured macOS LaunchAgents.
	launchAgents []backup_macos_launchagent.Agent
}

// NewWorldSource constructs a WorldSource backed by a live Space World engine.
func NewWorldSource(spaceID, snapshotKey string, engine world.Engine, le *logrus.Entry) *WorldSource {
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	return &WorldSource{
		spaceID:     strings.TrimSpace(spaceID),
		snapshotKey: strings.TrimSpace(snapshotKey),
		engine:      engine,
		le:          le,
	}
}

// NewMountedBackupSource constructs a WorldSource backed by a Phase 3
// read-only MountedBackup (including its sealed portable secrets).
func NewMountedBackupSource(spaceID, snapshotKey string, mounted *space_backup_restore.MountedBackup, le *logrus.Entry) *WorldSource {
	// Attach the mounted read-only World engine and sealed secret store.
	var eng world.Engine
	if mounted != nil {
		eng = mounted.Engine()
	}
	src := NewWorldSource(spaceID, snapshotKey, eng, le)
	src.mounted = mounted
	return src
}

// SetSecretReader configures a live Session secret payload reader for use when
// restoring from a live Space instead of a Phase 3 MountedBackup.
func (s *WorldSource) SetSecretReader(fn func(ctx context.Context, objectKey string) ([]byte, error)) {
	s.readSecretPayload = fn
}

// SetMacOSArtifacts supplies captured Brewfile, toolchain manifest, preference
// domains, and LaunchAgents for Stages 1 and 4.
func (s *WorldSource) SetMacOSArtifacts(
	brewfile string,
	toolchains *backup_macos_toolchain.Manifest,
	preferences []backup_macos_preferences.Domain,
	launchAgents []backup_macos_launchagent.Agent,
) {
	// Clone captured macOS artifact slices onto the source.
	s.brewfile = brewfile
	s.hasBrewfile = strings.TrimSpace(brewfile) != ""
	s.toolchains = toolchains
	s.preferences = slices.Clone(preferences)
	s.launchAgents = slices.Clone(launchAgents)
}

// BackupSpaceID returns the Personal Backup Space identifier.
func (s *WorldSource) BackupSpaceID() string {
	return s.spaceID
}

// Snapshot reads the selected (or newest) BackupSnapshot World object from engine.
func (s *WorldSource) Snapshot(ctx context.Context) (*s4wave_backup.BackupSnapshot, error) {
	// Require a mounted World engine before opening a read transaction.
	if s.engine == nil {
		return nil, ErrSourceRequired
	}
	tx, err := s.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, errors.Wrap(err, "open read transaction for backup snapshot")
	}
	defer tx.Discard()

	// Resolve either the explicitly requested key or the newest snapshot key.
	key := s.snapshotKey
	if key != "" && !strings.HasPrefix(key, s4wave_backup.DefaultSnapshotPrefix) {
		key = s4wave_backup.SnapshotObjectKey(key)
	}
	if key == "" {
		keys, err := s4wave_backup.ListBackupSnapshotKeys(ctx, tx)
		if err != nil {
			return nil, err
		}
		if len(keys) == 0 {
			return nil, ErrSnapshotRequired
		}
		slices.Sort(keys)
		key = keys[len(keys)-1]
	}

	// Read and validate the immutable BackupSnapshot object.
	snap, err := s4wave_backup.ReadBackupSnapshot(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if snap == nil {
		return nil, errors.Wrapf(ErrSnapshotRequired, "snapshot %q not found", key)
	}
	return snap, nil
}

// ListSecrets returns restorable secret metadata and manual hardware-key
// follow-up actions without exposing any plaintext payload bytes.
func (s *WorldSource) ListSecrets(ctx context.Context) ([]SecretItem, []ManualAction, error) {
	// When backed by a Phase 3 MountedBackup, return its sealed and skipped entries directly.
	if s.mounted != nil {
		entries := s.mounted.Secrets()
		items := make([]SecretItem, 0, len(entries))
		for _, entry := range entries {
			items = append(items, SecretItem{
				ObjectKey:   entry.GetObjectKey(),
				DisplayName: entry.GetDisplayName(),
				Kind:        entry.GetKind(),
			})
		}
		slices.SortFunc(items, func(a, b SecretItem) int {
			return cmp.Compare(a.ObjectKey, b.ObjectKey)
		})
		skipped := s.mounted.SkippedSecrets()
		actions := make([]ManualAction, 0, len(skipped))
		for _, sk := range skipped {
			actions = append(actions, ManualAction{
				Category: "hardware_key",
				Item:     sk.GetObjectKey(),
				Detail:   cmp.Or(sk.GetReason(), "re-enroll this key manually on the new Mac"),
			})
		}
		return items, actions, nil
	}

	// Otherwise inspect Secret metadata objects named by Snapshot.SecretObjectKeys.
	snap, err := s.Snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(snap.GetSecretObjectKeys()) == 0 {
		return nil, nil, nil
	}

	// Open a read transaction and collect redacted Secret metadata entries.
	tx, err := s.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Discard()
	items := make([]SecretItem, 0, len(snap.GetSecretObjectKeys()))
	var actions []ManualAction
	for _, key := range snap.GetSecretObjectKeys() {
		sec, err := world.LookupObjectBody[s4wave_secret.Secret](ctx, tx, key)
		if err != nil {
			actions = append(actions, ManualAction{
				Category: "secret_unavailable",
				Item:     key,
				Detail:   err.Error(),
			})
			continue
		}
		items = append(items, SecretItem{
			ObjectKey:   key,
			DisplayName: sec.GetDisplayName(),
			Kind:        sec.GetKind(),
		})
	}
	slices.SortFunc(items, func(a, b SecretItem) int {
		return cmp.Compare(a.ObjectKey, b.ObjectKey)
	})
	return items, actions, nil
}

// ReadSecret returns a freshly cloned plaintext payload slice for objectKey.
// Callers must scrub the returned slice after writing it with 0600 permissions.
func (s *WorldSource) ReadSecret(ctx context.Context, objectKey string) ([]byte, error) {
	// Prefer Phase 3 MountedBackup sealed secrets when available.
	if s.mounted != nil {
		entry, ok := s.mounted.Secret(objectKey)
		if !ok {
			return nil, errors.Errorf("backup/restore: secret %q not found in mounted backup", objectKey)
		}
		defer scrub.Scrub(entry.GetPayload().GetValue())
		return bytes.Clone(entry.GetPayload().GetValue()), nil
	}

	// Fall back to the live Session Secret payload reader.
	if s.readSecretPayload == nil {
		return nil, errors.Errorf("backup/restore: no secret reader configured for %q", objectKey)
	}
	val, err := s.readSecretPayload(ctx, objectKey)
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(val)
	return bytes.Clone(val), nil
}

// RestoreUnixFS extracts objectKey (and optional subpath inside it) into
// destPath preserving permissions, symlinks, and non-ephemeral xattrs.
func (s *WorldSource) RestoreUnixFS(ctx context.Context, objectKey, subpath, destPath string) error {
	// Open one read transaction on the backup World engine.
	if s.engine == nil {
		return ErrSourceRequired
	}
	tx, err := s.engine.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return restoreUnixFSFromWorld(ctx, s.le, tx, objectKey, subpath, destPath)
}

// ReadBrewfile returns the captured Brewfile text, if present.
func (s *WorldSource) ReadBrewfile(_ context.Context) (string, bool, error) {
	return s.brewfile, s.hasBrewfile, nil
}

// ReadToolchainManifest returns the captured toolchain manifest, if present.
func (s *WorldSource) ReadToolchainManifest(_ context.Context) (*backup_macos_toolchain.Manifest, bool, error) {
	if s.toolchains == nil {
		return nil, false, nil
	}
	return s.toolchains, true, nil
}

// ReadPreferences returns captured macOS preference domains.
func (s *WorldSource) ReadPreferences(_ context.Context) ([]backup_macos_preferences.Domain, error) {
	return slices.Clone(s.preferences), nil
}

// ReadLaunchAgents returns captured user-authored LaunchAgents.
func (s *WorldSource) ReadLaunchAgents(_ context.Context) ([]backup_macos_launchagent.Agent, error) {
	return slices.Clone(s.launchAgents), nil
}

// restoreUnixFSFromWorld restores either a directory tree, regular file, or
// symlink from objectKey/subpath inside ws into destPath.
func restoreUnixFSFromWorld(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	objectKey string,
	subpath string,
	destPath string,
) error {
	// Build the UnixfsRef for objectKey and optional clean subpath.
	ref := &unixfs_world.UnixfsRef{ObjectKey: objectKey}
	if cleanSub := strings.Trim(path.Clean(subpath), "/"); cleanSub != "" && cleanSub != "." {
		ref.Path = unixfs_block.NewFSPath(strings.Split(cleanSub, "/"), false)
	}
	handle, err := unixfs_world.BuildFSFromUnixfsRef(ctx, le, ws, "", ref, false, false, time.Time{})
	if err != nil {
		return errors.Wrapf(err, "open unixfs %q subpath %q", objectKey, subpath)
	}
	defer handle.Release()

	// Dispatch by node type: directory, symlink, or regular file.
	nodeType, err := handle.GetNodeType(ctx)
	if err != nil {
		return err
	}
	if nodeType.GetIsDirectory() {
		if err := os.MkdirAll(destPath, 0o700); err != nil {
			return err
		}
		return unixfs_sync.SyncWithOptions(
			ctx,
			destPath,
			handle,
			unixfs_sync.DeleteMode_DeleteMode_NONE,
			nil,
			unixfs_sync.SyncOptions{
				PreserveLinkTarget: true,
				PreserveXattrs:     true,
			},
		)
	}
	if nodeType.GetIsSymlink() {
		return restoreUnixFSSymlink(ctx, handle, destPath)
	}
	return restoreUnixFSRegularFile(ctx, handle, destPath)
}

// restoreUnixFSSymlink recreates a single symbolic link from handle at destPath.
func restoreUnixFSSymlink(ctx context.Context, handle *unixfs.FSHandle, destPath string) error {
	// Read the recorded symlink target and ensure parent directory exists.
	parts, isAbs, err := handle.Readlink(ctx, "")
	if err != nil {
		return err
	}
	target := unixfs.JoinLinkTarget(parts, isAbs)
	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(destPath); err == nil {
		if err := os.Remove(destPath); err != nil {
			return err
		}
	}
	if err := os.Symlink(target, destPath); err != nil {
		return err
	}
	if xattrs, xerr := handle.GetXattrs(ctx); xerr == nil && len(xattrs) > 0 {
		return applyFileXattrs(destPath, xattrs)
	}
	return nil
}

// restoreUnixFSRegularFile streams a single regular file from handle into an
// atomic sibling temporary file, applies permissions, extended attributes, and
// timestamps, and atomically renames it into destPath.
func restoreUnixFSRegularFile(ctx context.Context, handle *unixfs.FSHandle, destPath string) error {
	// Read source mode and timestamp and create an O_EXCL sibling temporary file.
	info, err := handle.GetFileInfo(ctx)
	if err != nil {
		return err
	}
	perm := info.Mode().Perm()
	if perm == 0 {
		perm = 0o600
	}

	// Create an O_EXCL sibling temporary file so failures leave no partial file.
	parent := filepath.Dir(destPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(parent, ".spacewave-file-*")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	// Stream UnixFS chunks into the temporary file without buffering the whole file.
	buf := make([]byte, 32*1024)
	var offset int64
	for {
		nr, rerr := handle.ReadAt(ctx, offset, buf)
		if nr > 0 {
			if _, werr := f.Write(buf[:nr]); werr != nil {
				_ = f.Close()
				return werr
			}
			offset += nr
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return rerr
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	// Restore exact permissions, extended attributes, and modification timestamp on tmpPath.
	if err := os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	if xattrs, xerr := handle.GetXattrs(ctx); xerr == nil && len(xattrs) > 0 {
		if err := applyFileXattrs(tmpPath, xattrs); err != nil {
			return err
		}
	}
	if !info.ModTime().IsZero() {
		_ = os.Chtimes(tmpPath, info.ModTime(), info.ModTime())
	}

	// Atomically move the completed file into destPath (safe over read-only targets).
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

// _ is a type assertion
var _ SnapshotSource = ((*WorldSource)(nil))
