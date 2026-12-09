package sandbox_kvmqemu

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_overlay "github.com/s4wave/spacewave/db/unixfs/overlay"
	"github.com/s4wave/spacewave/db/unixfs/plan9fs"
)

// Plan9Bridge serves a UnixFS root cursor (wrapped in a writable CoW
// OverlayFSCursor when upperCursor is provided) over a private Unix domain
// socket using db/unixfs/plan9fs for stock Linux kernel guests.
type Plan9Bridge struct {
	// socketPath is the Unix domain socket path bound by ln.
	socketPath string
	// ln accepts connections from QEMU's virtio-serial/9p proxy.
	ln net.Listener
	// srv is the 9P2000.L filesystem server backed by rootHandle.
	srv *plan9fs.Server
	// rootHandle owns the UnixFS handle released on Close.
	rootHandle *unixfs.FSHandle
	// cancel stops all active server goroutines.
	cancel context.CancelFunc
	// wg waits for active server goroutines to finish before releasing fids.
	wg sync.WaitGroup
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
}

// StartPlan9Bridge binds socketPath and serves rootCursor (with optional
// writable CoW upperCursor) via db/unixfs/plan9fs until Close is called.
func StartPlan9Bridge(
	ctx context.Context,
	socketPath string,
	rootCursor unixfs.FSCursor,
	upperCursor unixfs.FSCursor,
) (*Plan9Bridge, error) {
	// Wrap the root cursor in an OverlayFSCursor when a writable upper is given.
	if rootCursor == nil {
		return nil, errors.New("plan9-bridge: root cursor is required")
	}
	activeCursor := rootCursor
	if upperCursor != nil {
		activeCursor = unixfs_overlay.NewOverlayFSCursor(rootCursor, upperCursor)
	}
	handle, err := unixfs.NewFSHandle(activeCursor)
	if err != nil {
		return nil, errors.Wrap(err, "plan9-bridge: create root FSHandle")
	}

	// Listen on the private Unix domain socket with owner-only permissions.
	_ = os.Remove(socketPath)
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		handle.Release()
		return nil, errors.Wrap(err, "plan9-bridge: listen unix socket")
	}
	_ = os.Chmod(socketPath, 0o600)

	// Serve 9P2000.L connections in the background until canceled or closed.
	srvCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	b := &Plan9Bridge{
		socketPath: socketPath,
		ln:         ln,
		srv:        plan9fs.NewServer(handle),
		rootHandle: handle,
		cancel:     cancel,
	}
	b.wg.Add(1)
	go b.acceptLoop(srvCtx)
	return b, nil
}

// acceptLoop accepts connections and serves 9P2000.L frames on each one.
func (b *Plan9Bridge) acceptLoop(ctx context.Context) {
	defer b.wg.Done()
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.wg.Add(1)
		go func() {
			// Close conn immediately on context cancellation so ReadMessage never blocks.
			defer b.wg.Done()
			stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stopClose()
			defer conn.Close()
			_ = b.srv.Serve(ctx, &connPlan9Transport{conn: conn})
		}()
	}
}

// Close stops accepting connections, waits for active 9P sessions to exit,
// releases all fids and the root FSHandle, and removes socketPath.
func (b *Plan9Bridge) Close() error {
	if b == nil {
		return nil
	}
	var err error
	b.closeOnce.Do(func() {
		// Stop accepting connections, wait for active sessions, and release handles.
		b.cancel()
		err = b.ln.Close()
		b.wg.Wait()
		b.srv.ReleaseAll()
		b.rootHandle.Release()
		_ = os.Remove(b.socketPath)
	})
	return err
}

// connPlan9Transport frames 9P2000.L messages (4-byte little-endian total size
// prefix) over a net.Conn.
type connPlan9Transport struct {
	// conn is the underlying stream connection.
	conn net.Conn
}

// ReadMessage reads one complete length-prefixed 9P2000.L message from conn.
func (t *connPlan9Transport) ReadMessage(ctx context.Context) ([]byte, error) {
	// Read and validate the 4-byte little-endian total frame length.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(t.conn, hdr[:]); err != nil {
		return nil, err
	}
	size := binary.LittleEndian.Uint32(hdr[:])
	if size < 7 || size > 16<<20 {
		return nil, errors.Errorf("plan9-bridge: invalid 9p message size %d", size)
	}

	// Read the remaining message body bytes into a complete 9P frame buffer.
	msg := make([]byte, size)
	copy(msg[:4], hdr[:])
	if _, err := io.ReadFull(t.conn, msg[4:]); err != nil {
		return nil, err
	}
	return msg, nil
}

// WriteMessage writes one complete 9P2000.L response message to conn.
func (t *connPlan9Transport) WriteMessage(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := t.conn.Write(data)
	return err
}

// _ is a type assertion.
var _ plan9fs.Transport = (*connPlan9Transport)(nil)
