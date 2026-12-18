package unixfs_world_testbed

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// errTestLookup is a read failure of the World under an operation.
var errTestLookup = errors.New("test lookup failure")

// lookupFailWorld is a WorldState whose object lookups fail to read.
type lookupFailWorld struct {
	world.WorldState
}

// GetObject fails as a storage read does.
func (lookupFailWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return nil, false, errTestLookup
}

// newRefusalTestWorld builds a World on a fresh testbed with one filesystem.
// It returns the World's engine and a logger.
func newRefusalTestWorld(t *testing.T) (context.Context, world.Engine, *logrus.Entry) {
	// Report failures at the calling test.
	t.Helper()

	// Build a World on a fresh testbed.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	htb, err := hydra_testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(htb.Release)
	wtb, err := world_testbed.NewTestbed(htb)
	if err != nil {
		t.Fatal(err)
	}

	// Create the filesystem the refused operations target.
	ws := world.NewEngineWorldState(wtb.Engine, true)
	fsType := unixfs_world.FSType_FSType_FS_NODE
	_, _, err = unixfs_world.FsInit(ctx, ws, htb.Volume.GetPeerID(), "fs/refusals", fsType, nil, false, time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	return ctx, wtb.Engine, le
}

// applyInTx applies op in a write transaction on eng that it discards. A
// non-nil wrap replaces the transaction's World with the one it returns.
func applyInTx(
	ctx context.Context,
	t *testing.T,
	eng world.Engine,
	le *logrus.Entry,
	op world.Operation,
	wrap func(world.WorldState) world.WorldState,
) error {
	// Open a write transaction and release it before returning.
	t.Helper()
	tx, err := eng.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Apply the operation to the transaction, or to its replacement.
	var ws world.WorldState = tx
	if wrap != nil {
		ws = wrap(tx)
	}
	_, err = op.ApplyWorldOp(ctx, le, ws, "")
	return err
}

// failLookups replaces ws by a World whose object lookups fail to read.
func failLookups(ws world.WorldState) world.WorldState {
	return lookupFailWorld{ws}
}

// requireRefusal fails the test unless err is a typed refusal wrapping cause.
func requireRefusal(t *testing.T, name string, err, cause error) {
	t.Helper()
	if !world.IsOpRefusedError(err) {
		t.Fatalf("%s: err = %v, want *world.OpRefusedError", name, err)
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Fatalf("%s: err = %v, want cause %v", name, err, cause)
	}
}

// requireNotRefusal fails the test unless err is cause, untyped.
func requireNotRefusal(t *testing.T, name string, err, cause error) {
	t.Helper()
	if !errors.Is(err, cause) || world.IsOpRefusedError(err) {
		t.Fatalf("%s: err = %v, want untyped %v", name, err, cause)
	}
}

// TestFsInitOpRefusals pins that FsInit refuses what its operation and the
// World decide, and that a failed read is not a refusal.
func TestFsInitOpRefusals(t *testing.T) {
	// Build a World holding one filesystem and an unrelated block.
	ctx, eng, le := newRefusalTestWorld(t)
	ws := world.NewEngineWorldState(eng, true)
	other, _, err := world.CreateWorldObject(ctx, ws, "example/not-a-fs", func(bcs *block.Cursor) error {
		bcs.SetBlock(block_mock.NewExample("not a filesystem"), true)
		return nil
	})
	world.ReleaseObjectState(other)
	if err != nil {
		t.Fatal(err)
	}
	notFsRef := readRootRef(ctx, t, ws, "example/not-a-fs")

	// Refuse creating an object that already exists without overwrite.
	fsType := unixfs_world.FSType_FSType_FS_NODE
	ts := time.Unix(1000, 0)
	op := unixfs_world.NewFsInitOp("fs/refusals", fsType, nil, false, ts)
	err = applyInTx(ctx, t, eng, le, op, nil)
	requireRefusal(t, "exists", err, world.ErrObjectExists)

	// Refuse adopting a root that is not a filesystem root.
	op = unixfs_world.NewFsInitOp("fs/adopt-bad", fsType, notFsRef, false, ts)
	err = applyInTx(ctx, t, eng, le, op, nil)
	requireRefusal(t, "adopt a non-filesystem block", err, nil)

	// Refuse an unrecognized filesystem type.
	op = unixfs_world.NewFsInitOp("fs/bad-type", unixfs_world.FSType(99), nil, false, ts)
	err = applyInTx(ctx, t, eng, le, op, nil)
	requireRefusal(t, "invalid type", err, unixfs_world.ErrInvalidFSType)

	// A failed lookup of the target object is not a refusal.
	op = unixfs_world.NewFsInitOp("fs/refusals", fsType, nil, false, ts)
	err = applyInTx(ctx, t, eng, le, op, failLookups)
	requireNotRefusal(t, "lookup failure", err, errTestLookup)
}

// TestFsOpMissingObjectRefusal pins that a filesystem operation on an object the
// World does not hold is a refusal, and that a failed lookup is not.
func TestFsOpMissingObjectRefusal(t *testing.T) {
	// Build a World with no object at the missing key.
	ctx, eng, le := newRefusalTestWorld(t)
	fsType := unixfs_world.FSType_FSType_FS_NODE
	paths := []*unixfs_block.FSPath{{Nodes: []string{"dir"}}}
	missing := "fs/missing"
	ts := time.Unix(1000, 0)

	// Each filesystem operation refuses an object that is absent.
	ops := map[string]world.Operation{
		"mknod":    unixfs_world.NewFsMknodOp(missing, fsType, paths, unixfs_block.NodeType_NodeType_DIRECTORY, 0, ts),
		"remove":   unixfs_world.NewFsRemoveOp(missing, fsType, paths, ts),
		"setperms": unixfs_world.NewFsSetPermissionsOp(missing, fsType, paths, 0, ts),
		"setmodts": unixfs_world.NewFsSetModTimestampOp(missing, fsType, paths, ts),
		"truncate": unixfs_world.NewFsTruncateOp(missing, fsType, paths[0], 0, ts),
		"rename":   unixfs_world.NewFsRenameOp(missing, fsType, paths[0], paths[0], ts),
		"copy":     unixfs_world.NewFsCopyOp(missing, fsType, paths[0], paths[0], ts),
	}
	for name, op := range ops {
		err := applyInTx(ctx, t, eng, le, op, nil)
		requireRefusal(t, name, err, world.ErrObjectNotFound)

		// A failed lookup of the same object waits instead.
		err = applyInTx(ctx, t, eng, le, op, failLookups)
		requireNotRefusal(t, name+" lookup failure", err, errTestLookup)
	}
}
