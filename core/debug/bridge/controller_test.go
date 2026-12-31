//go:build !js

package debug_bridge

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/sirupsen/logrus"

	web_view "github.com/s4wave/spacewave/bldr/web/view"
)

// fakeWebView stands in for the page, which this test never calls.
type fakeWebView struct {
	web_view.WebView
}

// startBridge runs a bridge on the socket path, on a bus of its own as another
// process has, and returns the result of its Execute.
func startBridge(ctx context.Context, t *testing.T, path string) <-chan error {
	// Offer the page that the bridge waits for.
	le := logrus.NewEntry(logrus.New())
	b, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	release, err := b.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		if _, ok := di.GetDirective().(web_view.LookupWebView); !ok {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]web_view.LookupWebViewValue{&fakeWebView{}}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Run the controller alone, without the loader that would retry it.
	conf := &Config{SocketPath: path}
	ctrl := &Controller{BusController: bus.NewBusController(le, b, conf, ControllerID, Version, controllerDescrip)}
	done := make(chan error, 1)
	go func() { done <- ctrl.Execute(ctx) }()
	return done
}

// TestBridgeKeepsRunningSocket starts a second bridge on the socket path of a
// running one. The running one keeps it, and a third takes over once the first
// is gone.
func TestBridgeKeepsRunningSocket(t *testing.T) {
	// Use a short socket path in a temporary directory.
	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(".tmp", "dbg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	path := filepath.Join(root, "debug.sock")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Run the first bridge until it answers.
	firstCtx, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	first := startBridge(firstCtx, t, path)
	waitListening(ctx, t, path)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	// The second reports the socket in use and leaves it alone.
	secondCtx, stopSecond := context.WithTimeout(ctx, time.Second)
	defer stopSecond()
	secondErr := <-startBridge(secondCtx, t, path)
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("the running bridge lost its socket: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the socket of the running bridge was replaced")
	}
	if secondErr == nil || secondCtx.Err() != nil {
		t.Fatalf("the second bridge did not report the socket in use: %v", secondErr)
	}

	// The path is free for the next once the first has stopped.
	stopFirst()
	<-first
	thirdCtx, stopThird := context.WithCancel(ctx)
	defer stopThird()
	third := startBridge(thirdCtx, t, path)
	waitListening(ctx, t, path)
	stopThird()
	<-third
}

// waitListening waits until a listener accepts a connection on path.
func waitListening(ctx context.Context, t *testing.T, path string) {
	for {
		conn, err := net.Dial("unix", path)
		if err == nil {
			_ = conn.Close()
			return
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		//gostyle:timer external
		<-time.After(time.Millisecond)
	}
}
