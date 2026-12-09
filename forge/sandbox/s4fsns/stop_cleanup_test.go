package sandbox_s4fsns

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
)

// TestStopRetainsInstanceOnCleanupFailure proves that when unmount cleanup
// fails, Stop keeps the runtime tracked in r.instances and returns
// RuntimeStopped=false on every retry instead of falsely confirming stop.
func TestStopRetainsInstanceOnCleanupFailure(t *testing.T) {
	// Build a minimal tar root cursor and inject an execFn whose cleanup fails.
	ctx := t.Context()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Unix(1700000000, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}

	rt := NewRuntime(t.TempDir(), nil)
	rt.execFn = func(
		runCtx context.Context,
		_ *os_container.ContainerSpec,
		_ unixfs.FSCursor,
		_ unixfs.FSCursor,
		_ string,
	) (*os_container.ExecResult, error) {
		<-runCtx.Done()
		return &os_container.ExecResult{
			ExitCode: -1,
			Cleanup: os_container.ExecCleanup{
				RuntimeStopped: true,
				UnmountedRoot:  false,
				Error:          "unmount root: device or resource busy",
			},
		}, runCtx.Err()
	}

	// Start the sandbox instance.
	const id = "s4fs-cleanup-fail"
	_, err = rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  id,
		RootCursor: cur,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sleep", "30"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// First Stop must fail closed with RuntimeStopped=false and retain id.
	receipt1, err1 := rt.Stop(ctx, id)
	if err1 == nil || receipt1.GetRuntimeStopped() {
		t.Fatalf("first Stop = (%+v, %v), want RuntimeStopped=false and error", receipt1, err1)
	}
	rt.mtx.Lock()
	_, stillTracked := rt.instances[id]
	rt.mtx.Unlock()
	if !stillTracked {
		t.Fatal("instance was deleted from r.instances despite cleanup error")
	}

	// A second Stop retry must STILL fail closed rather than falsely reporting stopped.
	receipt2, err2 := rt.Stop(ctx, id)
	if err2 == nil || receipt2.GetRuntimeStopped() {
		t.Fatalf("second Stop = (%+v, %v), want RuntimeStopped=false and error", receipt2, err2)
	}
}

// TestAttachOverGuestBridgeUnixSocket verifies s4fs-ns Attach dials the
// container's private Unix domain socket GuestBridge and streams PTY I/O.
func TestAttachOverGuestBridgeUnixSocket(t *testing.T) {
	// Start an in-process GuestBridge server on a private Unix socket.
	ctx := t.Context()
	sockDir, err := os.MkdirTemp("/tmp", "sw-s4-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "gb.sock")
	ln, err := (&guestbridge.Address{
		Kind:       guestbridge.TransportUnix,
		SocketPath: sockPath,
	}).Listen()
	if err != nil {
		t.Fatalf("listen guestbridge: %v", err)
	}
	defer ln.Close()
	srvCtx, cancelSrv := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = guest.NewServer([]string{"/bin/sh"}, nil).ServeListener(srvCtx, ln)
	}()
	defer func() {
		cancelSrv()
		_ = ln.Close()
		<-srvDone
	}()

	// Build a minimal tar cursor and start a blocked s4fs-ns instance pointing
	// at sockPath.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Unix(1700000000, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}

	rt := NewRuntime(t.TempDir(), nil)
	rt.execFn = func(
		runCtx context.Context,
		_ *os_container.ContainerSpec,
		_ unixfs.FSCursor,
		_ unixfs.FSCursor,
		_ string,
	) (*os_container.ExecResult, error) {
		<-runCtx.Done()
		return &os_container.ExecResult{
			ExitCode: 0,
			Cleanup:  os_container.ExecCleanup{RuntimeStopped: true, UnmountedRoot: true},
		}, nil
	}
	const id = "s4fs-attach-1"
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  id,
		RootCursor: cur,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sh"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
			Backend: &forge_sandbox.SandboxSpec_S4FsNs{
				S4FsNs: &forge_sandbox.S4FsNsBackendConfig{
					GuestBridgeSocket: sockPath,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Attach terminal, execute a shell line, and confirm clean Stop.
	sess, err := rt.Attach(ctx, id, &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL,
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	_, _ = sess.Stream.Write([]byte("echo S4FS_ATTACH_OK; exit 0\n"))
	out, _ := io.ReadAll(sess.Stream)
	_ = sess.Stream.Close()
	if !strings.Contains(string(out), "S4FS_ATTACH_OK") {
		t.Fatalf("Attach output = %q, want S4FS_ATTACH_OK", string(out))
	}
	receipt, err := rt.Stop(ctx, id)
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop: receipt=%+v err=%v", receipt, err)
	}
}
