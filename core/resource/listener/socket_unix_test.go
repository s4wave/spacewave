//go:build !windows && !js

package resource_listener

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	listener_control "github.com/s4wave/spacewave/core/resource/listener/control"
)

func TestListenProtectedUnixProtectsParentAndSocket(t *testing.T) {
	// Create the .tmp scratch root for the socket directories.
	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(".tmp", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	parent := filepath.Join(root, "state")
	sock := filepath.Join(parent, "daemon.sock")

	// Bind the protected Unix listener.
	lis, err := ListenProtectedUnix(sock, true)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	// Check the parent directory permissions.
	parentInfo, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if got := parentInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("parent mode = %04o", got)
	}

	// Check the socket permissions.
	socketInfo, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if got := socketInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("socket mode = %04o", got)
	}
}

func TestListenProtectedUnixRefusesLooseExplicitParent(t *testing.T) {
	// Create the .tmp scratch root for the socket directories.
	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(".tmp", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	parent := filepath.Join(root, "shared")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(parent, "daemon.sock")

	// Attempt to bind against the loose parent and expect refusal.
	if _, err := ListenProtectedUnix(sock, false); err == nil {
		t.Fatal("expected loose parent refusal")
	}

	// Confirm the parent permissions are unchanged.
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("parent changed to %04o", got)
	}
}

func TestListenProtectedUnixClosesOnSocketProtectionFailure(t *testing.T) {
	// Create the .tmp scratch root for the socket directories.
	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(".tmp", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	parent := filepath.Join(root, "state")
	sock := filepath.Join(parent, "daemon.sock")

	// Bind with a failing socket protection callback.
	lis, err := listenProtectedUnix(sock, true, func(string, os.FileMode) error {
		return os.ErrPermission
	})
	if err == nil {
		if lis != nil {
			lis.Close()
		}
		t.Fatal("expected socket protection failure")
	}
	if lis != nil {
		t.Fatal("returned listener after protection failure")
	}
	if _, statErr := os.Stat(sock); !os.IsNotExist(statErr) {
		t.Fatalf("socket remains after protection failure: %v", statErr)
	}
}

func TestListenProtectedUnixRefusesLongPath(t *testing.T) {
	// Create the .tmp scratch root for the socket directories.
	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(".tmp", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	parent := filepath.Join(root, "state")

	// A path at the platform limit binds.
	prefix := parent + string(filepath.Separator)
	fits := prefix + strings.Repeat("s", listener_control.MaxSocketPathLen-len(prefix))
	lis, err := ListenProtectedUnix(fits, true)
	if err != nil {
		t.Fatalf("bind %d-byte path: %v", len(fits), err)
	}
	_ = lis.Close()

	// One byte more is refused by name before the kernel's bare EINVAL.
	long := filepath.Join(root, "long", strings.Repeat("s", listener_control.MaxSocketPathLen))
	if _, err := ListenProtectedUnix(long, true); err == nil || !strings.Contains(err.Error(), "Unix socket limit") {
		t.Fatalf("bind %d-byte path = %v, want the socket limit refusal", len(long), err)
	}
	if _, err := os.Stat(filepath.Dir(long)); !os.IsNotExist(err) {
		t.Fatalf("refused bind created its parent: %v", err)
	}
}
