package unixfs_mount

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cast"
)

// MountController is a controller that manages mounting UnixFS cursors to
// locations on the host filesystem.
type MountController interface {
	// Controller indicates this is a controller-bus controller.
	controller.Controller
	// InitUnixFSMountController initializes the UnixFS mount controller.
	// This is called before Execute().
	// Any error returned cancels execution of the controller.
	InitUnixFSMountController(
		ctx context.Context,
		handle *unixfs.FSHandle,
	) error
	// WaitUnixFSMounted waits for the FS to be mounted or ctx canceled.
	// Returns nil when the FS is mounted.
	WaitUnixFSMounted(ctx context.Context) error
}

// MountControllerConfig is a configuration for a MountController.
type MountControllerConfig interface {
	// Config indicates this is a controller-bus config.
	config.Config
	// BuildUnixFSMountController constructs the unixfs_mount.MountController.
	// The mount controller should not actually mount until Execute is called.
	// If err == nil the MountController should not be nil.
	BuildUnixFSMountController(b bus.Bus, le *logrus.Entry) (MountController, error)
	// SetMountPath configures the destination path to mount to.
	SetMountPath(npath string)
	// ApplyVolumeMountAttributes applies the CSI volume mount attributes.
	// These are extra arguments for the config.
	// For example: fuse: allow_other "true" -> enable allow_other.
	// The config can optionally ignore attributes that are unknown, or return an error.
	ApplyVolumeMountAttributes(attributes map[string]string) error
}

// DefaultMountControllerConfig is the default MountController to use.
var DefaultMountControllerConfig = &configset_proto.ControllerConfig{
	Id: "hydra/unixfs/mount/fuse",
}

// ApplyBoolVolumeAttribute applies a boolean volume attribute to a target.
func ApplyBoolVolumeAttribute(attrs map[string]string, tgt *bool, attrName string) error {
	// Read the optional value and leave unset or empty attributes unchanged.
	attrValue, ok := attrs[attrName]
	if !ok || len(attrValue) == 0 || tgt == nil {
		return nil
	}

	// Parse the configured string into the target boolean.
	var err error
	*tgt, err = cast.ToBoolE(attrValue)
	if err != nil {
		return errors.Wrapf(err, "volume_attributes[%s]", attrName)
	}

	return nil
}
