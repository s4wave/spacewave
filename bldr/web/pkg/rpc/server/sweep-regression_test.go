package web_pkg_rpc_server

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
	"github.com/sirupsen/logrus"
)

// repeatedIdleController keeps the LookupWebPkg directive alive and lets the
// test trigger idle transitions after the tracker exits.
type repeatedIdleController struct {
	handlerCh chan directive.ResolverHandler
}

func (c *repeatedIdleController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("repeated-idle", controller.MustParseVersion("0.0.1"), "test")
}
func (c *repeatedIdleController) Execute(context.Context) error { return nil }
func (c *repeatedIdleController) Close() error                  { return nil }
func (c *repeatedIdleController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(web_pkg.LookupWebPkg); !ok {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, h directive.ResolverHandler) error {
		select {
		case c.handlerCh <- h:
		default:
		}
		<-ctx.Done()
		return context.Canceled
	}), nil)
}

func TestWebPkgTrackerRepeatedIdleDoesNotDeadlock(t *testing.T) {
	t.Parallel()

	// Hold a second reference on LookupWebPkg("react") so the directive stays
	// alive after webPkgTracker exits; triggering idle transitions then must
	// not deadlock inside an unregistered or blocking AddIdleCallback.
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}
	defer b.Close()

	rc := &repeatedIdleController{handlerCh: make(chan directive.ResolverHandler, 1)}
	relIdle, err := b.AddController(ctx, rc, nil)
	if err != nil {
		t.Fatalf("AddController: %v", err)
	}
	defer relIdle()

	// Hold an independent reference to keep the directive instance alive.
	_, keepRef, err := b.AddDirective(ctx, web_pkg.NewLookupWebPkg("react"), nil)
	if err != nil {
		t.Fatalf("AddDirective keepRef: %v", err)
	}
	defer keepRef.Release()

	ctrl, err := NewController(le, b, &Config{})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	defer ctrl.Close()

	runFn, _ := ctrl.newWebPkgTracker("react")
	trCtx, trCancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- runFn(trCtx) }()

	// Wait for the resolver handler, then cancel and join the tracker.
	var h directive.ResolverHandler
	select {
	case h = <-rc.handlerCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for LookupWebPkg resolver")
	}
	trCancel()
	<-done

	// Trigger three idle transitions on the still-live directive; on base, the
	// leaked callback blocks forever on the second unbuffered/full errCh <- nil.
	flipDone := make(chan struct{})
	go func() {
		defer close(flipDone)
		for range 3 {
			h.MarkIdle(false)
			h.MarkIdle(true)
		}
	}()
	select {
	case <-flipDone:
	case <-time.After(time.Second):
		t.Fatal("idle callback deadlocked after webPkgTracker exited")
	}
}
