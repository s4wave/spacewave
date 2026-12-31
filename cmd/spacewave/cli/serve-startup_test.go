//go:build !js

package spacewave_cli

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/pipesock"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	plugin_host_default "github.com/s4wave/spacewave/bldr/plugin/host/default"
	plugin_host_scheduler "github.com/s4wave/spacewave/bldr/plugin/host/scheduler"
	"github.com/s4wave/spacewave/core/daemon"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_listener "github.com/s4wave/spacewave/core/resource/listener"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	resource "github.com/s4wave/spacewave/resource"
	resource_server "github.com/s4wave/spacewave/resource/server"
	resource_state "github.com/s4wave/spacewave/resource/state"
	"github.com/sirupsen/logrus"
)

// errStage is the failure a startup stage is given.
var errStage = errors.New("injected stage failure")

// stageBus fails or cancels the start where serve attaches a controller or adds
// a directive.
type stageBus struct {
	bus.Bus
	// attach runs before each controller or directive of serve, or is nil.
	attach func(name string) error
}

// AddController runs the stage hook before it attaches ctrl.
func (b *stageBus) AddController(ctx context.Context, ctrl controller.Controller, cb func(error)) (func(), error) {
	if err := b.attach(ctrl.GetControllerInfo().GetId()); err != nil {
		return nil, err
	}
	return b.Bus.AddController(ctx, ctrl, cb)
}

// AddDirective runs the stage hook before it adds dir.
func (b *stageBus) AddDirective(ctx context.Context, dir directive.Directive, cb directive.ReferenceHandler) (directive.Instance, directive.Reference, error) {
	// Name the directive by its type and configuration.
	name := dir.GetName()
	if debug, ok := dir.(directive.Debuggable); ok {
		for _, vals := range debug.GetDebugVals() {
			name += " " + strings.Join(vals, " ")
		}
	}
	if err := b.attach(name); err != nil {
		return nil, nil, err
	}
	return b.Bus.AddDirective(ctx, dir, cb)
}

// stageCliBus hands serve the hooked bus of a real CLI bus.
type stageCliBus struct {
	cli_entrypoint.CliBus
	hooked bus.Bus
}

// GetBus returns the hooked bus.
func (c *stageCliBus) GetBus() bus.Bus { return c.hooked }

// serveStage is one point at which a start ends early.
type serveStage struct {
	// name names what the start holds when it ends.
	name string
	// fail names the controller or directive whose attachment fails.
	fail string
	// cancel names the controller before which the start is canceled.
	cancel string
	// flags are extra flags, before and after the serve command.
	global, flags []string
	// prepare changes the state root before the start, and returns the undo.
	prepare func(t *testing.T, statePath string) (undo func())
	// launcherLeaves closes the startup pipe instead of acknowledging.
	launcherLeaves bool
}

// startedServe is the outcome of one run of the serve command.
type startedServe struct {
	// err is the command's result.
	err error
	// running lists the background work still running when the command
	// returned, before the bus and the lease are released.
	running []string
	// leakedFiles lists the descriptors open once the lease was released.
	leakedFiles []string
}

// runServeStage runs the serve command over statePath as the CLI does, then
// releases its bus and with it the lease. onReady runs once the daemon accepts
// clients. It stops the daemon by calling stop.
func runServeStage(t *testing.T, statePath string, stage serveStage, onReady func(stop func())) startedServe {
	// Build the bus only when serve asks for it, under the lease.
	t.Helper()
	filesBefore := openFiles()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var cliBus *cli_entrypoint.CliBusImpl
	getBus := func() cli_entrypoint.CliBus {
		var err error
		cliBus, err = buildServeStageBus(ctx, statePath)
		if err != nil {
			t.Log(err)
			return nil
		}
		return &stageCliBus{CliBus: cliBus, hooked: &stageBus{Bus: cliBus.GetBus(), attach: func(name string) error {
			switch {
			case stage.fail != "" && strings.Contains(name, stage.fail):
				return errStage
			case stage.cancel != "" && strings.Contains(name, stage.cancel):
				cancel()
			}
			return nil
		}}}
	}

	// Watch for readiness beside the command.
	listenerStatus := resource_listener.NewStatusBroker()
	watched := make(chan struct{})
	commandDone := make(chan struct{})
	go func() {
		defer close(watched)
		for onReady != nil {
			// The socket is bound before the daemon serves it, so ask it.
			conn, err := net.Dial("unix", filepath.Join(statePath, socketName))
			if err == nil {
				client, err := daemon.NewClient(ctx, conn)
				if err == nil {
					client.Close()
					onReady(cancel)
					return
				}
			}
			select {
			case <-commandDone:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()

	// Run the command as the CLI does.
	app := cli.NewApp()
	app.ExitErrHandler = func(*cli.Context, error) {}
	app.Flags = []cli.Flag{statePathFlag(nil), socketPathFlag()}
	app.Commands = []*cli.Command{newServeCommand(getBus, listenerStatus, NewCollectorFrees(), NewFormatUpgrade(nil), NewVolumeCache(), &device_policy.PolicyStore{})}
	args := slices.Concat([]string{"spacewave", "--state-path", statePath}, stage.global, []string{"serve"}, stage.flags)
	res := startedServe{err: app.RunContext(ctx, args)}
	res.running = backgroundWork()

	// Release the bus, which releases the lease last.
	if cliBus != nil {
		cliBus.Release()
	}
	res.leakedFiles = openFiles()
	for _, name := range filesBefore {
		if i := slices.Index(res.leakedFiles, name); i >= 0 {
			res.leakedFiles = slices.Delete(res.leakedFiles, i, i+1)
		}
	}
	close(commandDone)
	<-watched
	return res
}

// buildServeStageBus builds a real CLI bus with a small Resource service.
func buildServeStageBus(ctx context.Context, statePath string) (*cli_entrypoint.CliBusImpl, error) {
	// Open the state volume and the World.
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	le := logrus.NewEntry(logger)
	cliBus, err := cli_entrypoint.BuildCliBus(ctx, le, "spacewave", statePath, nil)
	if err != nil {
		return nil, err
	}

	// Register the plugin hosts serve starts.
	for _, factory := range plugin_host_default.PluginHostControllerFactories {
		cliBus.RegisterFactories(func(b bus.Bus) []controller.Factory { return []controller.Factory{factory(b)} })
	}
	cliBus.RegisterFactories(func(b bus.Bus) []controller.Factory {
		return []controller.Factory{plugin_host_scheduler.NewFactory(b)}
	})

	// Serve one stored value as the Resource root.
	atoms := resource_state.NewStateAtomManager(cliBus.GetBus(), "stage-atoms", cliBus.GetVolume().GetID())
	cliBus.AddRelease(atoms.Release)
	store, err := atoms.GetOrCreateStore(ctx, "stage")
	if err != nil {
		cliBus.Release()
		return nil, err
	}
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(resource_state.NewStateAtomResource(store).GetMux(), "").Register(mux); err != nil {
		cliBus.Release()
		return nil, err
	}
	release, err := cliBus.GetBus().AddController(ctx, bifrost_rpc.NewInvokerController(le, cliBus.GetBus(),
		controller.NewInfo("test/resource", controller.MustParseVersion("0.0.1"), ""), mux,
		[]string{resource.SRPCResourceServiceServiceID}), nil)
	if err != nil {
		cliBus.Release()
		return nil, err
	}
	cliBus.AddRelease(release)
	return cliBus, nil
}

// backgroundWork lists the goroutines that still run code serve started: its
// own keepers and watches, the Flowgraph reconcilers and the hold watch.
func backgroundWork() []string {
	// Dump every goroutine.
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}

	// Keep the frames of the work, without the lines naming who started it.
	var running []string
	for stack := range strings.SplitSeq(string(buf), "\n\n") {
		stack, _, _ = strings.Cut(stack, "\ncreated by ")
		if strings.Contains(stack, "testing.") {
			continue
		}
		for _, frame := range []string{
			"cli.startLocalSessionKeeper", "cli.startDeviceUpdateProjection", "cli.watchRevisionUpdates",
			"cli.startWebListenerKeepalive", "cli.startSyncKeepalive", "cli.runFlowgraphReconciler",
			"cli.watchDaemonUpdate", "cli.serveUDPListener", "reclaim.WatchHold",
		} {
			if strings.Contains(stack, frame) {
				running = append(running, frame)
				break
			}
		}
	}
	slices.Sort(running)
	return running
}

// openFiles lists the targets of this process's descriptors. It lists none on a
// system that does not expose them.
func openFiles() []string {
	var names []string
	entries, _ := os.ReadDir("/proc/self/fd")
	for _, entry := range entries {
		if name, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); err == nil {
			names = append(names, name)
		}
	}
	return names
}

// TestServeStartupFailureReleasesEverything ends the start of a daemon at each
// stage, by a failure or a cancellation, and requires that nothing it acquired
// is left and that the next start succeeds at once.
func TestServeStartupFailureReleasesEverything(t *testing.T) {
	// Occupy a port and a directory others can enter.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	loose := shortSocketDir(t)
	if err := os.Chmod(loose, 0o755); err != nil {
		t.Fatal(err)
	}

	// file and dir put something else at a path the start needs.
	file := func(name string) func(*testing.T, string) func() {
		return func(t *testing.T, statePath string) func() {
			path := filepath.Join(statePath, name)
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(path) }
		}
	}
	dir := func(name string) func(*testing.T, string) func() {
		return func(t *testing.T, statePath string) func() {
			path := filepath.Join(statePath, name)
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(path) }
		}
	}

	for _, stage := range []serveStage{
		{name: "lease", prepare: file(device_policy.StateDir)},
		{name: "store", prepare: dir("state.s4wave")},
		{name: "core lookup", fail: "LookupRpcService"},
		{name: "core plugin", fail: "cli/native-core-plugin"},
		{name: "plugin directories", prepare: file("plugin")},
		{name: "second plugin host", fail: "isojs"},
		{name: "plugin scheduler", fail: "scheduler"},
		{name: "hold watch", fail: "cli/native-core-policy-host"},
		{name: "session keeper", fail: "nodetype"},
		{name: "socket bind", global: []string{"--socket-path", filepath.Join(loose, "s.sock")}},
		{name: "bound socket", fail: device_policy.StoreControllerID},
		{name: "launcher gone", launcherLeaves: true},
		{name: "readiness file", prepare: dir(socketName + ".ready")},
		{name: "web bridge", flags: []string{"--web-listen", busy.Addr().String()}},
		{name: "cancel at the core plugin", cancel: "cli/native-core-plugin"},
		{name: "cancel at the hold watch", cancel: "cli/native-core-policy-host"},
		{name: "cancel at the session keeper", cancel: "nodetype"},
		{name: "cancel at the bound socket", cancel: device_policy.StoreControllerID},
	} {
		t.Run(stage.name, func(t *testing.T) {
			// Prepare the stage in a state root of its own.
			statePath := shortSocketDir(t)
			undo := func() {}
			if stage.prepare != nil {
				undo = stage.prepare(t, statePath)
			}
			if stage.launcherLeaves {
				stage.flags = append(stage.flags, "--daemon-startup-pipe-id", "p")
				startLeavingLauncher(t, statePath, "p")
			}
			t.Setenv(desktopDaemonSocketEnvVar, "outer")
			goroutines := runtime.NumGoroutine()

			// The start ends with an error and leaves nothing running or open.
			res := runServeStage(t, statePath, stage, nil)
			if res.err == nil {
				t.Fatal("the start succeeded")
			}
			t.Logf("failed with: %v", res.err)
			if len(res.running) != 0 {
				t.Errorf("still running when serve returned: %v", res.running)
			}
			if len(res.leakedFiles) != 0 {
				t.Errorf("still open when the lease was released: %v", res.leakedFiles)
			}
			if got := os.Getenv(desktopDaemonSocketEnvVar); got != "outer" {
				t.Errorf("%s = %q, want it restored", desktopDaemonSocketEnvVar, got)
			}
			for _, path := range []string{filepath.Join(statePath, socketName), filepath.Join(loose, "s.sock")} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("socket %s is left: %v", path, err)
				}
			}

			// Every goroutine ends, up to the signal watcher of the process.
			deadline := time.Now().Add(10 * time.Second)
			for runtime.NumGoroutine() > goroutines+1 {
				if time.Now().After(deadline) {
					t.Fatalf("%d goroutines, %d before the start", runtime.NumGoroutine(), goroutines)
				}
				time.Sleep(time.Millisecond)
			}

			// The next start reaches its clients and stops cleanly.
			undo()
			var served bool
			res = runServeStage(t, statePath, serveStage{}, func(stop func()) { served = true; stop() })
			if res.err != nil || !served {
				t.Fatalf("next start: served=%v err=%v", served, res.err)
			}
			if len(res.running) != 0 || len(res.leakedFiles) != 0 {
				t.Errorf("left after a stop: running %v, open %v", res.running, res.leakedFiles)
			}
		})
	}
}

// TestServeKeepsLiveDaemon starts a second daemon on the state root of a
// running one, by hand and on demand. Both starts fail and the running daemon
// keeps its socket.
func TestServeKeepsLiveDaemon(t *testing.T) {
	statePath := shortSocketDir(t)
	sockPath := filepath.Join(statePath, socketName)
	res := runServeStage(t, statePath, serveStage{}, func(stop func()) {
		// Start beside the running daemon.
		defer stop()
		before, err := os.Lstat(sockPath)
		if err != nil {
			t.Error(err)
			return
		}
		for _, claim := range []runtimeClaim{claimFree, claimYield} {
			lease, err := prepareDaemonRuntime(t.Context(), nil, statePath, sockPath, claim)
			if lease != nil {
				_ = lease.release()
			}
			if _, ok := errors.AsType[*StatePathLeaseHeldError](err); !ok {
				t.Errorf("second start (claim %d) = %v, want a held lease", claim, err)
			}
		}

		// The running daemon still answers on the same socket.
		after, err := os.Lstat(sockPath)
		if err != nil || !os.SameFile(before, after) {
			t.Errorf("socket of the running daemon changed: %v", err)
		}
		conn, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Errorf("running daemon unreachable: %v", err)
			return
		}
		_ = conn.Close()
	})
	if res.err != nil {
		t.Fatal(res.err)
	}
}

// startLeavingLauncher accepts the daemon on its startup pipe, reads its report
// and leaves without the acknowledgement, as a launcher that was killed does.
func startLeavingLauncher(t *testing.T, statePath, pipeID string) {
	t.Helper()
	lis, err := pipesock.BuildPipeListener(daemon.NewStartupPipeLogger(), statePath, pipeID)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer lis.Close()
		conn, err := lis.Accept()
		if err != nil {
			return
		}
		_, _ = conn.Read(make([]byte, 1))
		_ = conn.Close()
	}()
}

// TestServeRefusedOptionKeepsRunningDaemon refuses options that can never work
// before a takeover asks the running daemon to stop.
func TestServeRefusedOptionKeepsRunningDaemon(t *testing.T) {
	for name, flags := range map[string][]string{
		"web bridge for everyone": {"--web-listen", "0.0.0.0:0"},
		"partial cold packs":      {"--cold-pack-store", "p/local/a/blk/b"},
	} {
		t.Run(name, func(t *testing.T) {
			// Run a daemon that would yield to the takeover.
			statePath := shortSocketDir(t)
			sockPath := filepath.Join(statePath, socketName)
			stopped := false
			startDesktopLikeListenerWithShutdown(t, t.Context(), sockPath, func() { stopped = true })

			// The refused start leaves it running.
			stage := serveStage{flags: append([]string{"--takeover"}, flags...)}
			if res := runServeStage(t, statePath, stage, nil); res.err == nil {
				t.Fatal("serve accepted the option")
			}
			conn, err := net.Dial("unix", sockPath)
			if err != nil {
				t.Fatalf("the running daemon was stopped (asked: %v): %v", stopped, err)
			}
			_ = conn.Close()
		})
	}
}
