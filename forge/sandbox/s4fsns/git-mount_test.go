package sandbox_s4fsns

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	os_container "github.com/s4wave/spacewave/os/container"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
)

// TestS4fsNsGitMount verifies that Start mounts a Git directory read-only and
// serves its RPCs on a socket in the run directory until Stop.
func TestS4fsNsGitMount(t *testing.T) {
	// Start with a namespace runner that records the container spec. The socket
	// path has to be short.
	ctx := t.Context()
	base, err := os.MkdirTemp("", "sg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	rt := NewRuntime(base, nil)
	rt.hostCheck = nil
	specs := make(chan *os_container.ContainerSpec, 1)
	rt.execFn = func(runCtx context.Context, spec *os_container.ContainerSpec, _, _ unixfs.FSCursor, _ string) (*os_container.ExecResult, error) {
		specs <- spec
		<-runCtx.Done()
		return &os_container.ExecResult{Cleanup: os_container.ExecCleanup{RuntimeStopped: true, UnmountedRoot: true}}, nil
	}

	// Describe a sandbox with a writable Git mount.
	const id = "git-1"
	cursor := sandboxtest.TarRoot(t, nil)
	req := &forge_sandbox.StartRequest{
		RuntimeID:    id,
		RootCursor:   sandboxtest.TarRoot(t, nil),
		MountCursors: map[string]unixfs.FSCursor{"/work/.git": cursor},
		GitRPC: func(_ context.Context, serviceID, methodID string, payload []byte) ([]byte, error) {
			return []byte(serviceID + "/" + methodID + ":" + string(payload)), nil
		},
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sh"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
			Mounts:         []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "repo/worktree", Target: "/work/.git"}},
			Backend:        &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: &forge_sandbox.S4FsNsBackendConfig{}},
		},
	}

	// Refuse to serve the RPCs without naming their Space.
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
	if len(spec.Mounts) != 2 || spec.Mounts[0].Cursor != cursor || !spec.Mounts[0].ReadOnly {
		t.Fatalf("mounts = %+v, want a read-only Git directory and the run directory", spec.Mounts)
	}

	// The socket answers for that Space only.
	socket := filepath.Join(spec.Mounts[1].Source, filepath.Base(guestbridge.GitSocketPath))
	if got := filepath.Join(spec.Mounts[1].Target, filepath.Base(socket)); got != guestbridge.GitSocketPath {
		t.Fatalf("the sandbox sees the socket at %s, want %s", got, guestbridge.GitSocketPath)
	}
	client, err := guestbridge_host.DialUnix(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	forward := func(space string) (*guestbridge.SpaceRPCResponse, error) {
		return client.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{SpaceId: space, ServiceId: "git", MethodId: "Get", Payload: []byte("x")})
	}
	if resp, err := forward("space-1"); err != nil || string(resp.GetPayload()) != "git/Get:x" {
		t.Fatalf("ForwardSpaceRPC returned %v, %v", resp, err)
	}
	if resp, err := forward("space-2"); err == nil {
		t.Fatalf("ForwardSpaceRPC reached another Space: %v", resp)
	}

	// Stop ends the connection and removes the socket.
	if receipt, err := rt.Stop(ctx, id); err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop: receipt=%+v err=%v", receipt, err)
	}
	if _, err := forward("space-1"); err == nil {
		t.Fatal("the socket still answers after Stop")
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket after Stop: %v, want not exist", err)
	}
}
