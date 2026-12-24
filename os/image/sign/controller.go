// Package os_image_sign signs an OS image as a Forge Step, checking a
// rehearsal receipt whenever the rehearsed input is wired.
package os_image_sign

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/os/boot"
	os_image "github.com/s4wave/spacewave/os/image"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "os/image/sign"

// InputImage identifies the input holding the image store, a tree with
// image.s4wave, whose built image the Step signs.
const InputImage = "image"

// InputRehearsed identifies the optional input holding the rehearsal's receipt,
// a tree whose root file records the image root the rehearsal booted.
const InputRehearsed = "rehearsed"

// InputApproved identifies an optional human approval gate input (such as a
// glados/agent-step approve output). When wired in a Flowgraph, signing waits
// for the gate to activate; when omitted, signing runs automatically.
const InputApproved = "approved"

// OutputAuthorization identifies the output tree holding the authorization
// file, the os_image.AuthorizationFile that install publishes into the image
// store.
const OutputAuthorization = "authorization"

// Controller signs one image with the Worker peer's key.
type Controller struct {
	// le is the log entry.
	le *logrus.Entry
	// b is the Worker's bus, which reaches the holder of its peer's key.
	b bus.Bus
	// conf is the configuration.
	conf *Config
	// inputVals holds the image and rehearsed inputs.
	inputVals forge_target.InputMap
	// handle contains the controller handle.
	handle forge_target.ExecControllerHandle
}

// NewController constructs a new image sign controller.
func NewController(le *logrus.Entry, b bus.Bus, conf *Config) *Controller {
	return &Controller{le: le, b: b, conf: conf}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "OS image sign controller")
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

// Execute signs the built image of the image input's store as the peer the
// Execution runs as, and outputs the authorization as the tree install
// mounts. When the optional rehearsed input is wired, it refuses to sign
// unless the receipt names the same image root. The key stays with its
// holder; only the signature crosses the bus.
func (c *Controller) Execute(ctx context.Context) error {
	// Check out the image store and, when wired, the optional rehearsal receipt.
	dir, err := os.MkdirTemp("", "os-image-sign-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	inputs, hasRehearsed := signInputs(c.inputVals)
	if err := forge_lib_util_inputfs.CheckoutAll(ctx, c.handle, c.inputVals, dir, inputs); err != nil {
		return err
	}

	// Read the store's built image and verify the receipt when rehearsal ran.
	if _, err := forge_lib_util_inputfs.File(filepath.Join(dir, InputImage), boot.ImageFile); err != nil {
		return errors.Wrapf(err, "input %q", InputImage)
	}
	image, err := boot.ReadImage(ctx, filepath.Join(dir, InputImage))
	if err != nil {
		return errors.Wrapf(err, "input %q", InputImage)
	}
	root := image.GetRootRef()
	if hasRehearsed {
		if err := verifyRehearsedRoot(filepath.Join(dir, InputRehearsed), root); err != nil {
			return err
		}
	}
	data, err := os_image.MarshalImage(image)
	if err != nil {
		return err
	}

	// Ask the key's holder to sign, and check the answer as a booting machine
	// pinning this peer would.
	signer := c.handle.GetPeerId()
	signed, err := peer.ExSignWithPeer(ctx, c.b, signer, os_image.ImageContext, data)
	if err != nil {
		return errors.Wrap(err, "sign image")
	}
	authorized, _, err := os_image.VerifyImage(signed, []peer.ID{signer})
	if err != nil {
		return err
	}
	if !authorized.EqualVT(image) {
		return errors.Errorf("signer authorized %s, not %s", authorized.GetRootRef().MarshalString(), root.MarshalString())
	}

	// Store the authorization file as the output tree.
	out := filepath.Join(dir, OutputAuthorization)
	if err := os.Mkdir(out, 0o700); err != nil {
		return err
	}
	if err := os_image.WriteAuthorization(filepath.Join(out, os_image.AuthorizationFile), signed); err != nil {
		return err
	}
	ref, err := forge_lib_util_inputfs.StoreDir(ctx, c.handle, out)
	if err != nil {
		return err
	}
	return c.handle.SetOutputs(ctx, forge_value.ValueSlice{
		forge_value.NewValueWithBlockRef(OutputAuthorization, ref),
	}, true)
}

// signInputs returns the inputs to check out for signing: image is always
// required, and rehearsed is included only when wired.
func signInputs(inputVals forge_target.InputMap) (inputs []string, hasRehearsed bool) {
	_, hasRehearsed = inputVals[InputRehearsed]
	inputs = []string{InputImage}
	if hasRehearsed {
		inputs = append(inputs, InputRehearsed)
	}
	return inputs, hasRehearsed
}

// verifyRehearsedRoot reads the image root a rehearsal receipt records and
// returns an error unless it matches expected.
func verifyRehearsedRoot(receipt string, expected *block.BlockRef) error {
	// Read the root file rehearse.sh writes from the guest's authorization report.
	path, err := forge_lib_util_inputfs.File(receipt, "root")
	if err != nil {
		return errors.Wrapf(err, "input %q", InputRehearsed)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return errors.Wrapf(err, "input %q", InputRehearsed)
	}
	booted, err := block.UnmarshalBlockRefB58(strings.TrimSpace(string(data)))
	if err != nil {
		return errors.Wrapf(err, "input %q", InputRehearsed)
	}

	// Refuse any receipt that names a different image root.
	if !booted.EqualsRef(expected) {
		return errors.Errorf("rehearsal booted %s, not the image's root %s", booted.MarshalString(), expected.MarshalString())
	}
	return nil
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
