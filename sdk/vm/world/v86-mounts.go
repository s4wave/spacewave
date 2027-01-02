package s4wave_vm_world

import (
	"context"
	"slices"
	"strings"
	"time"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_v86fs "github.com/s4wave/spacewave/db/unixfs/v86fs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	"github.com/sirupsen/logrus"
)

// homeMountPath is the guest filesystem path at which the auto-provisioned
// home mount is attached.
const homeMountPath = "/home"

// registerV86ConfigMounts reads V86Config.Mounts on the VmV86 at objectKey
// and registers each non-home mount on the v86fs server. The v86 resource
// registers /home only while a runtime uses it. The guest is notified of the
// mount set via MOUNT_NOTIFY frames on session join (seeded by the server).
//
// Returns a cleanup closure that releases every opened FSHandle. Callers must
// invoke cleanup during factory shutdown so handle refcounts drop cleanly.
// A missing object or missing config is not an error. The returned cleanup is
// a no-op in that case.
func registerV86ConfigMounts(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	objectKey string,
	srv *unixfs_v86fs.Server,
) (func(), error) {
	// Open the VM object whose configured mounts will be registered.
	objState, found, err := ws.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, errors.Wrap(err, "get vm object")
	}
	if !found {
		return func() {}, nil
	}

	// Read the VM mount configuration from its block state.
	var cfg *s4wave_vm.V86Config
	_, _, err = world.AccessObjectState(ctx, objState, false, func(bcs *block.Cursor) error {
		vm, unmarshalErr := block.UnmarshalBlock[s4wave_vm.VmV86](ctx, bcs)
		if unmarshalErr != nil {
			return unmarshalErr
		}
		if vm != nil {
			cfg = vm.GetConfig().CloneVT()
		}
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "read v86 config")
	}
	if cfg == nil || len(cfg.GetMounts()) == 0 {
		return func() {}, nil
	}

	// Retain opened mount handles and unregister them during factory cleanup.
	var opened []*unixfs.FSHandle
	registered := make([]string, 0, len(cfg.GetMounts()))
	cleanup := func() {
		for _, name := range registered {
			srv.RemoveMount(name)
		}
		for _, h := range opened {
			h.Release()
		}
	}

	// Register configured non-home mounts on the filesystem server.
	for _, mnt := range cfg.GetMounts() {
		path := mnt.GetPath()
		objKey := mnt.GetObjectKey()
		if path == homeMountPath {
			continue
		}
		if path == "" || objKey == "" {
			continue
		}
		name := deriveV86MountName(path, registered)
		if name == "" {
			continue
		}
		handle, err := openFSHandleForObject(ctx, le, ws, objKey)
		if err != nil {
			cleanup()
			return nil, errors.Wrapf(err, "open v86 mount %q -> %s", path, objKey)
		}
		opened = append(opened, handle)
		srv.AddMount(name, path, handle)
		registered = append(registered, name)
	}
	return cleanup, nil
}

// homeMountName is the v86fs MOUNT name of the home mount.
const homeMountName = "home"

// deriveV86MountName converts a guest mount path into the v86fs MOUNT name
// used to look the mount up in the server, or "" for the guest root. The first
// path segment is the name, so "/workspace" -> "workspace", unless a boot
// asset, the home mount or a mount in taken has it. The whole path is the name
// then, so "/mnt/a" and "/mnt/b" stay two mounts.
func deriveV86MountName(path string, taken []string) string {
	// Take the first segment of a path below the guest root.
	trimmed := strings.Trim(path, "/")
	name, _, _ := strings.Cut(trimmed, "/")
	if name == "" {
		return ""
	}

	// Fall back to the whole path for a name that is already in use.
	_, _, bootAsset := v86AssetPreds(name)
	if bootAsset || name == homeMountName || slices.Contains(taken, name) {
		return "/" + trimmed
	}
	return name
}

// ensureHomeMount guarantees the VmV86 at =vmObjectKey= carries a writable
// home mount and registers it on the current v86fs server before runtime load.
// Repeated starts reuse the deterministic =<vm>-home= UnixFS object. The
// caller keeps the returned registration for the shared runtime lifetime.
func ensureHomeMount(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	vmObjectKey string,
	srv *unixfs_v86fs.Server,
) (func(), error) {
	// Require the VM object key before provisioning its home mount.
	if vmObjectKey == "" {
		return nil, errors.New("vm object key is required")
	}

	// Open the VM object whose home mount must be ensured.
	vmObjState, found, err := ws.GetObject(ctx, vmObjectKey)
	defer world.ReleaseObjectState(vmObjState)
	if err != nil {
		return nil, errors.Wrap(err, "get vm object")
	}
	if !found {
		return nil, errors.Errorf("vm-v86 object %q not found", vmObjectKey)
	}

	// Read the VM configuration before resolving its home mount.
	var cfg *s4wave_vm.V86Config
	_, _, err = world.AccessObjectState(ctx, vmObjState, false, func(bcs *block.Cursor) error {
		vm, unmarshalErr := block.UnmarshalBlock[s4wave_vm.VmV86](ctx, bcs)
		if unmarshalErr != nil {
			return unmarshalErr
		}
		if vm != nil {
			cfg = vm.GetConfig().CloneVT()
		}
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "read v86 config")
	}
	if cfg == nil {
		cfg = &s4wave_vm.V86Config{}
	}

	// Reuse the configured home object or provision a deterministic home mount.
	homeObjectKey := ""
	for _, mount := range cfg.GetMounts() {
		if mount.GetPath() == homeMountPath {
			homeObjectKey = mount.GetObjectKey()
			break
		}
	}
	if homeObjectKey == "" {
		homeObjectKey = vmObjectKey + "-home"
		if err := ensureEmptyFSNodeObject(ctx, ws, homeObjectKey); err != nil {
			return nil, errors.Wrap(err, "provision home unixfs object")
		}

		cfg.Mounts = append(cfg.GetMounts(), &s4wave_vm.VmMount{
			Path:      homeMountPath,
			ObjectKey: homeObjectKey,
			Writable:  true,
		})
		op := s4wave_vm.NewSetV86ConfigOp(vmObjectKey, cfg)
		if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err != nil {
			return nil, errors.Wrap(err, "apply set-config op with home mount")
		}
	}

	// Open and register the home mount for the runtime lifetime.
	handle, err := openFSHandleForObject(ctx, le, ws, homeObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "open v86 home mount")
	}
	srv.AddMount(homeMountName, homeMountPath, handle)
	return func() {
		srv.RemoveMount(homeMountName)
		handle.Release()
	}, nil
}

// ensureEmptyFSNodeObject creates an empty UnixFS FS-node world object at
// =objKey= if one does not already exist. Existing objects are left
// untouched so repeated calls are idempotent across VM restarts.
func ensureEmptyFSNodeObject(
	ctx context.Context,
	ws world.WorldState,
	objKey string,
) error {
	// Check whether the UnixFS home object already exists.
	{
		objectState, found, err := ws.GetObject(ctx, objKey)
		world.ReleaseObjectState(objectState)
		if err != nil {
			return errors.Wrap(err, "probe fs-node object")
		} else if found {
			return nil
		}
	}

	// Create the empty UnixFS home object, allowing concurrent creation.
	op := &unixfs_world.FsInitOp{
		ObjectKey: objKey,
		FsType:    unixfs_world.FSType_FSType_FS_NODE,
		Timestamp: timestamppb.New(time.Now()),
	}
	_, _, err := ws.ApplyWorldOp(ctx, op, "")
	if errors.Is(err, world.ErrObjectExists) {
		return nil
	}
	if err != nil {
		return errors.Wrap(err, "create fs-node object")
	}
	return nil
}
