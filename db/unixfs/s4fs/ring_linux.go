//go:build linux

package unixfs_s4fs

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// s4fsIocRingSetup is _IOR('S', 1, __u64).
	s4fsIocRingSetup = 0x80085301
	// s4fsIocRingKick is _IO('S', 2).
	s4fsIocRingKick = 0x00005302
	// ringMagic matches S4FS_RING_MAGIC in s4fs_proto.h.
	ringMagic = 0x53345247
	// ringVersion matches S4FS_RING_VERSION in s4fs_proto.h.
	ringVersion = 2
	// ringSlots matches S4FS_RING_SLOTS in s4fs_proto.h.
	ringSlots = 32
	// ringMask is ringSlots - 1.
	ringMask = ringSlots - 1
	// ringFlagClosed matches S4FS_RING_FLAG_CLOSED in s4fs_proto.h.
	ringFlagClosed = 0x1
	// ringEpochOffset is the offset of epoch in struct s4fs_ring_hdr.
	ringEpochOffset = 56
	// ringHdrSize is sizeof(struct s4fs_ring_hdr).
	ringHdrSize = 64
	// ringCQOffset is the byte offset of cq[0] inside struct s4fs_ring.
	ringCQOffset = ringHdrSize + ringSlots*WireReqSize
)

// ServeOpenDevice serves kernel requests on an open /dev/s4fs through a ring in
// shared memory until ctx is canceled or the kernel closes the ring. It closes
// dev, which wakes every pending kernel caller with EIO per S4FSProtocol.tla.
func ServeOpenDevice(ctx context.Context, dev *os.File, srv *Server) error {
	// Have the kernel allocate the ring.
	defer func() {
		_ = dev.Close()
	}()
	var ringBytes uint64
	if err := deviceIoctl(dev, s4fsIocRingSetup, unsafe.Pointer(&ringBytes)); err != nil { //nolint:gosec // fixed ioctl pointer
		return err
	}
	minBytes := uint64(ringCQOffset + ringSlots*WireRespSize)
	if ringBytes < minBytes || ringBytes > 64<<20 {
		return errors.New("s4fs: unexpected ring size")
	}

	// Map the shared ring into userspace and verify header magic and layout.
	var ringMem []byte
	if err := withDeviceFD(dev, func(fd int) (err error) {
		ringMem, err = unix.Mmap(fd, 0, int(ringBytes), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED) //nolint:gosec // bounded above
		return err
	}); err != nil {
		return err
	}
	defer func() {
		_ = unix.Munmap(ringMem)
	}()
	if binary.LittleEndian.Uint32(ringMem[0:4]) != ringMagic ||
		binary.LittleEndian.Uint32(ringMem[4:8]) != ringVersion ||
		binary.LittleEndian.Uint32(ringMem[8:12]) != ringSlots {
		return errors.New("s4fs: ring header mismatch")
	}

	// Count changes of the tree in the ring, where the kernel reads the epoch.
	srv.changes.share((*uint64)(unsafe.Pointer(&ringMem[ringEpochOffset]))) //nolint:gosec // aligned mmap header field
	defer srv.changes.share(nil)

	// Create an epoll instance watching /dev/s4fs and a cancel eventfd.
	epfd, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		return err
	}
	defer func() {
		_ = unix.Close(epfd)
	}()
	evfd, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		return err
	}
	defer func() {
		_ = unix.Close(evfd)
	}()
	if err := withDeviceFD(dev, func(fd int) error { return addEpollFD(epfd, fd) }); err != nil {
		return err
	}
	if err := addEpollFD(epfd, evfd); err != nil {
		return err
	}

	// Wake epoll when ctx cancels, and end that before evfd closes.
	defer wakeOnCancel(ctx, evfd, dev)()

	// Run the batched submission/completion loop until disconnect or cancel.
	println("SPACEWAVE_OS_S4FS_RING slots=32")
	runRingLoop(ctx, epfd, dev, ringMem, srv)
	return nil
}

// withDeviceFD calls f with dev's descriptor. A concurrent Close takes effect once
// f returns, so the number cannot name another file meanwhile. After a Close it
// returns os.ErrClosed without calling f. f must not block.
func withDeviceFD(dev *os.File, f func(fd int) error) error {
	// Hold the descriptor open while f runs. This fails only for a closed file,
	// with an error that is not os.ErrClosed.
	conn, err := dev.SyscallConn()
	if err != nil {
		return err
	}
	var opErr error
	if err := conn.Control(func(fd uintptr) { opErr = f(int(fd)) }); err != nil { //nolint:gosec // Linux fd fits in int
		return os.ErrClosed
	}
	return opErr
}

// deviceIoctl issues the s4fs ioctl req on dev with arg, which may be nil.
func deviceIoctl(dev *os.File, req uintptr, arg unsafe.Pointer) error {
	// Report a zero errno as success.
	return withDeviceFD(dev, func(fd int) error {
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(arg)) //nolint:gosec // descriptor of an open file
		if errno != 0 {
			return errno
		}
		return nil
	})
}

// wakeOnCancel signals the eventfd evfd and closes dev once ctx is canceled.
// Closing dev wakes the kernel callers even while a request is still running. The
// returned function ends this. After it returns, nothing here uses evfd.
func wakeOnCancel(ctx context.Context, evfd int, dev *os.File) (stop func()) {
	// Signal and close once.
	woken := make(chan struct{})
	stopWake := context.AfterFunc(ctx, func() {
		// End the wait of epoll, then the kernel's.
		defer close(woken)
		var one [8]byte
		one[0] = 1
		_, _ = unix.Write(evfd, one[:])
		_ = dev.Close()
	})

	// Wait for a wake that began.
	return func() {
		if !stopWake() {
			<-woken
		}
	}
}

// addEpollFD registers fd for EPOLLIN on epfd.
func addEpollFD(epfd, fd int) error {
	// Register the descriptor with edge-neutral level-triggered readability.
	ev := unix.EpollEvent{
		Events: unix.EPOLLIN,
		Fd:     int32(fd), //nolint:gosec // Linux file descriptor fits in int32
	}
	return unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, fd, &ev)
}

// runRingLoop drains SQ batches from ringMem, dispatches them to srv, writes CQ
// entries, and issues one S4FS_IOC_RING_KICK ioctl per completed batch.
func runRingLoop(ctx context.Context, epfd int, dev *os.File, ringMem []byte, srv *Server) {
	// Obtain atomic pointers to the shared ring header indices.
	flagsPtr := (*uint32)(unsafe.Pointer(&ringMem[12]))  //nolint:gosec // aligned mmap header field
	sqHeadPtr := (*uint32)(unsafe.Pointer(&ringMem[24])) //nolint:gosec // aligned mmap header field
	sqTailPtr := (*uint32)(unsafe.Pointer(&ringMem[28])) //nolint:gosec // aligned mmap header field
	cqTailPtr := (*uint32)(unsafe.Pointer(&ringMem[36])) //nolint:gosec // aligned mmap header field

	// Wait on epoll and drain every pending submission batch.
	var events [4]unix.EpollEvent
	for ctx.Err() == nil {
		if atomic.LoadUint32(flagsPtr)&ringFlagClosed != 0 {
			return
		}
		sqHead := atomic.LoadUint32(sqHeadPtr)
		sqTail := atomic.LoadUint32(sqTailPtr)
		if sqHead == sqTail {
			_, err := unix.EpollWait(epfd, events[:], -1)
			if err != nil && !errors.Is(err, unix.EINTR) {
				return
			}
			continue
		}

		// Decode all queued requests in the current batch and release SQ slots.
		// A frame with an invalid field decodes to no operation, which the server
		// refuses, so its caller gets an answer.
		count := min(int(sqTail-sqHead), ringSlots)
		reqs := make([]Request, count)
		for i := range reqs {
			slot := (sqHead + uint32(i)) & ringMask //nolint:gosec // i < ringSlots
			off := ringHdrSize + int(slot)*WireReqSize
			reqs[i], _ = DecodeWireRequest(ringMem[off : off+WireReqSize])
		}
		atomic.StoreUint32(sqHeadPtr, sqHead+uint32(count)) //nolint:gosec // count <= ringSlots

		// Execute the batch inline for 1 request or concurrently for >1.
		resps := handleRingBatch(ctx, srv, reqs)

		// Write all responses into the CQ ring and kick the kernel once.
		cqTail := atomic.LoadUint32(cqTailPtr)
		written := uint32(0)
		for _, resp := range resps {
			slot := (cqTail + written) & ringMask
			off := ringCQOffset + int(slot)*WireRespSize
			if EncodeWireResponse(ringMem[off:off+WireRespSize], resp) == nil {
				written++
			}
		}
		if written > 0 {
			atomic.StoreUint32(cqTailPtr, cqTail+written)
			if err := deviceIoctl(dev, s4fsIocRingKick, nil); err != nil {
				return
			}
		}
	}
}

// handleRingBatch executes a batch of requests against srv, running concurrently
// when more than one request arrived in the same ring wakeup.
func handleRingBatch(ctx context.Context, srv *Server, reqs []Request) []Response {
	// Fast path for single-request wakeups avoids goroutine scheduling overhead.
	if len(reqs) == 0 {
		return nil
	}
	if len(reqs) == 1 {
		srv.SyncGeneration(reqs[0].Gen)
		return []Response{srv.Handle(ctx, reqs[0])}
	}

	// Dispatch multi-request batches concurrently across worker goroutines.
	resps := make([]Response, len(reqs))
	var wg sync.WaitGroup
	for i, req := range reqs {
		wg.Go(func() {
			srv.SyncGeneration(req.Gen)
			resps[i] = srv.Handle(ctx, req)
		})
	}
	wg.Wait()
	return resps
}
