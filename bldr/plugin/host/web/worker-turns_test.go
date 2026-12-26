package plugin_host_web

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
	web_document "github.com/s4wave/spacewave/bldr/web/document"
	web_runtime "github.com/s4wave/spacewave/bldr/web/runtime"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// turnsTestRuntime is a web runtime without documents. Its document listing,
// the first step of execution cleanup, blocks until cleanup closes.
type turnsTestRuntime struct {
	web_runtime.WebRuntime
	statusCtr *ccontainer.CContainer[*web_runtime.WebRuntimeStatus]
	cleanup   chan struct{}
}

// GetWebRuntimeStatusCtr returns the status container.
func (r *turnsTestRuntime) GetWebRuntimeStatusCtr() *ccontainer.CContainer[*web_runtime.WebRuntimeStatus] {
	return r.statusCtr
}

// GetWebDocuments blocks until cleanup closes, then lists no documents.
func (r *turnsTestRuntime) GetWebDocuments(context.Context) (map[string]web_document.WebDocument, error) {
	<-r.cleanup
	return nil, nil
}

// GetWebWorkerOpenStream returns a function that opens no stream.
func (r *turnsTestRuntime) GetWebWorkerOpenStream(string) srpc.OpenStreamFunc {
	return func(context.Context, srpc.PacketDataHandler, srpc.CloseHandler) (srpc.PacketWriter, error) {
		return nil, errors.New("no worker")
	}
}

// turnsTestController resolves the web runtime lookup.
type turnsTestController struct {
	runtime web_runtime.WebRuntime
}

// GetControllerInfo returns the controller info.
func (c *turnsTestController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/web-runtime", Version, "test web runtime")
}

// Execute does nothing.
func (c *turnsTestController) Execute(context.Context) error { return nil }

// HandleDirective resolves LookupWebRuntime.
func (c *turnsTestController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(web_runtime.LookupWebRuntime); !ok {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]web_runtime.WebRuntime{c.runtime}), nil)
}

// Close does nothing.
func (c *turnsTestController) Close() error { return nil }

// TestReplacementWaitsForPredecessorCleanup starts a replacement while its
// predecessor still cleans up, as the scheduler does when a released plugin is
// loaded again. The worker ID must keep reaching only the predecessor's mux
// until that execution returned, and only the replacement's mux afterwards.
func TestReplacementWaitsForPredecessorCleanup(t *testing.T) {
	// Write the entrypoint both executions run.
	memFS := memfs.New()
	if err := billy_util.WriteFile(memFS, "p.mjs", []byte("export {}"), 0o755); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		handle, err := unixfs.NewFSHandle(unixfs_billy.NewBillyFSCursor(memFS, ""))
		if err != nil {
			t.Fatal(err)
		}
		defer handle.Release()

		// Build a host on a bus with the fake web runtime.
		le := logrus.NewEntry(logrus.New())
		b, _, err := core.NewCoreBus(ctx, le)
		if err != nil {
			t.Fatal(err)
		}
		runtime := &turnsTestRuntime{
			statusCtr: ccontainer.NewCContainer(&web_runtime.WebRuntimeStatus{}),
			cleanup:   make(chan struct{}),
		}
		finishCleanup := sync.OnceFunc(func() { close(runtime.cleanup) })
		defer finishCleanup()
		relRuntime, err := b.AddController(ctx, &turnsTestController{runtime: runtime}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer relRuntime()
		host, err := NewWebHost(b, le, "runtime-1", "", false)
		if err != nil {
			t.Fatal(err)
		}

		// execute starts one execution whose mux records its name.
		var served []string
		execute := func(ctx context.Context, name string) <-chan error {
			mux := srpc.NewMux(srpc.InvokerFunc(func(string, string, srpc.Stream) (bool, error) {
				served = append(served, name)
				return true, nil
			}))
			done := make(chan error, 1)
			go func() {
				done <- host.ExecutePlugin(ctx, "colors", "space-a", "exec", "root", "p.mjs", handle, handle, mux, nil)
			}()
			synctest.Wait()
			return done
		}

		// call routes one host call by worker ID to every mounted execution and
		// returns the executions that served it.
		call := func() []string {
			served = nil
			invokers, _, ref, err := bifrost_rpc.ExLookupRpcService(ctx, b, "svc", "web-worker/plugin/colors/exec", false, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ref.Release()
			for _, invoker := range invokers {
				strm := srpc.NewMsgStream(ctx, nil, nil)
				if _, err := invoker.InvokeMethod("svc", "method", strm); err != nil {
					t.Fatal(err)
				}
			}
			return served
		}

		// Run the first execution and stop it. Its cleanup blocks.
		firstCtx, stopFirst := context.WithCancel(ctx)
		first := execute(firstCtx, "first")
		if got := call(); len(got) != 1 || got[0] != "first" {
			t.Fatalf("call reached %v, want the first execution", got)
		}
		stopFirst()

		// Start the replacement while the first execution cleans up.
		second := execute(ctx, "second")
		if got := call(); len(got) != 1 || got[0] != "first" {
			t.Fatalf("call during cleanup reached %v, want the first execution only", got)
		}

		// Finish the cleanup. The replacement alone serves the worker ID.
		finishCleanup()
		<-first
		synctest.Wait()
		if got := call(); len(got) != 1 || got[0] != "second" {
			t.Fatalf("call after cleanup reached %v, want the second execution", got)
		}
		cancel()
		<-second
	})
}

// TestWorkerTurnsCancelWaiter checks that a canceled waiter gives up without
// taking the turn, and that other worker IDs never wait.
func TestWorkerTurnsCancelWaiter(t *testing.T) {
	// Hold one worker ID.
	var turns workerTurns
	release, err := turns.acquire(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}

	// Cancel a waiter for the held ID and take a free one.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := turns.acquire(ctx, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter returned %v, want DeadlineExceeded", err)
	}
	releaseOther, err := turns.acquire(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	releaseOther()

	// The released ID is free again.
	release()
	release, err = turns.acquire(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	release()
	if len(turns.held) != 0 {
		t.Fatalf("%d worker IDs still held", len(turns.held))
	}
}
