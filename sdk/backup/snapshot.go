package s4wave_backup

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// DefaultSnapshotPrefix is the key prefix for immutable BackupSnapshot World
// objects stored under the current World root.
const DefaultSnapshotPrefix = "backup/snapshots/"

// snapshotListPageSize bounds each ListObjectsWithType page when listing
// historical BackupSnapshot keys.
const snapshotListPageSize = 128

// SnapshotObjectKey returns the canonical World object key for snapshotID.
func SnapshotObjectKey(snapshotID string) string {
	return DefaultSnapshotPrefix + snapshotID
}

// SnapshotFilesObjectKey returns the canonical World object key for the
// immutable UnixFS tree pinned by snapshotID.
func SnapshotFilesObjectKey(snapshotID string) string {
	return DefaultSnapshotPrefix + snapshotID + "/files"
}

// NewBackupSnapshotBlock constructs an empty BackupSnapshot block.
func NewBackupSnapshotBlock() block.Block {
	return &BackupSnapshot{}
}

// Validate checks that the BackupSnapshot has required identity, timestamp,
// and reference fields.
func (s *BackupSnapshot) Validate() error {
	// Require a non-nil snapshot with an ID and timestamp.
	if s == nil {
		return ErrSnapshotRequired
	}
	if strings.TrimSpace(s.GetSnapshotId()) == "" {
		return errors.New("backup snapshot snapshot_id is required")
	}
	if s.GetCreatedUnixMs() <= 0 {
		return errors.New("backup snapshot created_unix_ms must be positive")
	}

	// Verify captured folder entries point at a UnixFS World object.
	for _, cf := range s.GetCapturedFolders() {
		if cf == nil || strings.TrimSpace(cf.GetPath()) == "" || strings.TrimSpace(cf.GetUnixfsObjectKey()) == "" {
			return errors.New("captured folder requires path and unixfs_object_key")
		}
	}

	// Verify delegated folder entries carry a complete CrossSpaceRef.
	for _, df := range s.GetDelegatedFolders() {
		ref := df.GetRef()
		if df == nil || strings.TrimSpace(df.GetPath()) == "" || ref == nil || strings.TrimSpace(ref.GetSpaceId()) == "" || strings.TrimSpace(ref.GetObjectKey()) == "" {
			return errors.New("delegated folder requires path and cross-space ref with space_id and object_key")
		}
	}
	return nil
}

// CreateBackupSnapshot persists an immutable BackupSnapshot World object at
// key. It returns ErrSnapshotImmutable when key already exists.
func CreateBackupSnapshot(ctx context.Context, ws world.WorldState, key string, snap *BackupSnapshot) error {
	// Validate the key and snapshot payload before writing.
	if key == "" {
		return world.ErrEmptyObjectKey
	}
	if err := snap.Validate(); err != nil {
		return err
	}

	// Create the World object once; reject any attempt to overwrite an
	// existing snapshot.
	obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
		bcs.SetBlock(snap, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		if errors.Is(err, world.ErrObjectExists) {
			return errors.Wrapf(ErrSnapshotImmutable, "snapshot %q", key)
		}
		return errors.Wrapf(err, "create backup snapshot %q", key)
	}

	// Mark the object with the BackupSnapshot type ID.
	return world_types.SetObjectType(ctx, ws, key, BackupSnapshotTypeID)
}

// ReadBackupSnapshot reads the BackupSnapshot at key, or returns nil when the
// object does not exist.
func ReadBackupSnapshot(ctx context.Context, ws world.WorldState, key string) (*BackupSnapshot, error) {
	// Look up the snapshot object in the World.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil || !found {
		world.ReleaseObjectState(obj)
		return nil, err
	}
	defer world.ReleaseObjectState(obj)

	// Unmarshal the immutable BackupSnapshot root block.
	var snap *BackupSnapshot
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var unmarshalErr error
		snap, unmarshalErr = block.UnmarshalBlock[BackupSnapshot](ctx, bcs)
		return unmarshalErr
	})
	if err != nil {
		return nil, errors.Wrapf(err, "read backup snapshot %q", key)
	}
	if snap == nil {
		snap = &BackupSnapshot{}
	}
	return snap, nil
}

// ListBackupSnapshotKeys lists every BackupSnapshot object key in ws in
// graph-index order, paging so more than 16 snapshots are always reachable.
func ListBackupSnapshotKeys(ctx context.Context, ws world.WorldState) ([]string, error) {
	var all []string
	var startAfter string
	for {
		page, more, err := ws.ListObjectsWithType(ctx, BackupSnapshotTypeID, startAfter, snapshotListPageSize)
		if err != nil {
			return nil, errors.Wrap(err, "list backup snapshots")
		}
		all = append(all, page...)
		if !more || len(page) == 0 {
			return all, nil
		}
		startAfter = page[len(page)-1]
	}
}
