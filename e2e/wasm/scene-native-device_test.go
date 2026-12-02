//go:build !js

package wasm

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fsnotify"
	b58 "github.com/mr-tron/base58/base58"
	"github.com/s4wave/spacewave/core/daemon"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"github.com/s4wave/spacewave/testbed/reporoot"
)

// sceneNativeDevice is a native spacewave daemon in a test's state directory.
type sceneNativeDevice struct {
	t         *testing.T
	bin       string
	statePath string
	cmd       *exec.Cmd
	endpoint  string
	env       []string
	done      chan struct{}
	log       string
}

// startSceneNativeDevice builds the spacewave CLI with the provider harness,
// starts its daemon with signaling at endpoint and env added to its
// environment, and waits until it is ready. Test cleanup stops it.
func startSceneNativeDevice(t *testing.T, endpoint string, env ...string) *sceneNativeDevice {
	t.Helper()
	dir := t.TempDir()

	// The daemon's socket lives in its state directory, and a Unix socket
	// path holds at most 107 bytes, so the state directory takes a short
	// name instead of one under the test's own directory.
	statePath, err := os.MkdirTemp("", "sw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(statePath) })
	d := &sceneNativeDevice{
		t:         t,
		bin:       filepath.Join(dir, "spacewave"),
		statePath: statePath,
		endpoint:  endpoint,
		env:       env,
		log:       filepath.Join(dir, "serve.log"),
	}
	build := exec.Command("go", "build", "-tags", "native_provider_harness", "-o", d.bin, "./cmd/spacewave")
	build.Dir = reporoot.Must(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the native CLI: %v\n%s", err, out)
	}

	// Stop the daemon at cleanup. A failed test shows the end of the
	// daemon's log, after the daemon stopped, since the writer's side of a
	// failure is only there.
	t.Cleanup(d.stop)
	t.Cleanup(func() {
		if t.Failed() {
			d.stop()
			t.Logf("native daemon log tail:\n%s", d.tail())
		}
	})
	d.start()
	return d
}

// start starts the daemon on its state directory, appending to its log, and
// waits for its readiness marker.
func (d *sceneNativeDevice) start() {
	t := d.t
	t.Helper()

	// Watch the state directory for the daemon's readiness marker, after
	// removing a stopped run's marker.
	readyPath := filepath.Join(d.statePath, daemon.SocketName) + ".ready"
	if err := os.Remove(readyPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	if err := watcher.Add(d.statePath); err != nil {
		t.Fatal(err)
	}

	// Start the daemon with its output in the log.
	logFile, err := os.OpenFile(d.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logFile.Close() })
	d.cmd = d.command("serve", "--idle-timeout=0")
	d.cmd.Stdout, d.cmd.Stderr = logFile, logFile
	if err := d.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	d.done = done
	cmd := d.cmd
	go func() { _ = cmd.Wait(); close(done) }()

	// Wait for the readiness marker, or the daemon's exit.
	timeout := time.After(2 * time.Minute)
	for {
		if ready, err := os.ReadFile(readyPath); err == nil && string(ready) == "ready\n" {
			return
		}
		select {
		case <-watcher.Events:
		case err := <-watcher.Errors:
			t.Fatal(err)
		case <-done:
			t.Fatalf("the native daemon exited before ready; log:\n%s", d.tail())
		case <-timeout:
			t.Fatalf("the native daemon never became ready; log:\n%s", d.tail())
		}
	}
}

// command returns the CLI command for args against the daemon's state. It
// runs in the state directory, so no project-local state applies.
func (d *sceneNativeDevice) command(args ...string) *exec.Cmd {
	cmd := exec.Command(d.bin, args...)
	cmd.Dir = d.statePath
	cmd.Env = append(os.Environ(),
		"SPACEWAVE_STATE_PATH="+d.statePath,
		"SPACEWAVE_NATIVE_PROVIDER_HARNESS_ENDPOINT="+d.endpoint,
	)
	cmd.Env = append(cmd.Env, d.env...)
	return cmd
}

// run runs the CLI with args and returns its output.
func (d *sceneNativeDevice) run(args ...string) string {
	d.t.Helper()
	out, err := d.command(args...).CombinedOutput()
	if err != nil {
		d.t.Fatalf("spacewave %s: %v\n%s\ndaemon log:\n%s", strings.Join(args, " "), err, out, d.tail())
	}
	return string(out)
}

// join redeems a writer invite from owner to the Space.
func (d *sceneNativeDevice) join(ctx context.Context, owner *s4wave_session.Session, spaceID string) {
	d.t.Helper()
	invite, err := owner.CreateSpaceInvite(ctx, &s4wave_session.CreateSpaceInviteRequest{
		SpaceId: spaceID,
		Role:    sobject.SOParticipantRole_SOParticipantRole_WRITER,
		MaxUses: 1,
	})
	if err != nil {
		d.t.Fatalf("create invite: %v", err)
	}
	data, err := invite.GetInviteMessage().MarshalVT()
	if err != nil {
		d.t.Fatal(err)
	}
	d.redeem("bearer:" + b58.Encode(data))
}

// redeem joins the Space of an invite token. A local join needs the owner
// online over signaling, which can lag the daemon's start, so it retries
// while the owner is unreachable.
func (d *sceneNativeDevice) redeem(token string) {
	d.t.Helper()

	// Retry while the owner is not yet reachable.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		out, err := d.command("space", "join", token).CombinedOutput()
		if err == nil {
			return
		}
		if !bytes.Contains(out, []byte("must be online")) || time.Now().After(deadline) {
			d.t.Fatalf("space join: %v\n%s\ndaemon log:\n%s", err, out, d.tail())
		}
		time.Sleep(2 * time.Second)
	}
}

// stop interrupts the daemon and waits for it to exit.
func (d *sceneNativeDevice) stop() {
	if d.cmd == nil || d.cmd.Process == nil {
		return
	}
	select {
	case <-d.done:
		return
	default:
	}
	_ = d.cmd.Process.Signal(os.Interrupt)
	select {
	case <-d.done:
	case <-time.After(15 * time.Second):
		_ = d.cmd.Process.Kill()
		<-d.done
	}
}

// tail returns the end of the daemon's log.
func (d *sceneNativeDevice) tail() string {
	data, _ := os.ReadFile(d.log)
	if len(data) > 64<<10 {
		data = data[len(data)-64<<10:]
	}
	return string(data)
}
