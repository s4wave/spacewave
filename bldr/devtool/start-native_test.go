//go:build !js

package devtool

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	cbackoff "github.com/aperturerobotics/util/backoff/cbackoff"
	"github.com/aperturerobotics/util/ccontainer"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_web_plugin "github.com/s4wave/spacewave/bldr/web/plugin"
	"github.com/sirupsen/logrus"
)

type stubWebPluginServer struct {
	bldr_web_plugin.SRPCWebPluginServer
	failFirst atomic.Int32
	opens     chan struct{}
}

func (s *stubWebPluginServer) OpenOrFocusDesktop(
	_ context.Context,
	_ *bldr_web_plugin.OpenOrFocusDesktopRequest,
) (*bldr_web_plugin.OpenOrFocusDesktopResponse, error) {
	if s.failFirst.Add(-1) >= 0 {
		return nil, errors.New("desktop shell closed while outgoing Electron exits")
	}
	select {
	case s.opens <- struct{}{}:
	default:
	}
	return &bldr_web_plugin.OpenOrFocusDesktopResponse{Generation: 1}, nil
}

type stubRunningPlugin struct {
	bldr_plugin.RunningPlugin
	client srpc.Client
}

func (p *stubRunningPlugin) GetRpcClient() srpc.Client {
	return p.client
}

type swappableWebPluginHandler struct {
	current *ccontainer.CContainer[bldr_plugin.RunningPlugin]
}

func (h *swappableWebPluginHandler) HandleDirective(
	_ context.Context,
	di directive.Instance,
) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(bldr_plugin.LoadPlugin)
	if !ok || dir.LoadPluginID() != "web" {
		return nil, nil
	}
	return directive.R(&swappableWebPluginResolver{current: h.current}, nil)
}

type swappableWebPluginResolver struct {
	current *ccontainer.CContainer[bldr_plugin.RunningPlugin]
}

func (r *swappableWebPluginResolver) Resolve(
	ctx context.Context,
	handler directive.ResolverHandler,
) error {
	var cur bldr_plugin.RunningPlugin
	for {
		next, err := r.current.WaitValueChange(ctx, cur, nil)
		_ = handler.ClearValues()
		if err != nil {
			return err
		}
		cur = next
		if next != nil {
			_, _ = handler.AddValue(next)
			handler.MarkIdle(true)
		}
	}
}

func newStubRunningWebPlugin(t *testing.T, failFirst int32) (bldr_plugin.RunningPlugin, *stubWebPluginServer) {
	t.Helper()
	srv := &stubWebPluginServer{opens: make(chan struct{}, 4)}
	srv.failFirst.Store(failFirst)
	mux := srpc.NewMux()
	if err := bldr_web_plugin.SRPCRegisterWebPlugin(mux, srv); err != nil {
		t.Fatalf("register stub WebPlugin: %v", err)
	}
	return &stubRunningPlugin{client: srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))}, srv
}

// TestOpenDesktopWindowReopensAfterWebPluginSwap proves that openDesktopWindow
// calls OpenOrFocusDesktop on the initial web plugin, reopens on a replacement
// web plugin after a prepared swap (retrying transient lock contention while
// the previous Electron exits), and exits cleanly when ctx cancels.
func TestOpenDesktopWindowReopensAfterWebPluginSwap(t *testing.T) {
	prevBackoff := desktopReopenBackoff
	desktopReopenBackoff = func() cbackoff.BackOff {
		bo := cbackoff.NewExponentialBackOff()
		bo.InitialInterval = 5 * time.Millisecond
		bo.MaxInterval = 20 * time.Millisecond
		bo.MaxElapsedTime = 2 * time.Second
		bo.Reset()
		return bo
	}
	t.Cleanup(func() { desktopReopenBackoff = prevBackoff })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b, _, err := core.NewCoreBus(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}
	gen1, srv1 := newStubRunningWebPlugin(t, 0)
	gen2, srv2 := newStubRunningWebPlugin(t, 1)

	current := ccontainer.NewCContainer[bldr_plugin.RunningPlugin](gen1)
	releaseHandler, err := b.AddHandler(&swappableWebPluginHandler{current: current})
	if err != nil {
		t.Fatalf("AddHandler: %v", err)
	}
	defer releaseHandler()

	d := &DevtoolBus{b: b, ctx: ctx}
	done := make(chan error, 1)
	go func() { done <- d.openDesktopWindow(ctx) }()

	// Initial web plugin opens the desktop window once.
	select {
	case <-srv1.opens:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial OpenOrFocusDesktop")
	}

	// Simulate a prepared swap replacing gen1 with gen2 whose first open hits
	// transient single-instance lock contention before succeeding on retry.
	current.SetValue(gen2)
	select {
	case <-srv2.opens:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for replacement OpenOrFocusDesktop after web swap")
	}

	// Canceling ctx ends openDesktopWindow with nil.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("openDesktopWindow returned error on cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for openDesktopWindow to stop")
	}
}
