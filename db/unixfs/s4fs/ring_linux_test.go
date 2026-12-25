//go:build linux

package unixfs_s4fs

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestWakeOnCancelEnds verifies that the function wakeOnCancel returns waits for a
// wake that began. Its caller then closes the eventfd, whose number the next open
// file gets.
func TestWakeOnCancelEnds(t *testing.T) {
	// Hold the device open, so that the wake cannot finish closing it.
	dev, peer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	evfd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(evfd) }()
	held, release, freed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		freed <- withDeviceFD(dev, func(int) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held

	// Cancel, and wait until the wake runs.
	ctx, cancel := context.WithCancel(t.Context())
	stop := wakeOnCancel(ctx, evfd, dev)
	cancel()
	var count [8]byte
	if _, err := unix.Read(evfd, count[:]); err != nil {
		t.Fatal(err)
	}

	// Stop it, which has to take until the wake ends.
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Error("stop returned while the wake still ran")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-stopped
	if err := <-freed; err != nil {
		t.Fatal(err)
	}
	if err := withDeviceFD(dev, func(int) error { return nil }); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("use of the closed device: %v", err)
	}
}

// TestDeviceIoctlDuringClose closes a file while ioctls run on it. Each must reach
// that file or fail with os.ErrClosed, never the file that gets its number next.
func TestDeviceIoctlDuringClose(t *testing.T) {
	for range 200 {
		// Close one file and open others in its place.
		dev, peer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		started, closed := make(chan struct{}), make(chan error, 1)
		go func() {
			<-started
			closed <- dev.Close()
		}()

		// A pipe has no such ioctl.
		close(started)
		for err = unix.ENOTTY; errors.Is(err, unix.ENOTTY); {
			err = deviceIoctl(dev, s4fsIocRingKick, nil)
		}
		if !errors.Is(err, os.ErrClosed) {
			t.Fatalf("ioctl: %v", err)
		}
		if err := errors.Join(<-closed, peer.Close()); err != nil {
			t.Fatal(err)
		}
	}
}
