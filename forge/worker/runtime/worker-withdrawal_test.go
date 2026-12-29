//go:build unix && !tinygo

package forge_worker_runtime

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	resolver_ctrl "github.com/aperturerobotics/controllerbus/controller/resolver"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	db_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	target_json "github.com/s4wave/spacewave/forge/target/json"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// fakeDockerScript stands in for the Docker CLI. Container creation answers
// with the reserved runtime name as the container ID and links that name to the
// link of its image, which submit points at the Job's gate directory. Wait
// blocks on the gate fifo and prints the first exit status addressed to its
// container or to any container. Stop addresses the status of a stopped
// container, as Docker reports, so a stop that outlives its wait cannot end a
// later container. The script looks its links up beside itself.
const fakeDockerScript = `#!/bin/sh
case "$1" in
create)
	name="$3"
	while [ "$1" != -- ]; do shift; done
	ln -s "$0.image.$2" "$0.$name"
	echo "$name"
	;;
wait)
	gate="$0.$2"
	echo > "$gate/started"
	while read id status < "$gate/gate"; do
		if [ "$id" = "$2" ] || [ "$id" = any ]; then
			echo "$status"
			exit 0
		fi
	done
	;;
stop) for id; do :; done; echo "$id 137" > "$0.$id/gate" ;;
esac
`

// testbedResolverBus keeps a Worker execution from attaching its own factory
// resolver to the Forge testbed bus. The testbed already resolves the Forge
// controller factories, and a second resolver would also load the testbed's
// Hydra controllers again and unload them when the execution exits.
type testbedResolverBus struct {
	bus.Bus
}

// AddController skips the execution's factory resolver.
func (b testbedResolverBus) AddController(ctx context.Context, ctrl controller.Controller, cb func(error)) (func(), error) {
	if _, ok := ctrl.(*resolver_ctrl.Controller); ok {
		return func() {}, nil
	}
	return b.Bus.AddController(ctx, ctrl, cb)
}

// dockerGate controls one fake Docker container from the test.
type dockerGate struct {
	// dir holds the fifos shared with the fake Docker CLI.
	dir string
	// started receives a line when the container begins waiting.
	started *os.File
	// gate sends the container its exit status.
	gate *os.File
}

// newDockerGate creates the fifos of one fake container. The test holds both
// open, so the fake CLI never blocks on a missing peer.
func newDockerGate(t *testing.T) *dockerGate {
	t.Helper()
	g := &dockerGate{dir: t.TempDir()}
	for _, name := range []string{"started", "gate"} {
		path := filepath.Join(g.dir, name)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		if name == "started" {
			g.started = f
		} else {
			g.gate = f
		}
	}
	return g
}

// waitStarted blocks until the container is running its wait. Darwin does not
// poll FIFOs, so a timer bounds the read instead of a read deadline.
func (g *dockerGate) waitStarted(t *testing.T) {
	t.Helper()
	read := make(chan error, 1)
	go func() {
		_, err := g.started.Read(make([]byte, 1))
		read <- err
	}()
	select {
	case err := <-read:
		if err != nil {
			t.Fatalf("container did not start: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("container did not start within 30s")
	}
}

// exit lets the container exit with status 0.
func (g *dockerGate) exit(t *testing.T) {
	t.Helper()
	if _, err := g.gate.WriteString("any 0\n"); err != nil {
		t.Fatal(err)
	}
}

// workerHarness runs the real Forge controllers of one Worker that a Cluster
// places Jobs on.
type workerHarness struct {
	// ctx bounds the test.
	ctx context.Context
	// le is the test logger.
	le *logrus.Entry
	// tb is the Forge testbed whose bus runs the Worker's controllers.
	tb *forge_testbed.Testbed
	// sender submits the Jobs.
	sender peer.ID
	// workerPeerID is the Worker's peer.
	workerPeerID peer.ID
	// workerPeer is the Worker's local peer.
	workerPeer peer.Peer
	// workerKey is the Worker's private key, which signs as the Space owner.
	workerKey crypto.PrivKey
	// script is the Docker CLI the Worker runs.
	script string
	// host is the host access the Worker grants its Jobs.
	host *forge_hostaccess.Policy
	// milliCpu and memoryBytes are the capacity this fixture declares.
	milliCpu    uint64
	memoryBytes uint64
	// cards are the graphics cards this fixture declares.
	cards []*s4wave_device.GraphicsCard
	// backends are the runtime backends this fixture declares.
	backends []string
	// sandboxRegistry holds the host SandboxRuntime adapters when enabled.
	sandboxRegistry *forge_sandbox.Registry
	// sandboxConsent gates sandbox execution against the active declaration.
	sandboxConsent *workerConsentGate
}

// harnessWorkerKey and harnessClusterKey are the harness's Worker and Cluster
// object keys.
const harnessWorkerKey, harnessClusterKey = "worker/1", "cluster/1"

// newWorkerHarness creates the Worker and the Cluster that places Jobs on it.
func newWorkerHarness(t *testing.T) *workerHarness {
	return newWorkerHarnessWithOptions(t, workerHarnessOptions{timeout: time.Minute, memoryBytes: 2 << 30})
}

// workerHarnessOptions selects real runtime and durable storage for external workloads.
type workerHarnessOptions struct {
	timeout time.Duration
	// milliCpu is the declared CPU, 2000 when zero.
	milliCpu    uint64
	memoryBytes uint64
	dockerPath  string
	cards       []*s4wave_device.GraphicsCard
	storage     []db_testbed.Option
	// workerKey is the Worker's peer key, generated when nil.
	workerKey crypto.PrivKey
	// reopen opens a World that already holds the Worker and Cluster, as a
	// restarted host process does, instead of creating them.
	reopen bool
	// backends overrides the declared runtime backends; nil defaults to docker.
	backends []string
	// enableSandbox wires the host sandbox registry, consent gate, and stopper.
	enableSandbox bool
}

// newWorkerHarnessWithOptions keeps storage alive until runtime cleanup has joined.
func newWorkerHarnessWithOptions(t *testing.T, options workerHarnessOptions) *workerHarness {
	// Start a Forge testbed whose bus will run the Worker's controllers.
	t.Helper()
	lifeCtx, cancelLife := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancelLife)
	ctx, cancel := context.WithTimeout(lifeCtx, options.timeout)
	t.Cleanup(cancel)
	tb, err := forge_testbed.WithTestbedOptions(lifeCtx, options.storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Resolve the Forge world operations the Jobs submit.
	sender := tb.Volume.GetPeerID()
	releaseOps, err := tb.Bus.AddController(ctx, world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOps)

	// Create the Worker's peer and serve it with its key, as its running
	// Session does, so a Step can ask it to sign.
	workerKey := options.workerKey
	if workerKey == nil {
		workerKey, _, err = crypto.GenerateEd25519Key(nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	workerPeer, err := peer.NewPeer(workerKey)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePeer)

	// Create the Worker and the Cluster that places Jobs on it, unless the
	// reopened World already holds them.
	if !options.reopen {
		keypair, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, harnessWorkerKey, "test-worker", []*identity.Keypair{keypair}, sender); err != nil {
			t.Fatal(err)
		}
		if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, harnessClusterKey, "test-cluster", workerPeer.GetPeerID(), sender); err != nil {
			t.Fatal(err)
		}
		if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, harnessClusterKey, harnessWorkerKey, sender); err != nil {
			t.Fatal(err)
		}
	}

	// Install the fake Docker CLI.
	script := options.dockerPath
	if script == "" {
		script = filepath.Join(t.TempDir(), "docker")
		if err := os.WriteFile(script, []byte(fakeDockerScript), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Run the fixture's Docker CLI and grant Jobs no other host access.
	host := &forge_hostaccess.Policy{DockerPath: script, DockerEnv: forge_hostaccess.FromEnv().GetDockerEnv()}

	// Build the host sandbox registry and consent gate when sandbox execution is enabled.
	backends := options.backends
	if backends == nil {
		backends = []string{"docker"}
	} else {
		backends = slices.Clone(backends)
	}
	var (
		sandboxRegistry *forge_sandbox.Registry
		sandboxConsent  *workerConsentGate
	)
	if options.enableSandbox {
		sandboxConsent = &workerConsentGate{host: host}
		sandboxRegistry, err = newHostSandboxRegistry(ctx, tb.Engine, sandboxConsent, host)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Assemble the Worker harness with its declared capacity and backends.
	return &workerHarness{
		ctx:             ctx,
		le:              logrus.NewEntry(logrus.New()),
		tb:              tb,
		sender:          sender,
		workerPeerID:    workerPeer.GetPeerID(),
		workerPeer:      workerPeer,
		workerKey:       workerKey,
		script:          script,
		host:            host,
		milliCpu:        cmp.Or(options.milliCpu, 2000),
		memoryBytes:     options.memoryBytes,
		cards:           options.cards,
		backends:        backends,
		sandboxRegistry: sandboxRegistry,
		sandboxConsent:  sandboxConsent,
	}
}

// declaration returns the Worker declaration the Device publishes.
func (h *workerHarness) declaration() *s4wave_device.ForgeWorkerDeclaration {
	return &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: harnessWorkerKey, MilliCpu: h.milliCpu, MemoryBytes: h.memoryBytes, Backends: slices.Clone(h.backends), Cards: h.cards,
	}
}

// newAdmission constructs the admission of one Worker execution lifetime.
func (h *workerHarness) newAdmission(claimID string) *WorkerAdmission {
	// Combine the sandbox stopper with Docker's stopper when sandboxes are enabled.
	var stopper forge_runtime.RuntimeStopper = forge_lib_docker.NewStopper(forge_lib_docker.NewExecDockerRunner(), h.host)
	if h.sandboxRegistry != nil {
		stopper = forge_lib_sandbox.NewStopper(h.sandboxRegistry, stopper)
	}

	// Construct the WorkerAdmission and bind local sandbox consent immediately.
	admission := NewWorkerAdmission(h.tb.Engine, harnessWorkerKey, h.workerPeerID, claimID, stopper)
	if h.sandboxConsent != nil {
		h.sandboxConsent.bind(admission)
	}
	return admission
}

// startWorker runs one Worker execution that receives declaration updates.
// The returned function ends the execution cleanly and returns its error.
func (h *workerHarness) startWorker(admission *WorkerAdmission, updates <-chan *s4wave_device.ForgeWorkerDeclaration) func() error {
	return h.startWorkerStream(admission, &changingWorkerDeclarationStream{updates: updates, initialDeclaration: h.declaration()})
}

// startWorkerStream runs one Worker execution that follows stream. The returned
// function ends the execution cleanly and returns its error.
func (h *workerHarness) startWorkerStream(admission *WorkerAdmission, stream *changingWorkerDeclarationStream) func() error {
	// Build the Worker resource around the test declaration stream.
	executeCtx, cancelExecute := context.WithCancel(h.ctx)
	stream.ctx = executeCtx
	resource := &forgeWorkerResource{
		host:      h.host,
		objectKey: harnessWorkerKey, b: testbedResolverBus{Bus: h.tb.Bus}, le: h.le, peerID: h.workerPeerID, workerPeer: h.workerPeer, engineID: h.tb.EngineID,
		admission:            admission,
		sandboxRegistry:      h.sandboxRegistry,
		sandboxConsent:       h.sandboxConsent,
		openDeclarationWatch: func(context.Context, bus.Bus) (workerDeclarationStream, error) { return stream, nil },
	}

	// Run the execution until the returned function cancels it.
	executeDone := make(chan error, 1)
	go func() { executeDone <- resource.Execute(nil, &forgeWorkerExecuteStream{ctx: executeCtx}) }()
	return func() error {
		cancelExecute()
		return <-executeDone
	}
}

// submit creates a Job whose Task runs one fake Docker container and places
// it on the Worker.
func (h *workerHarness) submit(t *testing.T, jobKey string, gate *dockerGate) {
	t.Helper()

	// Link an image name to the gate directory for the fake Docker CLI.
	hash := sha256.Sum256([]byte(gate.dir))
	image := "gate-" + hex.EncodeToString(hash[:8])
	if err := os.Symlink(gate.dir, h.script+".image."+image); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}

	// Run the Job's container from that image.
	h.submitDocker(t, jobKey, `
      image: `+image+`
      milliCpu: 500
      memoryBytes: 1048576`)
}

// submitDocker creates a Job whose Task runs one container with the given
// YAML Docker Config fields, indented under config, and places it on the
// Worker.
func (h *workerHarness) submitDocker(t *testing.T, jobKey string, config string) {
	// Resolve the Target whose Execution runs the container.
	t.Helper()
	target, err := target_json.ResolveYAML(h.ctx, h.tb.Bus, []byte(`
exec:
  controller:
    id: forge/lib/docker
    config:`+config+`
`))
	if err != nil {
		t.Fatal(err)
	}

	// Create the Job with its Task in one transaction.
	tx, err := h.tb.Engine.NewTransaction(h.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	object, _, err := forge_job.CreateJobWithTasks(h.ctx, tx, h.sender, jobKey, map[string]*forge_target.Target{"docker": target}, "", nil, timestamp.Now())
	world.ReleaseObjectState(object)
	if err == nil {
		err = tx.Commit(h.ctx)
	}
	if err != nil {
		tx.Discard()
		t.Fatal(err)
	}

	// Place the Job on the Cluster, and so on the Worker.
	if _, _, err := forge_cluster.AssignJobToCluster(h.ctx, h.tb.WorldState, harnessClusterKey, jobKey, h.sender); err != nil {
		t.Fatal(err)
	}
}

// waitJobFailure waits for a Job to complete and returns its failure message.
func (h *workerHarness) waitJobFailure(t *testing.T, jobKey string) string {
	t.Helper()
	result, err := forge_job.WaitJobComplete(h.ctx, h.le, h.tb.WorldState, jobKey)
	if err != nil {
		t.Fatal(err)
	}
	return result.GetResult().GetFailError()
}

// TestForgeWorkerWithdrawalDrainsAndHoldsNewJobs runs the real Forge
// controllers on a Worker whose Device declaration is withdrawn and restored. A
// Job running at withdrawal and a Job submitted afterward both wait, and run to
// success once the declaration returns.
func TestForgeWorkerWithdrawalDrainsAndHoldsNewJobs(t *testing.T) {
	// Run the Worker with a declaration the test can withdraw.
	h := newWorkerHarness(t)
	admission := h.newAdmission("claim-1")
	h.tb.StaticResolver.AddFactory(forge_lib_docker.NewWorkerFactory(h.tb.Bus, admission, h.host))
	updates := make(chan *s4wave_device.ForgeWorkerDeclaration, 1)
	stopWorker := h.startWorker(admission, updates)
	defer func() {
		if err := stopWorker(); !stderrors.Is(err, context.Canceled) {
			t.Errorf("Worker execution ended with %v", err)
		}
	}()

	// Submit a Job and wait until its container is running.
	running, held := newDockerGate(t), newDockerGate(t)
	h.submit(t, "job/running", running)
	running.waitStarted(t)

	// Withdraw the declaration. Stopping controllers BEFORE withdrawing
	// runtimes keeps the running Job unsettled instead of marking it failed.
	updates <- nil
	h.submit(t, "job/held", held)
	h.requireUnsettled(t, "job/running", "job/held")

	// Restoring the declaration runs both Jobs to success.
	updates <- h.declaration()
	h.finish(t, "job/running", running)
	h.finish(t, "job/held", held)
}

// requireUnsettled requires that no Job of jobKeys completes for a while.
func (h *workerHarness) requireUnsettled(t *testing.T, jobKeys ...string) {
	t.Helper()
	for _, jobKey := range jobKeys {
		ctx, cancel := context.WithTimeout(h.ctx, 250*time.Millisecond)
		job, err := forge_job.WaitJobComplete(ctx, h.le, h.tb.WorldState, jobKey)
		if err == nil {
			t.Errorf("Job %s settled while the Worker was stopped: %q", jobKey, job.GetResult().GetFailError())
		} else if ctx.Err() == nil {
			t.Error(err)
		}
		cancel()
	}
	if t.Failed() {
		t.FailNow()
	}
}

// finish waits until the container of gate runs, ends it, and requires its Job to
// succeed.
func (h *workerHarness) finish(t *testing.T, jobKey string, gate *dockerGate) {
	t.Helper()
	gate.waitStarted(t)
	gate.exit(t)
	if failure := h.waitJobFailure(t, jobKey); failure != "" {
		t.Fatalf("Job %s failed: %s", jobKey, failure)
	}
}

// restartedAdmission forwards Docker reservations to the admission of the
// current Worker execution, as a restarted daemon registers its own admission.
type restartedAdmission struct {
	current atomic.Pointer[WorkerAdmission]
}

// Reserve reserves through the current Worker execution's admission.
func (a *restartedAdmission) Reserve(ctx context.Context, executionKey string, conf *forge_lib_docker.Config, waiting forge_lib_docker.Waiting) (forge_lib_docker.Reservation, error) {
	return a.current.Load().Reserve(ctx, executionKey, conf, waiting)
}

// TestForgeWorkerRestartResumesRunningJob ends a Worker execution cleanly
// while a Job's container runs, as a daemon stop does. Stop custody ends the
// container, and the next Worker execution resumes the same Execution in a
// new container that runs the Job to success.
func TestForgeWorkerRestartResumesRunningJob(t *testing.T) {
	// Run the first Worker execution and start a Job's container.
	h := newWorkerHarness(t)
	admission := &restartedAdmission{}
	admission.current.Store(h.newAdmission("claim-1"))
	h.tb.StaticResolver.AddFactory(forge_lib_docker.NewWorkerFactory(h.tb.Bus, admission, h.host))
	stopWorker := h.startWorker(admission.current.Load(), nil)
	gate := newDockerGate(t)
	h.submit(t, "job/restart", gate)
	gate.waitStarted(t)

	// Stop the Worker execution as a clean daemon stop does.
	if err := stopWorker(); !stderrors.Is(err, context.Canceled) {
		t.Fatalf("first Worker execution ended with %v", err)
	}

	// The next Worker execution relaunches the Execution's container.
	admission.current.Store(h.newAdmission("claim-2"))
	stopWorker = h.startWorker(admission.current.Load(), nil)
	defer func() {
		if err := stopWorker(); !stderrors.Is(err, context.Canceled) {
			t.Errorf("second Worker execution ended with %v", err)
		}
	}()
	gate.waitStarted(t)
	gate.exit(t)
	if failure := h.waitJobFailure(t, "job/restart"); failure != "" {
		t.Fatalf("resumed Job failed: %s", failure)
	}
}

// TestForgeWorkerCardsOnDocker runs one-card Jobs through the real Worker and
// Docker on a host with one graphics card, as Docker's own events report.
// Two Jobs take turns: the second container starts only after the first dies.
// A Worker stop during a card run stops its container before the next Worker
// execution starts it again. Set FORGE_DOCKER_INTEGRATION=1 on a host whose
// Docker and card the test may use, and FORGE_DOCKER_IMAGE to an image present
// there.
func TestForgeWorkerCardsOnDocker(t *testing.T) {
	// Require explicit opt-in, Docker and exactly one card.
	if os.Getenv("FORGE_DOCKER_INTEGRATION") == "" {
		t.Skip("set FORGE_DOCKER_INTEGRATION=1 to run docker daemon integration")
	}
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		t.Skip(err.Error())
	}
	cards, err := s4wave_device.DetectGraphicsCards(os.DirFS("/sys"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 {
		t.Skipf("host has %d graphics cards, want 1", len(cards))
	}
	image := os.Getenv("FORGE_DOCKER_IMAGE")
	if image == "" {
		image = "debian:trixie-slim"
	}

	// Follow the image's container starts and deaths from now on.
	h := newWorkerHarnessWithOptions(t, workerHarnessOptions{timeout: 5 * time.Minute, memoryBytes: 2 << 30, dockerPath: dockerPath, cards: cards})
	events := followDockerEvents(t, h.ctx, dockerPath, image)

	// Run the Worker, with its admission replaceable across a restart.
	admission := &restartedAdmission{}
	admission.current.Store(h.newAdmission("cards-1"))
	h.tb.StaticResolver.AddFactory(forge_lib_docker.NewWorkerFactory(h.tb.Bus, admission, h.host))
	stopWorker := h.startWorker(admission.current.Load(), nil)
	cardJob := func(jobKey, seconds string) {
		h.submitDocker(t, jobKey, `
      image: `+image+`
      milliCpu: 500
      memoryBytes: 67108864
      networkMode: none
      cards: {count: 1}
      command: [sh, -c, "test -w /dev/kfd && sleep `+seconds+`"]`)
	}

	// Two one-card Jobs take turns on the card.
	cardJob("job/card-a", "3")
	cardJob("job/card-b", "3")
	first := events.next(t, "start")
	events.expect(t, "die", first)
	second := events.next(t, "start")
	if second == first {
		t.Fatalf("container %s started twice", first)
	}
	events.expect(t, "die", second)
	for _, job := range []string{"job/card-a", "job/card-b"} {
		if failure := h.waitJobFailure(t, job); failure != "" {
			t.Fatalf("%s failed: %s", job, failure)
		}
	}

	// A Worker stop during a card run stops the container before the next
	// Worker execution starts it again.
	cardJob("job/card-restart", "8")
	running := events.next(t, "start")
	if err := stopWorker(); !stderrors.Is(err, context.Canceled) {
		t.Fatalf("first Worker execution ended with %v", err)
	}
	events.expect(t, "die", running)
	admission.current.Store(h.newAdmission("cards-2"))
	stopWorker = h.startWorker(admission.current.Load(), nil)
	defer func() {
		if err := stopWorker(); !stderrors.Is(err, context.Canceled) {
			t.Errorf("second Worker execution ended with %v", err)
		}
	}()
	resumed := events.next(t, "start")
	events.expect(t, "die", resumed)
	if failure := h.waitJobFailure(t, "job/card-restart"); failure != "" {
		t.Fatalf("resumed Job failed: %s", failure)
	}
}

// dockerEvents is a stream of one image's container start and die events, each
// an action and a container name.
type dockerEvents struct {
	lines chan [2]string
}

// followDockerEvents streams the image's container events until ctx ends or
// the test cleans up.
func followDockerEvents(t *testing.T, ctx context.Context, dockerPath, image string) *dockerEvents {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, dockerPath, "events",
		"--filter", "type=container", "--filter", "image="+image,
		"--filter", "event=start", "--filter", "event=die",
		"--format", "{{.Action}} {{.Actor.Attributes.name}}")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	e := &dockerEvents{lines: make(chan [2]string, 16)}
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			action, name, _ := strings.Cut(scanner.Text(), " ")
			e.lines <- [2]string{action, name}
		}
	}()
	return e
}

// next returns the container of the next event, which must be action.
func (e *dockerEvents) next(t *testing.T, action string) string {
	t.Helper()
	select {
	case ev := <-e.lines:
		if ev[0] != action {
			t.Fatalf("docker event %s %s, want %s", ev[0], ev[1], action)
		}
		t.Logf("docker %s %s", ev[0], ev[1])
		return ev[1]
	case <-time.After(time.Minute):
		t.Fatalf("no docker %s event within a minute", action)
		return ""
	}
}

// expect requires the next event to be action on container.
func (e *dockerEvents) expect(t *testing.T, action, container string) {
	t.Helper()
	if got := e.next(t, action); got != container {
		t.Fatalf("docker %s %s, want %s", action, got, container)
	}
}
