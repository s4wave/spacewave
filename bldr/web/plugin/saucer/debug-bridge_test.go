//go:build !js

package saucer

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

// TestRunDebugSocketKeepsRunningBridge starts a second bridge in the work
// directory of a running one, which must keep its socket.
func TestRunDebugSocketKeepsRunningBridge(t *testing.T) {
	// Use a work directory with a short path.
	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	workdir, err := os.MkdirTemp(".tmp", "dbg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workdir) })
	path := filepath.Join(workdir, ".bldr", debugSocketName)
	le := logrus.NewEntry(logrus.New())

	// Run the first bridge until it answers.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_ = runDebugSocket(ctx, le, nil, workdir)
	}()
	for {
		conn, err := net.Dial("unix", path)
		if err == nil {
			_ = conn.Close()
			break
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		//gostyle:timer external
		<-time.After(time.Millisecond)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Run a second one until it gives up.
	secondCtx, secondCancel := context.WithTimeout(ctx, time.Second)
	defer secondCancel()
	secondErr := runDebugSocket(secondCtx, le, nil, workdir)
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("the running bridge lost its socket: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the socket of the running bridge was replaced")
	}
	if secondErr == nil || secondCtx.Err() != nil {
		t.Fatalf("the second bridge did not report the socket in use: %v", secondErr)
	}

	// The end of the first removes its socket.
	cancel()
	<-firstDone
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("socket after the end of the bridge: %v", err)
	}
}
