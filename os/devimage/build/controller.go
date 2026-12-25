// Package os_devimage_build builds the Spacewave OS development image in the Space
// as a Forge Step.
package os_devimage_build

import (
	"context"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_devimage "github.com/s4wave/spacewave/os/devimage"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "os/devimage/build"

// InputTools identifies the input holding the tools tree.
const InputTools = "tools"

// OutputSystem identifies the output holding the image's UnixFS tree.
const OutputSystem = "system"

// Controller builds one development image.
type Controller struct {
	// le logs each unpacked download and the finished image.
	le *logrus.Entry
	// conf pins the downloads.
	conf *Config
	// fetch opens each download.
	fetch os_devimage.FetchFunc
	// inputVals holds the tools input.
	inputVals forge_target.InputMap
	// handle contains the controller handle.
	handle forge_target.ExecControllerHandle
}

// NewController constructs a new development image build controller. A nil fetch
// downloads over HTTPS from public hosts.
func NewController(le *logrus.Entry, conf *Config, fetch os_devimage.FetchFunc) *Controller {
	if fetch == nil {
		fetch = os_devimage.NewFetcher()
	}
	return &Controller{le: le, conf: conf, fetch: fetch}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "OS development image build controller")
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

// Execute assembles the image in a temporary directory, writes it into the Space
// and outputs its tree. The directory needs about 4 GB of disk.
func (c *Controller) Execute(ctx context.Context) error {
	// Check out the tools beside the image's root.
	dir, err := os.MkdirTemp("", "os-devimage-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	if err := forge_lib_util_inputfs.CheckoutAll(ctx, c.handle, c.inputVals, dir, []string{InputTools}); err != nil {
		return err
	}
	root := filepath.Join(dir, OutputSystem)
	if err := os.Mkdir(root, 0o755); err != nil { //nolint:gosec // the mode of the image's root
		return err
	}

	// Assemble the image. A link in the tools, which come from the Space, must not
	// lead to a file of the host.
	tools, err := os.OpenRoot(filepath.Join(dir, InputTools))
	if err != nil {
		return err
	}
	defer tools.Close() //nolint:errcheck
	if err := os_devimage.Assemble(ctx, c.le, c.conf.GetLock(), c.fetch, tools.FS(), root, dir); err != nil {
		return errors.Wrap(err, "assemble image")
	}

	// Write it into the Space.
	var tree *block.BlockRef
	err = c.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		var err error
		tree, err = os_devimage.WriteTree(ctx, cs, root)
		return err
	})
	if err != nil {
		return errors.Wrap(err, "write image")
	}
	c.le.WithField("image", tree.MarshalString()).Info("built development image")
	return c.handle.SetOutputs(ctx, forge_value.ValueSlice{forge_value.NewValueWithBlockRef(OutputSystem, tree)}, true)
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
