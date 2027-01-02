package auth_method_controller

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	auth_method "github.com/s4wave/spacewave/auth/method"
	"github.com/sirupsen/logrus"
)

// MethodConstructor constructs an authentication method.
type MethodConstructor = auth_method.Constructor

// Controller implements a common auth method controller.
//
// The controller contains an authentication method and provides it on a bus.
type Controller struct {
	// le is the logger.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// ctor is the constructor.
	ctor MethodConstructor

	// methodCtr holds the active method while Execute runs.
	methodCtr *ccontainer.CContainer[auth_method.Method]
	// methodID is the method identifier.
	methodID string
	// methodVersion is the method version.
	methodVersion controller.Version
}

// NewController constructs a new transport controller.
func NewController(
	le *logrus.Entry,
	bus bus.Bus,
	ctor MethodConstructor,
	methodID string,
	methodVersion controller.Version,
) *Controller {
	return &Controller{
		le: le.WithField("auth-method-id", methodID).
			WithField("auth-method-version", methodVersion.String()),
		bus:  bus,
		ctor: ctor,

		methodCtr:     ccontainer.NewCContainer[auth_method.Method](nil),
		methodID:      methodID,
		methodVersion: methodVersion,
	}
}

// GetControllerID returns the controller ID.
func (c *Controller) GetControllerID() string {
	return strings.Join([]string{
		"aperture",
		"auth",
		"method",
		c.methodID,
		c.methodVersion.String(),
	}, "/")
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		c.GetControllerID(),
		c.methodVersion,
		"auth method controller "+c.methodID+"@"+c.methodVersion.String(),
	)
}

// Execute executes the auth method controller.
func (c *Controller) Execute(ctx context.Context) error {
	// Log the start of authentication method loading.
	c.le.Debug("loading authentication method")

	// Construct the authentication method for this controller run.
	tpt, err := c.ctor(
		ctx,
		c.le,
		c,
	)
	if err != nil {
		return err
	}

	// Publish the method while the controller keeps it active and withdraw it
	// before closing on every exit path.
	defer tpt.Close()
	c.methodCtr.SetValue(tpt)
	defer c.methodCtr.SetValue(nil)

	// Run the method and wait for cancellation when it completes cleanly.
	err = tpt.Execute(ctx)
	if err == nil {
		<-ctx.Done()
		return nil
	}
	return err
}

// GetAuthMethod returns the controlled method.
func (c *Controller) GetAuthMethod(ctx context.Context) (auth_method.Method, error) {
	return c.methodCtr.WaitValue(ctx, nil)
}

// HandleDirective asks if the handler can resolve the directive.
// If the handler can resolve the directive, the handler returns a resolver.
// Otherwise, the handler returns nil.
// Any unexpected errors are returned for logging.
// It is safe to add a reference to the directive during this call.
func (c *Controller) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Inspect the directive type requested by the bus.
	dir := di.GetDirective()
	switch d := dir.(type) {
	case auth_method.AuthLookupMethod:
		// Return a resolver for authentication method lookups.
		return directive.R(c.resolveAuthLookupMethod(di, d))
	}

	// Leave unsupported directives unresolved.
	return nil, nil
}

// Close releases any resources used by the controller.
// Error indicates any issue encountered releasing.
func (c *Controller) Close() error {
	c.methodCtr.SetValue(nil)
	return nil
}

var (
	// _ is a type assertion
	_ controller.Controller = (*Controller)(nil)
	// _ is a type assertion
	_ auth_method.Handler = (*Controller)(nil)
)
