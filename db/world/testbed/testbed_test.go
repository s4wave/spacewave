package testbed

import (
	"context"
	"slices"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	world_block_engine "github.com/s4wave/spacewave/db/world/block/engine"
)

// mustDefaultTB is a testing.TB stub recording Fatal and Cleanup calls.
type mustDefaultTB struct {
	testing.TB

	fatalCalled bool
	cleanups    []func()
}

// fatalPanic is raised by Fatal to stop MustDefault like testing.Fatal does.
type fatalPanic struct{}

func (f *mustDefaultTB) Helper() {}

func (f *mustDefaultTB) Fatal(_ ...any) {
	f.fatalCalled = true
	panic(fatalPanic{})
}

func (f *mustDefaultTB) Cleanup(fn func()) {
	f.cleanups = append(f.cleanups, fn)
}

// TestMustDefaultFatalOnConstructionError verifies construction failure fails t.
func TestMustDefaultFatalOnConstructionError(t *testing.T) {
	// Catch the testing stub fatal signal while preserving unexpected panics.
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(fatalPanic); !ok {
				panic(r)
			}
		}
	}()

	// Require invalid World options to stop the test before returning a testbed.
	ftb := &mustDefaultTB{}
	tb := MustDefault(ftb, context.Background(), struct{}{})
	tb.Release()
	t.Error("MustDefault returned a testbed after a construction error")
}

// TestMustDefaultRegistersRelease verifies the success path registers
// tb.Release with t.Cleanup exactly once.
func TestMustDefaultRegistersRelease(t *testing.T) {
	// Construct a World testbed with the testing stub that records cleanup.
	ftb := &mustDefaultTB{}
	tb := MustDefault(ftb, context.Background())
	if tb == nil {
		t.Fatal("MustDefault returned nil testbed")
	}

	// Observe Release through a registered release function.
	released := false
	tb.AddReleaseFunc(func() { released = true })
	if len(ftb.cleanups) != 1 {
		t.Fatalf("expected 1 registered cleanup, got %d", len(ftb.cleanups))
	}
	ftb.cleanups[0]()
	if !released {
		t.Error("registered cleanup did not release the testbed")
	}
}

// TestReleaseStopsEngine verifies that Release has stopped the World engine by
// the time it closes the volume that the engine writes to.
func TestReleaseStopsEngine(t *testing.T) {
	// Report whether the World engine's controller is attached to the bus.
	tb, err := Default(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	running := func() bool {
		return slices.ContainsFunc(tb.Bus.GetControllers(), func(ctrl controller.Controller) bool {
			return ctrl.GetControllerInfo().GetId() == world_block_engine.ControllerID
		})
	}
	if !running() {
		t.Fatal("the World engine is not running")
	}

	// Release the testbed and require the engine to be gone.
	tb.Release()
	if running() {
		t.Fatal("Release left the World engine running")
	}
}
