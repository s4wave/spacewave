package plugin_host_scheduler

import (
	"context"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	"github.com/sirupsen/logrus"
)

// memoryLimitFixture runs candidates whose workers follow a script per rev.
type memoryLimitFixture struct {
	// instance is the logical binding under test.
	instance *pluginInstance
	// starts receives the rev of each worker as it starts.
	starts chan uint64
}

// newMemoryLimitFixture builds a binding whose worker for each rev runs the
// script. The script's error ends the worker as its execution result.
func newMemoryLimitFixture(t *testing.T, script map[uint64]func(ctx context.Context, worker *pluginInstance) error) *memoryLimitFixture {
	// Build the binding and record every start.
	c := &Controller{le: logrus.NewEntry(logrus.New()), conf: &Config{}}
	_, instance := c.newPluginInstance(pluginReference{pluginID: "sample"})
	f := &memoryLimitFixture{instance: instance, starts: make(chan uint64, 16)}
	instance.executions = keyed.NewKeyedRefCount(func(key executionReference) (keyed.Routine, *pluginInstance) {
		_, worker := instance.newExecution(key)
		return func(ctx context.Context) error {
			worker.beginInitialCapabilityRegistration()
			f.starts <- key.args.rev
			err := script[key.args.rev](ctx, worker)
			worker.finishExecution(err)
			return err
		}, worker
	})

	// Run the workers until the test ends.
	instance.executions.SetContext(t.Context(), true)
	t.Cleanup(instance.executions.ClearContext)
	t.Cleanup(func() { instance.clearExecution(nil) })
	return f
}

// requireStarts checks the revs started since the last call, in order.
func (f *memoryLimitFixture) requireStarts(t *testing.T, want ...uint64) {
	// Drain the recorded starts. The attempt that made them has returned.
	t.Helper()
	var got []uint64
	for len(f.starts) != 0 {
		got = append(got, <-f.starts)
	}
	if len(got) != len(want) {
		t.Fatalf("started revs %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("started revs %v, want %v", got, want)
		}
	}
}

// failAtMemoryLimit ends a worker the way the IsoJS host reports its memory limit.
func failAtMemoryLimit(context.Context, *pluginInstance) error {
	return errors.Wrap(plugin_host.NewMemoryLimitError(64<<20, errors.New("Execution exceeded its memory limit.")), "isojs boot")
}

// completeStartup registers a worker that supports prepared replacement.
func completeStartup(t *testing.T, worker *pluginInstance) {
	mux := srpc.NewMux()
	if err := plugin.SRPCRegisterActivation(mux, &candidateActivation{}); err != nil {
		t.Error(err)
	}
	worker.updateRpcClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	worker.finishInitialCapabilityRegistration(true)
}

// TestStartupMemoryLimitStopsRetries checks that a manifest which reaches the
// memory limit during startup is rejected, reported and never started again.
func TestStartupMemoryLimitStopsRetries(t *testing.T) {
	// Fail the only candidate at the memory limit. A nil result ends the retries.
	f := newMemoryLimitFixture(t, map[uint64]func(context.Context, *pluginInstance) error{1: failAtMemoryLimit})
	args := newStartupCandidate(t, 1)
	if err := f.instance.execSelectedPlugin(t.Context(), args); err != nil {
		t.Fatalf("selection returned retryable error: %v", err)
	}
	f.requireStarts(t, 1)
	if !f.instance.incompatibleManifest(args.manifestSnapshot.GetManifestRef()) {
		t.Fatal("the memory limit during startup did not reject the manifest")
	}

	// Run the selection again, as a restarted routine does.
	if err := f.instance.execSelectedPlugin(t.Context(), args); err != nil {
		t.Fatalf("second selection = %v", err)
	}
	f.requireStarts(t)

	// Report the failure and its cause to whoever waits for the plugin.
	state := f.instance.pluginLoadStateCtr.GetValue()
	if state.GetInitialCapabilityRegistrationState() != plugin.InitialCapabilityRegistrationFailed {
		t.Fatal("the rejected startup remained pending")
	}
	if err := state.GetStartupError(); err == nil || !strings.Contains(err.Error(), "memory limit of 64 MiB") {
		t.Fatalf("startup diagnostic = %v", err)
	}
}

// TestStartupMemoryLimitRetriesOnlyFallback checks that the retry after a
// fallback's ordinary failure leaves the rejected manifest alone.
func TestStartupMemoryLimitRetriesOnlyFallback(t *testing.T) {
	// Reject the newer manifest, then fail its fallback for another reason.
	f := newMemoryLimitFixture(t, map[uint64]func(context.Context, *pluginInstance) error{
		2: failAtMemoryLimit,
		1: func(context.Context, *pluginInstance) error { return errors.New("connection refused") },
	})
	newer, older := newStartupCandidate(t, 2), newStartupCandidate(t, 1)
	newer.fallbacks = []*executePluginArgs{older}
	if err := f.instance.execSelectedPlugin(t.Context(), newer); err == nil {
		t.Fatal("the fallback's failure ended the retries")
	}
	f.requireStarts(t, 2, 1)

	// Retry the same selection.
	if err := f.instance.execSelectedPlugin(t.Context(), newer); err == nil {
		t.Fatal("the fallback's second failure ended the retries")
	}
	f.requireStarts(t, 1)
	if f.instance.incompatibleManifest(older.manifestSnapshot.GetManifestRef()) {
		t.Fatal("an ordinary startup failure rejected the fallback")
	}
}

// TestMemoryLimitAfterStartupRetries checks that a plugin which completed
// startup and then reached the memory limit keeps its manifest and starts again.
func TestMemoryLimitAfterStartupRetries(t *testing.T) {
	// End each worker at the memory limit once the binding shows it running.
	var instance *pluginInstance
	f := newMemoryLimitFixture(t, map[uint64]func(context.Context, *pluginInstance) error{
		1: func(ctx context.Context, worker *pluginInstance) error {
			completeStartup(t, worker)
			if _, err := instance.runningPluginCtr.WaitValue(ctx, nil); err != nil {
				return err
			}
			return failAtMemoryLimit(ctx, worker)
		},
	})
	instance = f.instance

	// Require a retryable error and a new start on each attempt.
	args := newStartupCandidate(t, 1)
	for range 2 {
		if err := instance.execSelectedPlugin(t.Context(), args); err == nil {
			t.Fatal("the memory limit after startup ended the retries")
		}
		f.requireStarts(t, 1)
		if instance.incompatibleManifest(args.manifestSnapshot.GetManifestRef()) {
			t.Fatal("the memory limit after startup rejected the manifest")
		}
	}
}

// TestMemoryLimitBeforeStartupObserved checks a worker that completes startup
// and dies before waitStartup looks. Its failed state must not read as a
// failure during startup, while a worker that never completed startup does.
func TestMemoryLimitBeforeStartupObserved(t *testing.T) {
	for _, tc := range []struct {
		name      string
		completed bool
	}{
		{"completed startup", true},
		{"still starting", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Finish the worker before anything waits for its startup.
			f := newMemoryLimitFixture(t, nil)
			_, worker := f.instance.newExecution(executionReference{args: newStartupCandidate(t, 1)})
			worker.beginInitialCapabilityRegistration()
			if tc.completed {
				completeStartup(t, worker)
			}
			worker.finishExecution(failAtMemoryLimit(t.Context(), worker))

			// Reject the manifest only for the worker that was still starting.
			_, err := waitStartup(t.Context(), worker)
			var limitErr *plugin_host.MemoryLimitError
			if !errors.As(err, &limitErr) {
				t.Fatalf("startup wait = %v, want the memory limit", err)
			}
			if rejects := startupRejectsManifest(err); rejects == tc.completed {
				t.Fatalf("rejects manifest = %t for %v", rejects, err)
			}
		})
	}
}

// TestRejectedReplacementKeepsSupervision checks that the attempt which rejected
// a replacement goes on supervising the running plugin: the plugin's exit is
// retried, and the retry does not start the rejected replacement.
func TestRejectedReplacementKeepsSupervision(t *testing.T) {
	// Run rev 1 until told to exit, and fail rev 2 at the memory limit.
	exit := make(chan struct{})
	f := newMemoryLimitFixture(t, map[uint64]func(context.Context, *pluginInstance) error{
		2: failAtMemoryLimit,
		1: func(ctx context.Context, worker *pluginInstance) error {
			completeStartup(t, worker)
			select {
			case <-exit:
				return errors.New("connection write timeout")
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})

	// Admit rev 1, then end its selection attempt as a new selection does.
	older, newer := newStartupCandidate(t, 1), newStartupCandidate(t, 2)
	olderCtx, stopOlder := context.WithCancel(t.Context())
	olderDone := make(chan error, 1)
	go func() { olderDone <- f.instance.execSelectedPlugin(olderCtx, older) }()
	running, err := f.instance.runningPluginCtr.WaitValue(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	stopOlder()
	<-olderDone

	// Reject rev 2 beside the running rev 1, whichever attempt supervises it.
	newerDone := make(chan error, 1)
	go func() { newerDone <- f.instance.execSelectedPlugin(t.Context(), newer) }()
	for _, want := range []uint64{1, 2} {
		if got := <-f.starts; got != want {
			t.Fatalf("started rev %d, want %d", got, want)
		}
	}

	// Require the attempt to outlast the rejection and return rev 1's exit.
	if f.instance.runningPluginCtr.GetValue() != running {
		t.Fatal("the rejected replacement disturbed the running plugin")
	}
	close(exit)
	if err := <-newerDone; err == nil {
		t.Fatal("the running plugin's exit ended the retries")
	}
	if !f.instance.incompatibleManifest(newer.manifestSnapshot.GetManifestRef()) {
		t.Fatal("the memory limit during startup did not reject the replacement")
	}

	// Retry, which finds only the rejected replacement and starts nothing.
	if err := f.instance.execSelectedPlugin(t.Context(), newer); err != nil {
		t.Fatalf("retry = %v", err)
	}
	f.requireStarts(t)

	// Report the load as failed, since nothing will start it.
	if got := f.instance.pluginLoadStateCtr.GetValue().GetInitialCapabilityRegistrationState(); got != plugin.InitialCapabilityRegistrationFailed {
		t.Fatalf("registration state after the retry = %v, want failed", got)
	}
}
