package plugin_host_scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/echo"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/keyed"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_entrypoint "github.com/s4wave/spacewave/bldr/plugin/entrypoint"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// TestGoPluginContinuousCallsDuringSwap calls a Go plugin continuously while
// the scheduler swaps it to a new revision and asserts zero failed calls.
func TestGoPluginContinuousCallsDuringSwap(t *testing.T) {
	// Set up a scheduler instance using the real Go plugin RPC mux.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	c := &Controller{le: le, conf: &Config{}}
	_, instance := c.newPluginInstance(pluginReference{pluginID: "go-svc"})
	c.setPluginStatus("go-svc", "", plugin.PluginState_PluginState_REQUESTED)

	// Start each worker with NewPluginRpcMux and an echo service on its bus.
	type workerRun struct {
		worker *pluginInstance
		ready  chan struct{}
	}
	started := make(chan *workerRun, 2)
	instance.executions = keyed.NewKeyedRefCount(func(key executionReference) (keyed.Routine, *pluginInstance) {
		_, worker := instance.newExecution(key)
		run := &workerRun{worker: worker, ready: make(chan struct{})}
		return func(ctx context.Context) error {
			defer worker.finishExecution(nil)
			started <- run
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-run.ready:
			}

			// Wire a real Go plugin bus + NewPluginRpcMux serving Echoer.
			pluginBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
			if err != nil {
				return err
			}
			echoMux := srpc.NewMux()
			if err := echo.SRPCRegisterEchoer(echoMux, echo.NewEchoServer(nil)); err != nil {
				return err
			}
			_, err = pluginBus.AddController(ctx, &staticEchoService{mux: echoMux}, nil)
			if err != nil {
				return err
			}
			rpcMux := plugin_entrypoint.NewPluginRpcMux(le, pluginBus)
			worker.updateRpcClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(rpcMux))))
			worker.finishInitialCapabilityRegistration(true)
			<-ctx.Done()
			return ctx.Err()
		}, worker
	})
	instance.executions.SetContext(ctx, true)
	defer instance.executions.ClearContext()
	defer instance.clearExecution(nil)

	candidate := func(rev uint64) *executePluginArgs {
		return &executePluginArgs{
			pluginHost: &testPluginHost{id: "native"},
			rev:        rev,
			manifestSnapshot: &manifest.ManifestSnapshot{
				ManifestRef: newTestManifestRef("go-svc", "native", rev, "go-candidate").GetManifestRef(),
			},
		}
	}

	// Boot revision 1 and wait until it is admitted and serving.
	rev1Done := make(chan error, 1)
	rev1Ctx, cancelRev1 := context.WithCancel(ctx)
	defer cancelRev1()
	go func() {
		rev1Done <- instance.execSelectedCandidate(rev1Ctx, candidate(1), false)
	}()
	run1 := <-started
	close(run1.ready)
	if _, err := instance.runningPluginCtr.WaitValueWithValidator(ctx, func(rp plugin.RunningPlugin) (bool, error) {
		return rp != nil, nil
	}, nil); err != nil {
		t.Fatalf("wait rev 1 running: %v", err)
	}

	// Continuously call Echo while revision 2 starts and swaps in.
	var totalCalls, failedCalls atomic.Int64
	stopCalls := make(chan struct{})
	callerDone := make(chan struct{})
	go func() {
		defer close(callerDone)
		for {
			select {
			case <-stopCalls:
				return
			default:
			}
			totalCalls.Add(1)
			rp := instance.runningPluginCtr.GetValue()
			if rp == nil {
				failedCalls.Add(1)
				time.Sleep(2 * time.Millisecond)
				continue
			}
			callCtx, callCancel := context.WithTimeout(ctx, 500*time.Millisecond)
			_, err := echo.NewSRPCEchoerClient(rp.GetRpcClient()).Echo(callCtx, &echo.EchoMsg{Body: "ping"})
			callCancel()
			if err != nil {
				failedCalls.Add(1)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	// Trigger revision 2 swap while holding its startup open for 60ms.
	cancelRev1()
	<-rev1Done
	rev2Done := make(chan error, 1)
	rev2Ctx, cancelRev2 := context.WithCancel(ctx)
	defer cancelRev2()
	go func() {
		rev2Done <- instance.execSelectedCandidate(rev2Ctx, candidate(2), false)
	}()
	run2 := <-started
	time.Sleep(60 * time.Millisecond)
	close(run2.ready)
	if _, err := instance.runningPluginCtr.WaitValueWithValidator(ctx, func(rp plugin.RunningPlugin) (bool, error) {
		return rp != nil && instance.activeExecution == run2.worker, nil
	}, nil); err != nil {
		t.Fatalf("wait rev 2 admitted: %v", err)
	}

	// Stop the caller and assert zero failed calls across the swap.
	close(stopCalls)
	<-callerDone
	t.Logf("total calls=%d failed calls=%d prepared=%v", totalCalls.Load(), failedCalls.Load(), run2.worker.prepared)
	if failed := failedCalls.Load(); failed != 0 {
		t.Fatalf("expected 0 failed calls during Go plugin swap, got %d (of %d)", failed, totalCalls.Load())
	}
	if !run2.worker.prepared {
		t.Fatal("expected Go plugin candidate to use prepared activation (P1)")
	}
}

// staticEchoService resolves LookupRpcService for echo.Echoer on a plugin bus.
type staticEchoService struct {
	mux srpc.Mux
}

func (s *staticEchoService) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test-echo", controller.MustParseVersion("0.0.1"), "test echo")
}
func (s *staticEchoService) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
func (s *staticEchoService) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if d, ok := di.GetDirective().(bifrost_rpc.LookupRpcService); ok && d.LookupRpcServiceID() == echo.SRPCEchoerServiceID {
		return directive.R(bifrost_rpc.NewLookupRpcServiceResolver(s.mux), nil)
	}
	return nil, nil
}
func (s *staticEchoService) Close() error { return nil }
