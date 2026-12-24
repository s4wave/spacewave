package world

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	boilerplate_controller "github.com/aperturerobotics/controllerbus/example/boilerplate/controller"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// namedEngine is an Engine stand-in told apart by name.
type namedEngine struct {
	Engine
	name string
}

// replacingTestController serves whichever engine its container holds under
// one engine ID.
type replacingTestController struct {
	id      string
	engines *ccontainer.CContainer[*Engine]
}

// GetControllerInfo identifies the test controller.
func (c *replacingTestController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("world/test/replacing", controller.MustParseVersion("0.0.1"), "replacing test engine")
}

// GetWorldEngine waits for an engine to be served.
func (c *replacingTestController) GetWorldEngine(ctx context.Context) (Engine, error) {
	val, err := c.engines.WaitValue(ctx, nil)
	if err != nil {
		return nil, err
	}
	return *val, nil
}

// AcquireWorldEngine waits for an engine to be served. The stand-in engines
// never close, so release does nothing.
func (c *replacingTestController) AcquireWorldEngine(ctx context.Context) (Engine, func(), error) {
	eng, err := c.GetWorldEngine(ctx)
	if err != nil {
		return nil, nil, err
	}
	return eng, func() {}, nil
}

// WaitWorldEngineReplaced waits until eng is no longer served.
func (c *replacingTestController) WaitWorldEngineReplaced(ctx context.Context, eng Engine) error {
	_, err := c.engines.WaitValueWithValidator(ctx, func(current *Engine) (bool, error) {
		return current == nil || *current != eng, nil
	}, nil)
	return err
}

// HandleDirective resolves lookups of the controller's engine ID.
func (c *replacingTestController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if lookup, ok := di.GetDirective().(LookupWorldEngine); ok && lookup.LookupWorldEngineID() == c.id {
		return directive.R(NewWorldEngineResolver(c))
	}
	return nil, nil
}

// Execute waits for the controller to be removed.
func (c *replacingTestController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// Close releases nothing.
func (c *replacingTestController) Close() error { return nil }

// TestBusEngineFollowsReplacedEngine checks that a BusEngine reaches the engine
// a controller serves after replacing its engine within one run.
func TestBusEngineFollowsReplacedEngine(t *testing.T) {
	// Start a fresh bus.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, _, err := core.NewCoreBus(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}

	// Serve the first engine from a controller on the bus.
	var first, second Engine = &namedEngine{name: "first"}, &namedEngine{name: "second"}
	ctrl := &replacingTestController{id: "test-engine", engines: ccontainer.NewCContainer(&first)}
	rel, err := b.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Replace the engine while a caller holds the first one.
	eng := NewBusEngine(ctx, b, "test-engine")
	var seen []string
	err = AccessEngine(ctx, eng, func(ctx context.Context, eng Engine) error {
		// Record the engine. The successor ends the access.
		name := eng.(*namedEngine).name
		seen = append(seen, name)
		if name != "first" {
			return nil
		}

		// Replace the first engine and wait for its access to end.
		ctrl.engines.SetValue(&second)
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[1] != "second" {
		t.Fatalf("accessed engines %v, want [first second]", seen)
	}
}

// testEngineConfig configures the controllers of a testEngineFactory.
type testEngineConfig struct {
	*boilerplate_controller.Config
}

// GetEngineId returns the engine ID every test controller serves.
func (c *testEngineConfig) GetEngineId() string { return "test-engine" }

// EqualsConfig reports whether other is this config.
func (c *testEngineConfig) EqualsConfig(other config.Config) bool { return other == config.Config(c) }

// failingTestController serves an engine until its run fails.
type failingTestController struct {
	*replacingTestController
	// fail ends the run with an error once it closes, unless it is nil.
	fail <-chan struct{}
}

// Execute waits for the controller to be removed or to fail.
func (c *failingTestController) Execute(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case <-c.fail:
		return errors.New("test run failed")
	}
}

// testEngineFactory constructs the controllers sent to it, in order.
type testEngineFactory struct {
	controller.Factory
	// next holds the controllers to construct.
	next chan controller.Controller
}

// Construct waits for the next controller.
func (f *testEngineFactory) Construct(ctx context.Context, _ config.Config, _ controller.ConstructOpts) (controller.Controller, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case ctrl := <-f.next:
		return ctrl, nil
	}
}

// serveNamed returns a controller that serves one named engine.
func serveNamed(name string, fail <-chan struct{}) *failingTestController {
	var eng Engine = &namedEngine{name: name}
	return &failingTestController{
		replacingTestController: &replacingTestController{id: "test-engine", engines: ccontainer.NewCContainer(&eng)},
		fail:                    fail,
	}
}

// GetSeqno returns a fixed revision, which StartEngine reads.
func (e *namedEngine) GetSeqno(context.Context) (uint64, error) { return 1, nil }

// TestStartEngineUsesItsOwnController checks that StartEngine never uses the
// engine an earlier controller still serves under the same ID, follows a
// restart of its own controller, and finds its successor by ID once its
// reference is released.
func TestStartEngineUsesItsOwnController(t *testing.T) {
	// Leave the controller of an earlier start on the bus.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	b, _, err := core.NewCoreBus(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	releaseOld, err := b.AddController(ctx, serveNamed("old", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOld()

	// Start an engine whose controller runs only after the lookup had time to
	// find the old one.
	factory := &testEngineFactory{Factory: boilerplate_controller.NewFactory(b), next: make(chan controller.Controller)}
	fail := make(chan struct{})
	restart := make(chan struct{})
	go func() {
		time.Sleep(100 * time.Millisecond)
		factory.next <- serveNamed("first", fail)
		<-restart
		factory.next <- serveNamed("second", nil)
	}()
	eng, ref, err := StartEngine(ctx, b, &testEngineConfig{Config: &boilerplate_controller.Config{ExampleField: "engine"}}, factory)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()

	// Fail the first run while a caller uses its engine.
	var seen []string
	err = AccessEngine(ctx, eng, func(ctx context.Context, eng Engine) error {
		name := eng.(*namedEngine).name
		seen = append(seen, name)
		if name != "first" {
			return nil
		}
		close(fail)
		<-ctx.Done()
		close(restart)
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "first" || seen[1] != "second" {
		t.Fatalf("accessed engines %v, want [first second]", seen)
	}

	// Release the controller. The engine moves on to the one that serves the ID.
	ref.Release()
	for name := ""; name != "old"; {
		err = AccessEngine(ctx, eng, func(_ context.Context, eng Engine) error {
			name = eng.(*namedEngine).name
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
