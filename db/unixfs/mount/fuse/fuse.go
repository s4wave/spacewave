//go:build linux

package unixfs_mount_fuse

import (
	"context"
	"os"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/unixfs/fuse"
	unixfs_mount "github.com/s4wave/spacewave/db/unixfs/mount"
	"github.com/sirupsen/logrus"
)

// ControllerID identifies the controller.
const ControllerID = "hydra/unixfs/mount/fuse"

// Version is the version of the implementation.
var Version = controller.MustParseVersion("0.0.1")

// Controller implements the fuse mount controller.
type Controller struct {
	// le is the logger.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// conf is the config.
	conf *Config
	// mountedCtr contains the mounted fuse.RootFS.
	mountedCtr *ccontainer.CContainer[*fuse.RootFS]
	// handle is the fs handle.
	handle *unixfs.FSHandle
	// fill is the whole-tree fill of a read-only mount, or nil.
	fill *fuse.TreeFill
}

// NewController constructs a new forwarding controller.
func NewController(
	bus bus.Bus,
	le *logrus.Entry,
	conf *Config,
) *Controller {
	return &Controller{
		bus:        bus,
		le:         le,
		conf:       conf,
		mountedCtr: ccontainer.NewCContainer[*fuse.RootFS](nil),
	}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"unixfs fuse mount",
	)
}

// InitUnixFSMountController initializes the UnixFS mount controller.
// This is called before Execute().
// Any error returned cancels execution of the controller.
func (c *Controller) InitUnixFSMountController(
	ctx context.Context,
	handle *unixfs.FSHandle,
) error {
	c.handle = handle
	return c.conf.Validate()
}

// SetTreeFill sets the whole-tree fill a read-only mount registers after its
// ordered prefetch list. Call it before Execute. The bus must carry the
// background controller factory. A writable mount ignores the fill.
func (c *Controller) SetTreeFill(fill *fuse.TreeFill) {
	c.fill = fill
}

// WaitUnixFSMounted waits for the FS to be mounted or ctx canceled.
// Returns nil when the FS is mounted.
func (c *Controller) WaitUnixFSMounted(ctx context.Context) error {
	_, err := c.WaitFuseRootFS(ctx)
	return err
}

// WaitFuseRootFS waits for the fuse RootFS to be mounted and returns it.
func (c *Controller) WaitFuseRootFS(ctx context.Context) (*fuse.RootFS, error) {
	return c.mountedCtr.WaitValue(ctx, nil)
}

// Execute executes the forwarding controller.
func (c *Controller) Execute(ctx context.Context) error {
	// Create the mount point.
	mountPath := c.conf.GetMountPath()
	if err := os.MkdirAll(mountPath, 0o755); err != nil {
		return err
	}

	// Mount the filesystem, unmounting and removing the mount point on return.
	le := c.le.WithField("mount-path", mountPath)
	rfs, err := fuse.Mount(
		ctx,
		le,
		mountPath,
		c.handle,
		c.conf.GetVerbose(),
		c.conf.GetReadOnly(),
		c.conf.BuildFuseMountOptions(),
	)
	if err != nil {
		return err
	}
	defer rfs.Close()
	defer func() {
		le.Debug("unmounting UnixFS FUSE mount")
		if err := fuse.Unmount(mountPath); err != nil {
			le.WithError(err).Error("unable to unmount FUSE fs")
		}
		if err := os.Remove(mountPath); err != nil {
			le.WithError(err).Error("unable to remove FUSE fs root")
		}
	}()

	// Publish the mount while it is served.
	c.mountedCtr.SetValue(rfs)
	defer c.mountedCtr.SetValue(nil)

	// Fill a read-only tree in the background after its prefetch list, without
	// delaying the mount, and release the fill before unmounting.
	if c.fill != nil && !c.conf.GetReadOnly() {
		le.Warn("ignoring the whole-tree fill of a writable mount")
	}
	if c.fill != nil && c.conf.GetReadOnly() {
		fillCtx, fillCancel := context.WithCancel(ctx)
		fillDone := fuse.StartTreeFill(fillCtx, le, c.bus, c.fill)
		defer func() {
			fillCancel()
			if fillDone != nil {
				<-fillDone
			}
		}()
	}

	// Serve requests until the controller stops or the server fails.
	errCh := make(chan error, 1)
	go func() {
		errCh <- rfs.Serve()
	}()
	select {
	case <-ctx.Done():
		return context.Canceled
	case err := <-errCh:
		return err
	}
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases any resources used by the controller.
// Error indicates any issue encountered releasing.
func (c *Controller) Close() error {
	if c.handle != nil {
		c.handle.Release()
	}
	return nil
}

// _ is a type assertion
var _ unixfs_mount.MountController = (*Controller)(nil)
