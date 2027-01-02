package wifiaware

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// serveTestWPA answers each command on a wpa_supplicant control socket in
// order, the SLOW command after a delay, and returns the socket path.
func serveTestWPA(t *testing.T) string {
	// Bind the socket.
	t.Helper()
	path := filepath.Join(t.TempDir(), "wpa")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	// Name the command in each reply.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := conn.ReadFromUnix(buf)
			if err != nil {
				return
			}
			cmd := string(buf[:n])
			if cmd == "SLOW" {
				time.Sleep(200 * time.Millisecond)
			}
			_, _ = conn.WriteToUnix([]byte("reply "+cmd), from)
		}
	}()
	return path
}

// TestControlReplyMatchesCommand checks that a command does not receive the
// late reply to an earlier command whose caller gave up.
func TestControlReplyMatchesCommand(t *testing.T) {
	// Attach to the control socket.
	ctrl, err := dialWPACtrl(serveTestWPA(t), 5*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.close()

	// Give up on a slow command.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := ctrl.request(ctx, "SLOW"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow request: %v, want context.DeadlineExceeded", err)
	}

	// Later commands receive their own replies.
	for _, cmd := range []string{"FIRST", "SECOND"} {
		got, err := ctrl.request(t.Context(), cmd)
		if err != nil {
			t.Fatal(err)
		}
		if got != "reply "+cmd {
			t.Fatalf("%s received %q", cmd, got)
		}
	}
}
