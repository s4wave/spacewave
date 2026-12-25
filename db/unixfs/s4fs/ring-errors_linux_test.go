//go:build linux

package unixfs_s4fs

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// answerRing answers each request on dev's ring with the header of answer until
// dev closes. It sends error codes that Server cannot.
func answerRing(dev *os.File, answer func(req Request) (resp Response, code int32)) error {
	// Map the ring.
	var size uint64
	if err := deviceIoctl(dev, s4fsIocRingSetup, unsafe.Pointer(&size)); err != nil {
		return err
	}
	var ring []byte
	if err := withDeviceFD(dev, func(fd int) (err error) {
		ring, err = unix.Mmap(fd, 0, int(size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
		return err
	}); err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(ring) }()
	word := func(at int) *uint32 { return (*uint32)(unsafe.Pointer(&ring[at])) }

	// Answer one request at a time.
	conn, err := dev.SyscallConn()
	if err != nil {
		return err
	}
	for {
		// Wait for one.
		if err := conn.Read(func(uintptr) bool { return atomic.LoadUint32(word(24)) != atomic.LoadUint32(word(28)) }); err != nil {
			if errors.Is(withDeviceFD(dev, func(int) error { return nil }), os.ErrClosed) {
				return nil
			}
			return err
		}
		head := atomic.LoadUint32(word(24))
		at := ringHdrSize + int(head&ringMask)*WireReqSize
		req, err := DecodeWireRequest(ring[at : at+WireReqSize])
		if err != nil {
			return err
		}
		atomic.StoreUint32(word(24), head+1)

		// Put the raw code in its reply.
		resp, code := answer(req)
		resp.ID, resp.Gen = req.ID, req.Gen
		tail := atomic.LoadUint32(word(36))
		at = ringCQOffset + int(tail&ringMask)*WireRespSize
		if err := EncodeWireResponse(ring[at:at+WireRespSize], resp); err != nil {
			return err
		}
		binary.LittleEndian.PutUint32(ring[at+16:at+20], uint32(code))
		atomic.StoreUint32(word(36), tail+1)
		if err := deviceIoctl(dev, s4fsIocRingKick, nil); err != nil && !errors.Is(err, os.ErrClosed) {
			return err
		}
	}
}

// TestKernelRefusesUnknownErrors has a server answer lookups with codes that are no
// errors of the kernel. Each must fail, since only 0 says that a request worked.
// It needs root and the s4fs kernel module.
func TestKernelRefusesUnknownErrors(t *testing.T) {
	// Answer a lookup with the code the name spells.
	dev, err := os.OpenFile("/dev/s4fs", os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Skip(err)
	}
	if os.Geteuid() != 0 {
		_ = dev.Close()
		t.Skip("mounting s4fs requires root")
	}
	target := t.TempDir()
	if err := withDeviceFD(dev, func(fd int) error {
		return unix.Mount("s4fs", target, "s4fs", 0, "fd="+strconv.Itoa(fd))
	}); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		served <- answerRing(dev, func(req Request) (Response, int32) {
			if req.Op != OpLookup {
				return Response{Inode: 1, Mode: fs.ModeDir | 0o755}, 0
			}
			code, _ := strconv.ParseInt(req.Name, 10, 32)
			return Response{Inode: 2, Mode: 0o644}, int32(code)
		})
	}()
	t.Cleanup(func() {
		if err := errors.Join(unix.Unmount(target, unix.MNT_DETACH), dev.Close(), <-served); err != nil {
			t.Error(err)
		}
	})

	// Look each up. Go itself takes the last code, maxErrno, for a success.
	for code, want := range map[int32]error{
		0: nil, 13: unix.EACCES, maxErrno - 1: unix.Errno(maxErrno - 1),
		maxErrno + 1: unix.EIO, 1<<31 - 1: unix.EIO, -1: unix.EIO, -5: unix.EIO, -1 << 31: unix.EIO,
	} {
		if _, err := os.Stat(filepath.Join(target, strconv.Itoa(int(code)))); !errors.Is(err, want) {
			t.Errorf("code %d: %v, want %v", code, err, want)
		}
	}
}
