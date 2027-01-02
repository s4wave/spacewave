package plugin_space

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/bus/inmem"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/sirupsen/logrus"
)

type failingAddDirectiveBus struct {
	bus.Bus
	err error
}

func (b *failingAddDirectiveBus) AddDirective(
	ctx context.Context,
	dir directive.Directive,
	cb directive.ReferenceHandler,
) (directive.Instance, directive.Reference, error) {
	return nil, nil, b.err
}

// TestRunWorldWatchLoopJoinsResolverWatcher verifies that an early error from
// ExecuteBusWatchLoop stops and joins the resolver-change watcher goroutine
// even when the parent context remains active.
func TestRunWorldWatchLoopJoinsResolverWatcher(t *testing.T) {
	// Construct a controller backed by a bus whose AddDirective fails immediately.
	baseBus := inmem.NewBus(nil)
	sentinel := errors.New("watch setup failed")
	fb := &failingAddDirectiveBus{Bus: baseBus, err: sentinel}
	rawCtrl, err := NewFactory(fb).Construct(t.Context(), &Config{
		SpaceId: "space-test",
	}, controller.ConstructOpts{
		Logger: logrus.NewEntry(logrus.New()),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctrl := rawCtrl.(*Controller)

	// Run the watch loop with an active context so only loop cleanup can stop the watcher.
	err = ctrl.runWorldWatchLoop(t.Context(), "engine-test")
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected %v, got %v", sentinel, err)
	}

	// Verify no runWorldWatchLoop watcher goroutine remains alive.
	runtime.Gosched()
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	if strings.Contains(string(buf[:n]), "runWorldWatchLoop.func") {
		t.Fatalf("runWorldWatchLoop leaked its resolver watcher goroutine after returning")
	}
}
