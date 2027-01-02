//go:build !js || goscript

package kernel

import (
	"context"
	"encoding/binary"
	"math"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// TestMemFileSizeLimit checks an in-memory file refuses a size its host's
// memory cannot hold, whether by truncate or by a write far past its end.
func TestMemFileSizeLimit(t *testing.T) {
	// Resize past the limit.
	p, _ := fsTestProcess()
	ctx := context.Background()
	fd, node := openTestFile(p, "f", []byte("abc"))
	for _, size := range []int64{1 << 50, math.MaxInt64} {
		if res := p.truncateNode(ctx, node, size); res != negErrno(EFBIG) {
			t.Errorf("truncate to %d = %#x, want EFBIG", size, res)
		}
		if _, res := p.kernel.writeNodeBytes(p.fds[fd], size, []byte("x")); res != negErrno(EFBIG) {
			t.Errorf("write at %d = %#x, want EFBIG", size, res)
		}
	}

	// The file is as it was.
	if got := readGuestFile(p, "/tmp/f"); got != "abc" {
		t.Errorf("the file holds %q, want abc", got)
	}
}

// TestReadAllocatesWhatItHolds checks a read or sendfile of a small file costs
// what the guest can take, not the count it asks for.
func TestReadAllocatesWhatItHolds(t *testing.T) {
	// Ask for 256 MiB of a root filesystem file of four bytes.
	p, mem := newWASITestProcess(t)
	ctx := context.Background()
	const count = 256 << 20
	out, _ := openTestFile(p, "out", nil)
	in := wasiTestOpen(t, p, mem, "/etc/message", 0)
	for _, tc := range []struct {
		name string
		call func() uint64
	}{
		{"read", func() uint64 { return p.sysRead(ctx, in, 256, count) }},
		{"sendfile", func() uint64 {
			p.fds[in].offset = 0
			return p.sysSendfile(ctx, out, in, 0, count)
		}},
	} {
		// Measure the call.
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		res := tc.call()
		runtime.ReadMemStats(&after)
		if want := uint64(len("hello from wasi\n")); res != want {
			t.Errorf("%s = %#x, want %d", tc.name, res, want)
		}
		if got := after.TotalAlloc - before.TotalAlloc; got > 16<<20 {
			t.Errorf("%s allocated %d bytes for a small file", tc.name, got)
		}
	}
}

// TestTimevalSaturates checks a timeval past the range of a duration is a long
// wait, not one that has passed.
func TestTimevalSaturates(t *testing.T) {
	mem := newMemMemory(64)
	for _, sec := range []uint64{1 << 33, 1 << 34, 1 << 40, math.MaxInt64} {
		mem.WriteUint64Le(0, sec)
		mem.WriteUint64Le(8, 999999)
		if d, errno := readTimeval(mem, 0); errno != 0 || d < 100*365*24*time.Hour {
			t.Errorf("%d seconds read as %v, errno %d", sec, d, errno)
		}
	}
}

// TestReadDirFillsBuffer checks a listing larger than the buffer fills it, and
// that a guest reading as wasi-libc does, until a buffer is not full, gets
// every entry once.
func TestReadDirFillsBuffer(t *testing.T) {
	// Fill a directory.
	p, mem := newWASITestProcess(t)
	const files = 300
	for i := range files {
		openTestFile(p, "file-"+strconv.Itoa(i), nil)
	}
	fd := wasiTestOpen(t, p, mem, "/tmp", wasiOflagsDirectory)

	// List it through a small buffer, dropping an entry the buffer cuts off.
	const bufPtr, bufLen, usedPtr = 1024, 512, 512
	names := make(map[string]int)
	cookie, full := uint64(0), true
	for full {
		if errno := p.wasiFDReadDir(context.Background(), mem, fd, bufPtr, bufLen, cookie, usedPtr); errno != wasiErrnoSuccess {
			t.Fatalf("fd_readdir: errno %d", errno)
		}
		used, _ := mem.ReadUint32Le(usedPtr)
		buf, _ := mem.Read(bufPtr, used)
		full = used == bufLen
		for len(buf) >= wasiDirentHeaderSize {
			size := wasiDirentHeaderSize + int(binary.LittleEndian.Uint32(buf[16:]))
			if size > len(buf) {
				break
			}
			names[string(buf[wasiDirentHeaderSize:size])]++
			cookie = binary.LittleEndian.Uint64(buf)
			buf = buf[size:]
		}
	}

	// Check every file came once.
	for i := range files {
		if name := "file-" + strconv.Itoa(i); names[name] != 1 {
			t.Fatalf("listed %d names, %s %d times, want %d names once each", len(names), name, names[name], files)
		}
	}
}

// TestWASIErrnoValues checks the errnos the WASI specification numbers apart
// from Linux reach a guest as it numbers them.
func TestWASIErrnoValues(t *testing.T) {
	for errno, want := range map[uint32]uint32{EFBIG: 22, EMSGSIZE: 35, ENOPROTOOPT: 50, ENOSPC: 51, EXDEV: 75} {
		if got := wasiErrno(errno); got != want {
			t.Errorf("Linux errno %d = WASI %d, want %d", errno, got, want)
		}
	}
}
