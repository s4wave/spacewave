// Package os_image_name names a UnixFS tree of the Space as an OS image, as a Forge
// Step.
package os_image_name

import (
	"context"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/os/boot"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "os/image/name"

// InputSystem identifies the input holding the image's UnixFS tree.
const InputSystem = "system"

// OutputImage identifies the output holding the image store, a tree with
// image.s4wave.
const OutputImage = "image"

// Controller names one tree.
type Controller struct {
	// le logs the image it named.
	le *logrus.Entry
	// conf is the configuration.
	conf *Config
	// inputVals holds the system input.
	inputVals forge_target.InputMap
	// handle contains the controller handle.
	handle forge_target.ExecControllerHandle
}

// NewController constructs a new image name controller.
func NewController(le *logrus.Entry, conf *Config) *Controller {
	return &Controller{le: le, conf: conf}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "OS image name controller")
}

// InitForgeExecController initializes the Forge execution controller.
func (c *Controller) InitForgeExecController(
	ctx context.Context,
	inputVals forge_target.InputMap,
	handle forge_target.ExecControllerHandle,
) error {
	c.inputVals, c.handle = inputVals, handle
	return c.conf.Validate()
}

// Execute outputs an image store that names the system input under the World's
// transform.
func (c *Controller) Execute(ctx context.Context) error {
	// Take the input's root.
	ref, err := c.inputVals.ObjectRef(InputSystem)
	if err != nil {
		return errors.Wrapf(err, "input %q", InputSystem)
	}

	// Refer to it under the World's transform.
	image := &bucket.ObjectRef{}
	err = c.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the tree, which fails for anything but a directory.
		tree, err := forge_lib_util_inputfs.Open(ctx, cs, c.inputVals, InputSystem)
		if err != nil {
			return err
		}
		defer tree.Release()
		image = cs.RefWithInlineTransform(image)
		image.RootRef = ref.GetRootRef()
		return nil
	})
	if err != nil {
		return err
	}

	// Record it in a store.
	dir, err := os.MkdirTemp("", "os-image-name-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	store := filepath.Join(dir, OutputImage)
	if err := boot.NameImage(ctx, c.le, store, image); err != nil {
		return errors.Wrap(err, "name image")
	}

	// Output the store.
	out, err := forge_lib_util_inputfs.StoreDir(ctx, c.handle, store)
	if err != nil {
		return err
	}
	c.le.WithField("image", image.GetRootRef().MarshalString()).Info("named image")
	return c.handle.SetOutputs(ctx, forge_value.ValueSlice{forge_value.NewValueWithBlockRef(OutputImage, out)}, true)
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases any resources used by the controller.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ forge_target.ExecController = ((*Controller)(nil))
