//go:build unix && !tinygo

package forge_worker_runtime

import (
	"context"
	stderrors "errors"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/bus/inmem"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	exec_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// TestForgeWorkerHoldParksJobs holds the computer of a declared Worker again and
// again while a Job runs. Every hold must stop the container without settling
// the Job, and the release must run it again.
func TestForgeWorkerHoldParksJobs(t *testing.T) {
	// Run the Worker with a declaration that stays in place.
	h := newWorkerHarness(t)
	admission := h.newAdmission("claim-1")
	h.tb.StaticResolver.AddFactory(forge_lib_docker.NewWorkerFactory(h.tb.Bus, admission, h.host))
	values := make(chan *workerDeclaration, 1)
	send := func(held bool) {
		values <- &workerDeclaration{declaration: h.declaration(), deviceKey: "devices/self", held: held, holdID: "hold"}
	}
	send(false)
	stopWorker := h.startWorkerStream(admission, &changingWorkerDeclarationStream{values: values})
	defer func() {
		if err := stopWorker(); !stderrors.Is(err, context.Canceled) {
			t.Errorf("Worker execution ended with %v", err)
		}
	}()

	// Hold and release the computer while the Job's container runs.
	running := newDockerGate(t)
	h.submit(t, "job/running", running)
	for range 3 {
		running.waitStarted(t)
		send(true)
		h.requireUnsettled(t, "job/running")
		send(false)
	}
	h.finish(t, "job/running", running)
}

// controllerSwitchBus reports each start and release of the Worker controller.
type controllerSwitchBus struct {
	bus.Bus
	// running receives true for a start and false for a release.
	running chan bool
}

// AddController replaces only the Worker controller.
func (b *controllerSwitchBus) AddController(ctx context.Context, ctrl controller.Controller, cb func(error)) (func(), error) {
	if _, ok := ctrl.(*worker_controller.Controller); !ok {
		return b.Bus.AddController(ctx, ctrl, cb)
	}
	b.running <- true
	return func() { b.running <- false }, nil
}

// TestForgeWorkerHoldWithoutDeclaration verifies that a Worker which its Device
// never declared obeys the hold, whether the hold comes before or after it, and
// works again after the release.
func TestForgeWorkerHoldWithoutDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name  string
		holds []bool
		want  []bool
	}{
		{"held while it runs", []bool{false, true, false}, []bool{true, false, true}},
		{"held before it starts", []bool{true, false}, []bool{true}},
		{"held twice", []bool{false, true, true, false}, []bool{true, false, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Run a Worker without a declaration.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			le := logrus.NewEntry(logrus.New())
			workerPeer, _, _, err := peer.NewPeerWithGenerateED25519()
			if err != nil {
				t.Fatal(err)
			}
			switches := &controllerSwitchBus{Bus: inmem.NewBus(directive_controller.NewController(ctx, le)), running: make(chan bool, 8)}
			applied := make(chan *s4wave_device.ForgeWorkerDeclaration, 8)
			values := make(chan *workerDeclaration)
			resource := &forgeWorkerResource{
				objectKey: "worker/test", b: switches, le: le, peerID: workerPeer.GetPeerID(), workerPeer: workerPeer,
				admission: &observingWorkerRuntime{applied: applied},
				openDeclarationWatch: func(context.Context, bus.Bus) (workerDeclarationStream, error) {
					return &changingWorkerDeclarationStream{ctx: ctx, values: values}, nil
				},
			}
			done := make(chan error, 1)
			go func() { done <- resource.Execute(nil, &forgeWorkerExecuteStream{ctx: ctx}) }()

			// Send each value, and require the controller to follow.
			for _, held := range tc.holds {
				values <- &workerDeclaration{deviceKey: "devices/self", held: held}
			}
			for i, want := range tc.want {
				select {
				case got := <-switches.running:
					if got != want {
						t.Fatalf("change %d: running=%v, want %v", i, got, want)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("change %d: running never became %v", i, want)
				}
			}

			// Require no further change until the Worker ends.
			cancel()
			if err := <-done; !stderrors.Is(err, context.Canceled) {
				t.Fatalf("Worker execution ended with %v", err)
			}
			if got := <-switches.running; got {
				t.Fatal("Worker controller started twice")
			}
		})
	}
}

// TestForgeWorkerHoldWaitsForExecutions verifies that a held Worker withdraws
// its capacity, which stops runtimes, only once no Execution controller of its
// own is left. Those outlive the Worker controller that asked for them.
func TestForgeWorkerHoldWaitsForExecutions(t *testing.T) {
	// Run a declared Worker.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	workerPeer, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	b := &controllerSwitchBus{Bus: inmem.NewBus(directive_controller.NewController(ctx, le)), running: make(chan bool, 8)}
	applied := make(chan *s4wave_device.ForgeWorkerDeclaration, 8)
	values := make(chan *workerDeclaration)
	resource := &forgeWorkerResource{
		objectKey: "worker/test", engineID: "engine", b: b, le: le, peerID: workerPeer.GetPeerID(), workerPeer: workerPeer,
		admission: &observingWorkerRuntime{applied: applied},
		openDeclarationWatch: func(context.Context, bus.Bus) (workerDeclarationStream, error) {
			return &changingWorkerDeclarationStream{ctx: ctx, values: values}, nil
		},
	}
	done := make(chan error, 1)
	go func() { done <- resource.Execute(nil, &forgeWorkerExecuteStream{ctx: ctx}) }()
	declaration := &s4wave_device.ForgeWorkerDeclaration{WorkerObjectKey: "worker/test"}
	values <- &workerDeclaration{deviceKey: "devices/self", declaration: declaration}
	if got := <-applied; got == nil {
		t.Fatal("declaration did not reach admission")
	}

	// Ask for Execution controllers of this Worker and of another one.
	add := func(dir directive.Directive) directive.Reference {
		_, ref, err := b.AddDirective(ctx, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	conf := func(workerKey, execKey string) *exec_controller.Config {
		return &exec_controller.Config{EngineId: "engine", WorkerObjectKey: workerKey, ObjectKey: execKey}
	}
	defer add(resolver.NewLoadControllerWithConfig(conf("worker/other", "exec/other"))).Release()
	loading := add(resolver.NewLoadControllerWithConfig(conf("worker/test", "exec/a")))
	executing := add(loader.NewExecController(exec_controller.NewFactory(b), conf("worker/test", "exec/a")))

	// Hold the computer, and end this Worker's directives one by one.
	values <- &workerDeclaration{deviceKey: "devices/self", declaration: declaration, held: true}
	for _, ref := range []directive.Reference{loading, executing} {
		select {
		case <-applied:
			t.Fatal("capacity was withdrawn while an Execution controller could run")
		case <-time.After(50 * time.Millisecond):
		}
		ref.Release()
	}
	select {
	case got := <-applied:
		if got != nil {
			t.Fatalf("held Worker was given %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("capacity was never withdrawn")
	}

	// End the Worker.
	cancel()
	if err := <-done; !stderrors.Is(err, context.Canceled) {
		t.Fatalf("Worker execution ended with %v", err)
	}
}
