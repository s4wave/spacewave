//go:build !js

package pipesock

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// testSocketPath returns a socket path short enough for every platform.
func testSocketPath(t *testing.T) string {
	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(".tmp", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return filepath.Join(root, "debug.sock")
}

// TestListenExclusiveUnix walks a socket path through its owners: one that
// runs keeps it, one that closed or died leaves it to the next.
func TestListenExclusiveUnix(t *testing.T) {
	// The first owner keeps the path from a second.
	path := testSocketPath(t)
	first, err := ListenExclusiveUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ListenExclusiveUnix(path); !errors.Is(err, ErrSocketInUse) {
		t.Fatalf("second listener beside a running one: %v", err)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("first listener lost its socket: %v", err)
	}
	_ = conn.Close()

	// A closed owner takes its socket away and frees the path.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("socket after close: %v", err)
	}

	// An owner that died leaves a socket that refuses connections.
	died, err := ListenProtectedUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	died.SetUnlinkOnClose(false)
	_ = died.Close()
	next, err := ListenExclusiveUnix(path)
	if err != nil {
		t.Fatalf("listen after a crash: %v", err)
	}
	_ = next.Close()
}

// TestListenExclusiveUnixKeepsForeignPath keeps a listener that takes no lock,
// one that holds the lock but does not listen yet, and a file.
func TestListenExclusiveUnixKeepsForeignPath(t *testing.T) {
	t.Run("listener without a lock", func(t *testing.T) {
		path := testSocketPath(t)
		lis, err := ListenProtectedUnix(path)
		if err != nil {
			t.Fatal(err)
		}
		defer lis.Close()
		if _, err := ListenExclusiveUnix(path); !errors.Is(err, ErrSocketInUse) {
			t.Fatalf("listen beside a running listener: %v", err)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("owner that does not listen yet", func(t *testing.T) {
		// Hold the lock beside a socket that refuses connections.
		path := testSocketPath(t)
		owner, err := ListenExclusiveUnix(path)
		if err != nil {
			t.Fatal(err)
		}
		inner := owner.(*exclusiveListener)
		inner.SetUnlinkOnClose(false)
		_ = inner.UnixListener.Close()

		// The socket stays until the lock is free.
		if _, err := ListenExclusiveUnix(path); !errors.Is(err, ErrSocketInUse) {
			t.Fatalf("listen beside a starting owner: %v", err)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Fatal(err)
		}
		_ = inner.lock.Close()
	})

	t.Run("file", func(t *testing.T) {
		path := testSocketPath(t)
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ListenExclusiveUnix(path); err == nil {
			t.Fatal("listened in place of a file")
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
			t.Fatalf("file after the refusal: %q, %v", data, err)
		}
	})
}
