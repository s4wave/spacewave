package sandbox_s4fsns

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	os_container "github.com/s4wave/spacewave/os/container"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// newGitRuntime returns a runtime whose namespace runner sends the container
// spec to specs and then runs until it is canceled or exit closes. The runtime
// keeps its files in base.
func newGitRuntime(t *testing.T, exit <-chan struct{}) (rt *Runtime, base string, specs <-chan *os_container.ContainerSpec) {
	// Use a short path, which a socket needs.
	t.Helper()
	base, err := os.MkdirTemp("", "sg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	// Replace the namespace runner.
	started := make(chan *os_container.ContainerSpec, 1)
	rt = NewRuntime(base, nil)
	rt.hostCheck = nil
	rt.execFn = func(runCtx context.Context, spec *os_container.ContainerSpec, _, _ unixfs.FSCursor, _ string) (*os_container.ExecResult, error) {
		// Run until the test ends the workload.
		started <- spec
		select {
		case <-runCtx.Done():
		case <-exit:
		}
		return &os_container.ExecResult{Cleanup: os_container.ExecCleanup{RuntimeStopped: true, UnmountedRoot: true}}, nil
	}
	return rt, base, started
}

// gitRequest describes a sandbox of the Space space-1 with a writable Git mount.
func gitRequest(t *testing.T, id string, rpc guestbridge.SpaceRPCHandler) *forge_sandbox.StartRequest {
	t.Helper()
	return &forge_sandbox.StartRequest{
		RuntimeID:    id,
		SpaceID:      "space-1",
		RootCursor:   sandboxtest.TarRoot(t, nil),
		MountCursors: map[string]unixfs.FSCursor{"/work/.git": sandboxtest.TarRoot(t, nil)},
		GitRPC:       rpc,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sh"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
			Mounts:         []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "repo/worktree", Target: "/work/.git"}},
			Backend:        &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: &forge_sandbox.S4FsNsBackendConfig{}},
		},
	}
}

// gitSocket returns the host path of the Git socket of a container.
func gitSocket(spec *os_container.ContainerSpec) string {
	return filepath.Join(spec.Mounts[1].Source, filepath.Base(guestbridge.GitSocketPath))
}

// TestS4fsNsGitMount verifies that Start mounts a Git directory read-only and
// serves its RPCs on a socket in the run directory until Stop.
func TestS4fsNsGitMount(t *testing.T) {
	// Describe a sandbox whose RPCs answer with what they were asked.
	const id = "git-1"
	ctx := t.Context()
	rt, base, specs := newGitRuntime(t, nil)
	req := gitRequest(t, id, func(_ context.Context, serviceID, methodID string, payload []byte) ([]byte, error) {
		return []byte(serviceID + "/" + methodID + ":" + string(payload)), nil
	})

	// Refuse to serve the RPCs without naming their Space.
	req.SpaceID = ""
	if _, err := rt.Start(ctx, req); err == nil {
		t.Fatal("Start served Git RPCs without a space id")
	}
	if left, err := os.ReadDir(base); err != nil || len(left) != 0 {
		t.Fatalf("the refused start left %v, %v", left, err)
	}

	// Start it for a Space.
	req.SpaceID = "space-1"
	if _, err := rt.Start(ctx, req); err != nil {
		t.Fatal(err)
	}
	spec := <-specs
	if len(spec.Mounts) != 2 || spec.Mounts[0].Cursor != req.MountCursors["/work/.git"] || !spec.Mounts[0].ReadOnly {
		t.Fatalf("mounts = %+v, want a read-only Git directory and the run directory", spec.Mounts)
	}

	// The socket answers for that Space only.
	socket := gitSocket(spec)
	if got := filepath.Join(spec.Mounts[1].Target, filepath.Base(socket)); got != guestbridge.GitSocketPath {
		t.Fatalf("the sandbox sees the socket at %s, want %s", got, guestbridge.GitSocketPath)
	}
	client, err := guestbridge_host.DialUnix(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	forward := func(space, service string) (*guestbridge.SpaceRPCResponse, error) {
		return client.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{SpaceId: space, ServiceId: service, MethodId: "Get", Payload: []byte("x")})
	}

	// It offers the two Git services and no other.
	for _, service := range []string{s4wave_git.SRPCGitWorktreeResourceServiceServiceID, s4wave_git.SRPCGitRepoResourceServiceServiceID} {
		if resp, err := forward("space-1", service); err != nil || string(resp.GetPayload()) != service+"/Get:x" {
			t.Fatalf("ForwardSpaceRPC returned %v, %v", resp, err)
		}
	}
	if resp, err := forward("space-2", s4wave_git.SRPCGitRepoResourceServiceServiceID); err == nil {
		t.Fatalf("ForwardSpaceRPC reached another Space: %v", resp)
	}
	if resp, err := forward("space-1", "another.Service"); err == nil {
		t.Fatalf("ForwardSpaceRPC reached another service: %v", resp)
	}

	// Stop ends the connection and removes the socket.
	if receipt, err := rt.Stop(ctx, id); err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop: receipt=%+v err=%v", receipt, err)
	}
	if _, err := forward("space-1", s4wave_git.SRPCGitRepoResourceServiceServiceID); err == nil {
		t.Fatal("the socket still answers after Stop")
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket after Stop: %v, want not exist", err)
	}
}

// TestS4fsNsGitSocketClosesOnExit verifies that the Git socket closes when the
// workload exits by itself, before anyone calls Stop.
func TestS4fsNsGitSocketClosesOnExit(t *testing.T) {
	// Start a workload and let it exit.
	const id = "git-exit"
	exit := make(chan struct{})
	rt, _, specs := newGitRuntime(t, exit)
	req := gitRequest(t, id, func(context.Context, string, string, []byte) ([]byte, error) { return nil, nil })
	if _, err := rt.Start(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	spec := <-specs
	rt.mtx.Lock()
	inst := rt.instances[id]
	rt.mtx.Unlock()
	close(exit)

	// The socket closes and Stop still cleans up.
	select {
	case <-inst.gitDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the Git socket outlived the workload")
	}
	if client, err := guestbridge_host.DialUnix(t.Context(), gitSocket(spec)); err == nil {
		_ = client.Close()
		t.Fatal("the Git socket accepts connections after the workload exited")
	}
	if receipt, err := rt.Stop(t.Context(), id); err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop: receipt=%+v err=%v", receipt, err)
	}
}

// TestS4fsNsStopWaitsForGitCall verifies that Stop does not report the runtime
// stopped while a Git call can still change the Space.
func TestS4fsNsStopWaitsForGitCall(t *testing.T) {
	// Start a Git call that ignores its cancellation until release closes.
	const id = "git-busy"
	started, release := make(chan struct{}), make(chan struct{})
	rt, _, specs := newGitRuntime(t, nil)
	req := gitRequest(t, id, func(context.Context, string, string, []byte) ([]byte, error) {
		close(started)
		<-release
		return nil, nil
	})
	if _, err := rt.Start(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	spec := <-specs
	client, err := guestbridge_host.DialUnix(t.Context(), gitSocket(spec))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	go func() {
		_, _ = client.ForwardSpaceRPC(t.Context(), &guestbridge.SpaceRPCRequest{
			SpaceId: "space-1", ServiceId: s4wave_git.SRPCGitRepoResourceServiceServiceID, MethodId: "Get",
		})
	}()
	<-started

	// Stop gives up with its context and keeps the runtime and its files.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	receipt, err := rt.Stop(ctx, id)
	if !errors.Is(err, context.DeadlineExceeded) || receipt.GetRuntimeStopped() {
		t.Fatalf("Stop during a Git call: receipt=%+v err=%v", receipt, err)
	}
	if _, err := os.Stat(spec.Mounts[1].Source); err != nil {
		t.Fatalf("the run directory is gone during a Git call: %v", err)
	}

	// A retry succeeds once the call has ended.
	close(release)
	if receipt, err := rt.Stop(t.Context(), id); err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop after the Git call: receipt=%+v err=%v", receipt, err)
	}
	if _, err := os.Stat(spec.Mounts[1].Source); !os.IsNotExist(err) {
		t.Fatalf("run directory after Stop: %v, want not exist", err)
	}
}
