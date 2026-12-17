// Package device defines the storage device a browser volume engine writes
// through, with memory and file implementations.
//
// A device holds named files addressed by byte offset. It orders every call
// and makes them durable only at a flush: a crash keeps every call before the
// last completed flush and may keep, drop, or tear any later write, truncate,
// or remove.
package device

import (
	"context"
	"strings"

	"github.com/pkg/errors"
)

// ErrShortRead reports a read range that extends past the end of its file.
var ErrShortRead = errors.New("read past end of file")

// ErrHeld reports a device that another opener holds open. A device has one
// opener at a time, which is the only writer of its files.
var ErrHeld = errors.New("device is held by another opener")

// Write is one positional write.
type Write struct {
	// Name is the file to write, created when absent.
	Name string
	// Offset is the byte offset of the first written byte. Writing past the
	// end extends the file, zero filling any gap.
	Offset int64
	// Data holds the bytes to write. The device does not retain it.
	Data []byte
}

// Read is one positional read.
type Read struct {
	// Name is the file to read.
	Name string
	// Offset is the byte offset of the first byte to read.
	Offset int64
	// Data receives len(Data) bytes.
	Data []byte
}

// File describes one file on a device.
type File struct {
	// Name is the file name.
	Name string
	// Size is the file length in bytes.
	Size int64
}

// Device is a flat namespace of files with batched positional I/O. Every
// method is one device round trip, and calls apply in the order they return.
//
// Every method is safe for concurrent use, and Read in particular is called
// concurrently: a Handle lets any number of its readers reach Read together.
// An implementation may serialize the calls on its own lock, but it must not
// require its caller to do so, and it must not hold a Read waiting for another
// concurrent Read to return, since a caller may wait on both. Each call is
// atomic with respect to the others: a Read that overlaps a Write, Truncate or
// Remove sees the file before or after that call, never part of it. Distinct
// Read calls never share a Data buffer.
type Device interface {
	// Write applies writes in order. With flush set it returns once every
	// earlier call on the device, including these writes, is durable.
	Write(ctx context.Context, writes []Write, flush bool) error
	// Read fills every read. A range past the end of its file, or of a
	// missing file, fails with ErrShortRead. Read may run concurrently with
	// other Read calls, and it changes no state a later call can observe.
	Read(ctx context.Context, reads []Read) error
	// Truncate sets a file's length, zero filling when it grows.
	Truncate(ctx context.Context, name string, size int64) error
	// Remove deletes files. A missing file is not an error.
	Remove(ctx context.Context, names []string) error
	// List returns every file.
	List(ctx context.Context) ([]File, error)
}

// AtomicFlusher is a Device that persists calls only at a flush, and each
// flush keeps every call since the previous flush or none of them. A record
// that depends on earlier unflushed calls needs no barrier flush before it:
// one flush persists both or neither.
type AtomicFlusher interface {
	Device
	// FlushesAtomically reports whether every flush is atomic.
	FlushesAtomically() bool
}

// ValidName checks that name is a non-empty flat file name.
func ValidName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return errors.Errorf("invalid device file name %q", name)
	}
	return nil
}
