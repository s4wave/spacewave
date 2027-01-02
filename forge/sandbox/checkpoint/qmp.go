package forge_sandbox_checkpoint

import (
	"context"
	"net"
	"os"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"golang.org/x/sync/errgroup"
)

// QMPSnapshotStream pipes QEMU QMP live migration streams ("unix:<path>")
// directly into and out of content-addressed chunked zstd Hydra blocks without
// materializing intermediate snapshot files on host disk.
type QMPSnapshotStream struct {
	// Store is the Hydra block store backing chunked RAM blocks.
	Store block.StoreOps
	// ChunkSize overrides DefaultRAMChunkSize when positive.
	ChunkSize int
}

// NewQMPSnapshotStream constructs a QMPSnapshotStream for store and chunkSize.
func NewQMPSnapshotStream(store block.StoreOps, chunkSize int) *QMPSnapshotStream {
	return &QMPSnapshotStream{
		Store:     store,
		ChunkSize: chunkSize,
	}
}

// Capture listens on sockPath, invokes triggerMigrate with "unix:"+sockPath so
// QEMU streams its migration payload to the socket, and pipes the accepted
// connection directly into WriteRAMStream.
func (q *QMPSnapshotStream) Capture(
	ctx context.Context,
	sockPath string,
	triggerMigrate func(ctx context.Context, uri string) error,
) (*RAMWriteStats, error) {
	// Validate required socket path, store, and trigger callback.
	if q == nil || q.Store == nil {
		return nil, errors.New("sandbox checkpoint: QMP snapshot stream requires a block store")
	}
	if sockPath == "" {
		return nil, errors.New("sandbox checkpoint: QMP migration socket path is required")
	}
	if triggerMigrate == nil {
		return nil, errors.New("sandbox checkpoint: QMP migrate trigger callback is required")
	}

	// Bind a fresh Unix domain socket listener and clean it up on exit.
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, errors.Wrap(err, "listen QMP migration socket")
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	// Run QEMU's migrate trigger alongside accepting and streaming the payload,
	// closing the listener if either ctx or the sibling goroutine cancels egCtx.
	var stats *RAMWriteStats
	eg, egCtx := errgroup.WithContext(ctx)
	stopWatch := context.AfterFunc(egCtx, func() {
		_ = ln.Close()
	})
	defer stopWatch()
	eg.Go(func() error {
		// Accept the outgoing QEMU migration socket and stream into Hydra.
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return errors.Wrap(acceptErr, "accept QMP migration stream")
		}
		defer conn.Close()

		// Close the connection when the sibling fails or ctx ends, which ends a
		// read from a QEMU that stopped sending.
		stopConn := context.AfterFunc(egCtx, func() { _ = conn.Close() })
		defer stopConn()
		s, writeErr := WriteRAMStream(egCtx, conn, q.Store, q.ChunkSize)
		if writeErr != nil {
			return writeErr
		}
		stats = s
		return nil
	})
	eg.Go(func() error {
		return triggerMigrate(egCtx, "unix:"+sockPath)
	})
	if err := eg.Wait(); err != nil {
		return nil, err
	}
	return stats, nil
}

// Restore listens on sockPath, invokes triggerIncoming with "unix:"+sockPath
// so QEMU connects to receive incoming migration state, and streams the
// decompressed RAM blocks from manifest directly into the connection.
func (q *QMPSnapshotStream) Restore(
	ctx context.Context,
	manifest *VmStateManifest,
	sockPath string,
	triggerIncoming func(ctx context.Context, uri string) error,
) (uint64, error) {
	// Validate required manifest, socket path, store, and trigger callback.
	if q == nil || q.Store == nil {
		return 0, errors.New("sandbox checkpoint: QMP snapshot stream requires a block store")
	}
	if manifest == nil {
		return 0, errors.Wrap(ErrRAMManifestInvalid, "manifest is nil")
	}
	if sockPath == "" {
		return 0, errors.New("sandbox checkpoint: QMP migration socket path is required")
	}
	if triggerIncoming == nil {
		return 0, errors.New("sandbox checkpoint: QMP incoming trigger callback is required")
	}

	// Bind a fresh Unix domain socket listener and clean it up on exit.
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return 0, errors.Wrap(err, "listen QMP restore socket")
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	// Trigger QEMU incoming migration alongside streaming chunks to it, closing
	// the listener if either ctx or the sibling goroutine cancels egCtx.
	var written uint64
	eg, egCtx := errgroup.WithContext(ctx)
	stopWatch := context.AfterFunc(egCtx, func() {
		_ = ln.Close()
	})
	defer stopWatch()
	eg.Go(func() error {
		// Accept the incoming QEMU restore socket and stream chunks out of Hydra.
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return errors.Wrap(acceptErr, "accept QMP restore stream")
		}
		defer conn.Close()

		// Close the connection when the sibling fails or ctx ends, which ends a
		// write to a QEMU that stopped reading.
		stopConn := context.AfterFunc(egCtx, func() { _ = conn.Close() })
		defer stopConn()
		n, readErr := ReadRAMStream(egCtx, manifest, q.Store, conn)
		if readErr != nil {
			return readErr
		}
		written = n
		return nil
	})
	eg.Go(func() error {
		return triggerIncoming(egCtx, "unix:"+sockPath)
	})
	if err := eg.Wait(); err != nil {
		return written, err
	}
	return written, nil
}
