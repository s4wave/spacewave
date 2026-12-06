//go:build linux

package boot

import (
	"context"
	"errors"
	"os"
	"sync/atomic"

	"bazil.org/fuse"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_fuse "github.com/s4wave/spacewave/db/unixfs/fuse"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// consoleMount retains one kernel filesystem server (s4fs or FUSE fallback)
// until its kernel mount is disconnected and its server has joined. Storage is
// borrowed from RunConsole for that lifetime.
type consoleMount struct {
	// path stays bootstrap-side, outside both served roots.
	path string
	// s4fs owns the s4fs kernel mount when mounted over /dev/s4fs.
	s4fs *S4FSMount
	// fs owns the FUSE kernel connection when using the FUSE fallback.
	fs *unixfs_fuse.RootFS
	// done publishes serveErr after the server exits.
	done chan struct{}
	// serveErr is read only after done closes.
	serveErr error
	// stopDisconnect unregisters the cancellation callback during ordered cleanup.
	stopDisconnect func() bool
	// disconnected joins any callback that already started.
	disconnected chan struct{}
}

// useS4FS reports whether console mounts should use s4fs over /dev/s4fs.
func useS4FS() bool {
	// Prefer s4fs whenever /dev/s4fs is present unless FUSE is forced.
	if os.Getenv("SPACEWAVE_OS_FS") == "fuse" {
		return false
	}
	_, err := os.Stat("/dev/s4fs")
	return err == nil
}

// mountConsoleFS starts a retained server (preferring s4fs when /dev/s4fs is
// present, with FUSE fallback) and disconnects blocked requests on cancellation.
func mountConsoleFS(
	ctx context.Context,
	cancel context.CancelCauseFunc,
	stopping *atomic.Bool,
	le *logrus.Entry,
	path string,
	handle *unixfs.FSHandle,
	readOnly bool,
) (*consoleMount, error) {
	// Prefer s4fs for both read-only system roots and read/write /data mounts.
	if useS4FS() {
		return mountConsoleS4FS(ctx, cancel, stopping, path, handle, readOnly)
	}

	// Fall back to FUSE when /dev/s4fs is unavailable or SPACEWAVE_OS_FS=fuse.
	fs, err := unixfs_fuse.Mount(context.WithoutCancel(ctx), le, path, handle, false, readOnly, []fuse.MountOption{fuse.AllowOther()})
	if err != nil {
		return nil, err
	}
	m := &consoleMount{path: path, fs: fs, done: make(chan struct{}), disconnected: make(chan struct{})}
	m.stopDisconnect = context.AfterFunc(ctx, func() {
		fs.Close()
		close(m.disconnected)
	})

	// Unexpected exits must wake containment even when Serve returns nil.
	go func() {
		m.serveErr = fs.Serve()
		fs.Close()
		if !stopping.Load() {
			cancel(errors.Join(errors.New("console FUSE server stopped: "+path), m.serveErr))
		}
		close(m.done)
	}()
	return m, nil
}

// mountConsoleS4FS mounts handle over /dev/s4fs and wires unexpected-exit
// containment matching GuestConsole.tla.
func mountConsoleS4FS(
	ctx context.Context,
	cancel context.CancelCauseFunc,
	stopping *atomic.Bool,
	path string,
	handle *unixfs.FSHandle,
	readOnly bool,
) (*consoleMount, error) {
	// Mount over a dedicated /dev/s4fs channel so multiple mounts run concurrently.
	s4, err := MountS4FSHandle(context.WithoutCancel(ctx), "/dev/s4fs", path, handle, 4, readOnly)
	if err != nil {
		return nil, err
	}
	m := &consoleMount{path: path, s4fs: s4, done: make(chan struct{}), disconnected: make(chan struct{})}
	m.stopDisconnect = context.AfterFunc(ctx, func() {
		s4.Disconnect()
		close(m.disconnected)
	})

	// Wake containment if the s4fs server exits before ordered shutdown begins.
	go func() {
		<-s4.done
		if !stopping.Load() {
			cancel(errors.New("console s4fs server stopped: " + path))
		}
		close(m.done)
	}()
	return m, nil
}

// close unmounts before joining the server, preserving ordinary-unmount errors
// even when a detach succeeds. The caller has contained every guest process.
func (m *consoleMount) close() error {
	// Unmount first so any dirty pages flush while the server is still live.
	err := unix.Unmount(m.path, 0)
	if err != nil {
		err = errors.Join(err, unix.Unmount(m.path, unix.MNT_DETACH))
	}
	if m.s4fs != nil {
		m.s4fs.Disconnect()
		<-m.done
		m.s4fs.srv.Close()
	} else if m.fs != nil {
		if err != nil {
			m.fs.Close()
		}
		<-m.done
	}
	if !m.stopDisconnect() {
		<-m.disconnected
	}
	return errors.Join(err, m.serveErr)
}
