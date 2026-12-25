//go:build linux

package s4wave_sandbox_reconciler

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/inproc"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

const (
	// commandSpaceID is the Space of the command tests.
	commandSpaceID = "01ma72avpxsrv258dne8q9nbqb"
	// commandSandboxKey is the sandbox of the command tests.
	commandSandboxKey = "sandbox/jobs"
	// commandDeviceKey is the Device hosting it.
	commandDeviceKey = "device/host"
)

// commandRuntime is a fake backend whose guest is a real GuestBridge server.
type commandRuntime struct {
	*fakeSandboxRuntime
	// socket is the guest's Unix socket.
	socket string

	// mtx guards the fields below.
	mtx sync.Mutex
	// client is the last guest connection.
	client *guestbridge_host.Client
	// sawMarker records whether the /work mount had the file "marker" at the
	// last command attach.
	sawMarker bool
}

// Capabilities adds cache mounts to the fake backend.
func (r *commandRuntime) Capabilities(ctx context.Context) (*forge_sandbox.BackendCapabilities, error) {
	caps, err := r.fakeSandboxRuntime.Capabilities(ctx)
	caps.SupportsCacheMounts = true
	return caps, err
}

// Attach connects to the guest's commands, dialing again after a lost
// connection.
func (r *commandRuntime) Attach(ctx context.Context, _ string, att *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	// Serve only commands.
	if att.GetKind() != forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND {
		return nil, forge_sandbox.ErrUnsupportedOperation
	}

	// Record what the guest would read from its mount now.
	r.fakeSandboxRuntime.mtx.Lock()
	cursor := r.lastStart.MountCursors["/work"]
	r.fakeSandboxRuntime.mtx.Unlock()
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		return nil, err
	}
	marker, err := handle.Lookup(ctx, "marker")
	if err == nil {
		marker.Release()
	}

	// Reach the guest.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.sawMarker = err == nil
	if r.client == nil || r.client.Closed() {
		if r.client, err = guestbridge_host.DialUnix(ctx, r.socket); err != nil {
			return nil, err
		}
	}
	commands, err := r.client.OpenCommands(ctx)
	if err != nil {
		return nil, err
	}
	return &forge_sandbox.AttachSession{Kind: att.GetKind(), Commands: commands}, nil
}

// commandMesh is a sandbox host and the network its viewers join.
type commandMesh struct {
	t *testing.T
	// network joins the Session transports.
	network *inproc.Network
	// ws is the Space World every peer reads.
	ws world.WorldState
	// hostBus is the hosting Device's bus.
	hostBus bus.Bus
	// hostKey is the hosting Device's Session key.
	hostKey crypto.PrivKey
	// writers holds the peers the Space lets write.
	writers sync.Map
	// rt is the backend running the sandbox.
	rt *commandRuntime
	// guest is the sandbox's GuestBridge server.
	guest *guest.Server
	// reconciler runs the sandbox on the host.
	reconciler *Reconciler
	// cacheRoot holds the host's cache mounts.
	cacheRoot string
}

// startTransport runs a Session transport for key on b until stop. It admits
// only the Space's writers.
func (m *commandMesh) startTransport(b bus.Bus, key crypto.PrivKey) (stop func()) {
	// Refuse account peers, so Space membership alone decides.
	m.t.Helper()
	st, err := transport.NewSessionTransport(
		logrus.NewEntry(logrus.StandardLogger()), b, key, "", "",
		transport.WithInprocNetwork(m.network),
		transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return errors.New("other account") }),
		transport.WithSpaceWriterAuthorizer(func(_ context.Context, spaceID string, remote peer.ID) error {
			if _, ok := m.writers.Load(remote); !ok || spaceID != commandSpaceID {
				return errors.New("not a Space writer")
			}
			return nil
		}),
	)
	if err != nil {
		m.t.Fatal(err)
	}

	// Run it until stop, which waits for it to end.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = st.Execute(ctx)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	m.t.Cleanup(stop)
	if err := st.AwaitReady(m.t.Context()); err != nil {
		m.t.Fatal(err)
	}
	return stop
}

// newTestKey returns a fresh Session key and its peer ID.
func newTestKey(t *testing.T) (crypto.PrivKey, peer.ID) {
	// Derive the peer ID from a random key.
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, id
}

// addViewer starts a viewer on its own bus and transport and returns a client of
// its SandboxResource, with a function that stops its transport.
func (m *commandMesh) addViewer(writer bool) (s4wave_sandbox.SRPCSandboxResourceServiceClient, func()) {
	// Start the viewer's transport.
	m.t.Helper()
	tb, err := hydra_testbed.NewTestbed(m.t.Context(), logrus.NewEntry(logrus.StandardLogger()), hydra_testbed.WithVerbose(false))
	if err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(tb.Release)
	key, id := newTestKey(m.t)
	if writer {
		m.writers.Store(id, struct{}{})
	}
	stop := m.startTransport(tb.Bus, key)

	// Call the resource over an in-memory RPC pipe, as a client would.
	resource := s4wave_sandbox.NewSandboxResource(tb.Bus, m.ws, id, commandSpaceID, commandSandboxKey)
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux())))
	return s4wave_sandbox.NewSRPCSandboxResourceServiceClient(client), stop
}

// newCommandMesh boots a sandbox with one read-only UnixFS mount and two caches
// on a host Device.
func newCommandMesh(t *testing.T) *commandMesh {
	// Create the World.
	t.Helper()
	ctx, le := t.Context(), logrus.NewEntry(logrus.StandardLogger())
	btb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(btb.Release)
	tb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Create the workdir and repository objects.
	now := time.Now().UTC()
	for _, key := range []string{"fs/work", "repo/app"} {
		if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, "", key, unixfs_world.FSType_FSType_FS_NODE, nil, false, now); err != nil {
			t.Fatal(err)
		}
	}

	// Record the host Device's peer.
	key, hostID := newTestKey(t)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, commandDeviceKey, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(&s4wave_device.Device{Label: "host", PeerId: hostID.String()}, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Serve the guest on a Unix socket short enough for the platform's limit.
	dir, err := os.MkdirTemp("/tmp", "sw-cmd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	rt := &commandRuntime{fakeSandboxRuntime: &fakeSandboxRuntime{}, socket: filepath.Join(dir, "gb.sock")}
	ln, err := (&guestbridge.Address{Kind: guestbridge.TransportUnix, SocketPath: rt.socket}).Listen()
	if err != nil {
		t.Fatal(err)
	}
	srv := guest.NewServer(nil, nil)
	guestCtx, stopGuest := context.WithCancel(context.Background())
	guestDone := make(chan struct{})
	go func() {
		defer close(guestDone)
		_ = srv.ServeListener(guestCtx, ln)
	}()
	t.Cleanup(func() {
		stopGuest()
		<-guestDone
		if err := srv.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})

	// Run the host's reconciler for the Space.
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	m := &commandMesh{
		t: t, network: inproc.NewNetwork(), ws: tb.WorldState, hostBus: btb.Bus, hostKey: key,
		rt: rt, guest: srv, cacheRoot: filepath.Join(dir, "cache"),
	}
	m.reconciler = New(le, btb.Bus, tb.Engine, tb.WorldState, hostID, "forge/worker/1", commandDeviceKey, reg, nil)
	m.reconciler.SetSpaceID(commandSpaceID)
	m.reconciler.Mounts().SetCacheRoot(m.cacheRoot)
	t.Cleanup(func() { m.reconciler.Close(context.Background()) })
	return m
}

// boot creates the sandbox and boots it on the host.
func (m *commandMesh) boot() {
	// Mount the workdir read-only and two caches of the repository.
	m.t.Helper()
	cache := func(target string, dir *forge_sandbox.CacheMount) *forge_sandbox.Mount {
		dir.RepoObjectKey = "repo/app"
		return &forge_sandbox.Mount{Kind: forge_sandbox.MountKind_MOUNT_KIND_CACHE, Target: target, Cache: dir}
	}
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/work", Target: "/work", ReadOnly: true},
			cache("/cache/go", &forge_sandbox.CacheMount{Directory: &forge_sandbox.CacheMount_Volume{
				Volume: &forge_sandbox.CacheVolume{Name: "go-build"},
			}}),
			cache("/work/node_modules", &forge_sandbox.CacheMount{Directory: &forge_sandbox.CacheMount_Ignored{
				Ignored: &forge_sandbox.IgnoredDir{WorkdirObjectKey: "fs/work"},
			}}),
		},
	}
	m.apply(s4wave_sandbox.NewCreateSandboxOp(commandSandboxKey, "jobs", spec, "", time.Now().UTC()))
	m.setState(s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING)
}

// apply applies one World op.
func (m *commandMesh) apply(op world.Operation) {
	m.t.Helper()
	if _, _, err := m.ws.ApplyWorldOp(m.t.Context(), op, ""); err != nil {
		m.t.Fatal(err)
	}
}

// setState requests a sandbox state and reconciles it.
func (m *commandMesh) setState(state s4wave_sandbox.SandboxLifecycleState) {
	m.t.Helper()
	m.apply(s4wave_sandbox.NewSetSandboxStateOp(commandSandboxKey, state, "", false, time.Now().UTC()))
	if _, err := m.reconciler.ReconcilePass(m.t.Context()); err != nil {
		m.t.Fatal(err)
	}
}

// shellRequest returns an interactive shell command.
func shellRequest(id, script string, minRevision uint64) *sandbox_command.StartCommandRequest {
	return &sandbox_command.StartCommandRequest{
		CommandId:        id,
		Argv:             []string{"/bin/sh", "-c", script},
		Interactive:      true,
		MinWorldRevision: minRevision,
	}
}

// readCommand reads a command's output from offset until the output read so far
// contains until, or to the exit when until is empty.
func readCommand(
	t *testing.T,
	client s4wave_sandbox.SRPCSandboxResourceServiceClient,
	id string,
	offset uint64,
	until string,
) (string, *sandbox_command.CommandExited) {
	// Bound the wait so a lost event fails the test.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	events, err := client.AwaitCommand(ctx, &sandbox_command.AwaitCommandRequest{CommandId: id, OutputOffset: offset})
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()

	// Collect output until the wanted text or the exit.
	var out strings.Builder
	for {
		event, err := events.Recv()
		if err != nil {
			t.Fatalf("read %s after %q: %v", id, out.String(), err)
		}
		if event.GetExited() != nil {
			return out.String(), event.GetExited()
		}
		out.Write(event.GetOutput().GetData())
		if until != "" && strings.Contains(out.String(), until) {
			return out.String(), nil
		}
	}
}

// TestRemoteCommandSurvivesDisconnects runs a command in a sandbox from another
// peer and loses, in turn, the viewer's stream and transport, the Device's guest
// connection and the Device's transport. Each reconnect replays the output, and
// the command ends with its exact exit code.
func TestRemoteCommandSurvivesDisconnects(t *testing.T) {
	// Boot the sandbox and refuse a peer that may not write to the Space.
	ctx := t.Context()
	m := newCommandMesh(t)
	stopHost := m.startTransport(m.hostBus, m.hostKey)
	m.boot()
	outsider, _ := m.addViewer(false)
	outsiderCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := outsider.StartCommand(outsiderCtx, shellRequest("job", "exit 0", 0)); err == nil {
		t.Fatal("a peer outside the Space started a command")
	}

	// Start a command, read its first output, and drop the viewer's stream and
	// then its whole transport. Cancel signals the script's sleep too, and a
	// shell may report that on stderr, so the script discards stderr.
	const script = "exec 2>/dev/null; trap 'echo stopping; exit 42' TERM; echo ready; read line; echo got $line; while :; do sleep 0.05; done"
	first, stopFirst := m.addViewer(true)
	if _, err := first.StartCommand(ctx, shellRequest("job", script, 0)); err != nil {
		t.Fatal(err)
	}
	readCommand(t, first, "job", 0, "ready\n")
	stopFirst()

	// Drop the Device's connection into the sandbox too.
	m.rt.mtx.Lock()
	_ = m.rt.client.Close()
	m.rt.mtx.Unlock()

	// Reconnect as another viewer: the output replays and input arrives once.
	second, _ := m.addViewer(true)
	readCommand(t, second, "job", 0, "ready\n")
	for range 2 {
		resp, err := second.WriteCommandStdin(ctx, &sandbox_command.WriteCommandStdinRequest{CommandId: "job", Data: []byte("input\n")})
		if err != nil || resp.GetStdinBytes() != uint64(len("input\n")) {
			t.Fatalf("WriteCommandStdin = %v, %v", resp, err)
		}
	}
	readCommand(t, second, "job", uint64(len("ready\n")), "got input\n")

	// Restart the Device's Session transport and reach the command again.
	stopHost()
	m.startTransport(m.hostBus, m.hostKey)
	third, _ := m.addViewer(true)
	var list *sandbox_command.ListCommandsResponse
	deadline := time.Now().Add(20 * time.Second)
	for {
		callCtx, cancelCall := context.WithTimeout(ctx, 5*time.Second)
		var err error
		list, err = third.ListCommands(callCtx, &sandbox_command.ListCommandsRequest{})
		cancelCall()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("commands unreachable after the Device's transport restarted: %v", err)
		}
	}
	if len(list.GetCommands()) != 1 || list.GetCommands()[0].GetRunning() == nil {
		t.Fatalf("commands after the restart: %v", list)
	}

	// Cancel it and read everything from the start.
	if _, err := third.CancelCommand(ctx, &sandbox_command.CancelCommandRequest{CommandId: "job"}); err != nil {
		t.Fatal(err)
	}
	out, exited := readCommand(t, third, "job", 0, "")
	if out != "ready\ngot input\nstopping\n" || exited.GetExitCode() != 42 || !exited.GetCanceled() {
		t.Fatalf("output %q, exit %v", out, exited)
	}
}

// TestRemoteCommandWaitsForWorldRevision checks that a command starts only after
// the sandbox's mount serves the requested World revision, and never when its
// call ends first.
func TestRemoteCommandWaitsForWorldRevision(t *testing.T) {
	// Read the current revision.
	ctx := t.Context()
	m := newCommandMesh(t)
	m.startTransport(m.hostBus, m.hostKey)
	m.boot()
	viewer, _ := m.addViewer(true)
	seqno, err := m.ws.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Abandon one start and leave another waiting for the next revision.
	abandonedCtx, abandon := context.WithTimeout(ctx, 500*time.Millisecond)
	defer abandon()
	if _, err := viewer.StartCommand(abandonedCtx, shellRequest("abandoned", "exit 0", seqno+1)); err == nil {
		t.Fatal("a command started before its World revision")
	}
	started := make(chan error, 1)
	go func() {
		_, err := viewer.StartCommand(ctx, shellRequest("fenced", "exit 6", seqno+1))
		started <- err
	}()
	select {
	case err := <-started:
		t.Fatalf("start returned before its World revision: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	list, err := viewer.ListCommands(ctx, &sandbox_command.ListCommandsRequest{})
	if err != nil || len(list.GetCommands()) != 0 {
		t.Fatalf("commands before the World revision: %v, %v", list, err)
	}

	// Write the file, which is the awaited revision.
	obj, _, err := m.ws.GetObject(ctx, "fs/work")
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	if _, _, err := unixfs_world.FsMknod(
		ctx, obj, "", unixfs_world.FSType_FSType_FS_NODE, [][]string{{"marker"}},
		unixfs.NewFSCursorNodeType_File(), 0o644, time.Now().UTC(),
	); err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}

	// The mount had the file when the start reached the guest.
	m.rt.mtx.Lock()
	sawMarker := m.rt.sawMarker
	m.rt.mtx.Unlock()
	if !sawMarker {
		t.Fatal("the command started before the mount served its World revision")
	}

	// Only the fenced command ran, with its own exit code.
	if _, exited := readCommand(t, viewer, "fenced", 0, ""); exited.GetExitCode() != 6 {
		t.Fatalf("exit %v, want code 6", exited)
	}
	list, err = viewer.ListCommands(ctx, &sandbox_command.ListCommandsRequest{})
	if err != nil || len(list.GetCommands()) != 1 {
		t.Fatalf("commands after the World revision: %v, %v", list, err)
	}
}

// TestRemoteCommandOrphansEndWithSandbox checks that a sandbox's shutdown ends a
// command's background processes and that a stopped sandbox refuses calls.
func TestRemoteCommandOrphansEndWithSandbox(t *testing.T) {
	// Start a command that leaves a process behind and ignores SIGTERM.
	ctx := t.Context()
	m := newCommandMesh(t)
	m.startTransport(m.hostBus, m.hostKey)
	m.boot()
	viewer, _ := m.addViewer(true)
	if _, err := viewer.StartCommand(ctx, shellRequest("job", "trap '' TERM; sleep 600 & echo $!; wait", 0)); err != nil {
		t.Fatal(err)
	}
	out, _ := readCommand(t, viewer, "job", 0, "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatal(err)
	}

	// Shut the guest down.
	closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := m.guest.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for unix.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("background process %d survived the shutdown", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, exited := readCommand(t, viewer, "job", 0, ""); exited.GetExitCode() != 128+9 {
		t.Fatalf("exit %v, want code 137", exited)
	}

	// Stop the sandbox. The first pass stops the run, and the second, which Run
	// makes on its own, records it.
	m.setState(s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT)
	if _, err := m.reconciler.ReconcilePass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.ListCommands(ctx, &sandbox_command.ListCommandsRequest{}); err == nil {
		t.Fatal("a stopped sandbox listed commands")
	}
}

// TestCacheMountsStayInCacheRoot checks where the Worker keeps caches, that
// different owners never share one, and that a Worker without a Space or a cache
// root refuses the sandbox.
func TestCacheMountsStayInCacheRoot(t *testing.T) {
	// Boot without a transport and read the resolved directories.
	m := newCommandMesh(t)
	m.boot()
	m.rt.fakeSandboxRuntime.mtx.Lock()
	start := m.rt.lastStart
	m.rt.fakeSandboxRuntime.mtx.Unlock()
	if len(start.CacheDirs) != 2 {
		t.Fatalf("cache directories: %v", start.CacheDirs)
	}
	seen := make(map[string]bool)
	for target, dir := range start.CacheDirs {
		rel, err := filepath.Rel(m.cacheRoot, dir)
		if err != nil || !filepath.IsLocal(rel) || strings.Count(rel, "/") != 2 || seen[dir] {
			t.Errorf("cache of %s is at %s, %v", target, dir, err)
		}
		seen[dir] = true
		if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Errorf("cache directory %s: %v, %v", dir, info, err)
		}
	}

	// The same spec resolves to the same directories, and to others in another
	// Space.
	resolve := func() (map[string]string, error) {
		return m.reconciler.Mounts().resolveCacheDirs(t.Context(), start.Spec)
	}
	again, err := resolve()
	if err != nil || again["/cache/go"] != start.CacheDirs["/cache/go"] {
		t.Fatalf("resolved again: %v, %v", again, err)
	}
	m.reconciler.SetSpaceID("01ma72avpxsrv258dne8q9other")
	other, err := resolve()
	if err != nil || seen[other["/cache/go"]] || seen[other["/work/node_modules"]] {
		t.Fatalf("resolved in another Space: %v, %v", other, err)
	}

	// Refuse a volume name that is a path, and create nothing for it.
	volume := start.Spec.GetMounts()[1].GetCache().GetVolume()
	for _, name := range []string{"", "..", "x/../../../../escape", "/escape", "Go"} {
		volume.Name = name
		if dirs, err := resolve(); err == nil {
			t.Errorf("volume %q resolved to %v", name, dirs)
		}
	}
	if found, err := filepath.Glob(filepath.Join(filepath.Dir(m.cacheRoot), "escape*")); err != nil || len(found) != 0 {
		t.Errorf("created %v outside the cache root, %v", found, err)
	}
	volume.Name = "go-build"

	// Refuse an unknown repository, no Space and no cache root.
	repo := start.Spec.GetMounts()[1].GetCache()
	repo.RepoObjectKey = "../../etc"
	if _, err := resolve(); err == nil {
		t.Error("resolved a cache of a missing repository")
	}
	repo.RepoObjectKey = "repo/app"
	m.reconciler.SetSpaceID("")
	if _, err := resolve(); err == nil {
		t.Error("resolved a cache outside a Space")
	}
	m.reconciler.SetSpaceID(commandSpaceID)
	m.reconciler.Mounts().SetCacheRoot("")
	if _, err := resolve(); err == nil {
		t.Error("resolved a cache without a cache root")
	}
}

// _ is a type assertion.
var _ forge_sandbox.SandboxRuntime = (*commandRuntime)(nil)
