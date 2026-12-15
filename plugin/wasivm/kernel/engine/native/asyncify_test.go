package native

import (
	"context"
	"testing"

	"github.com/pkg/errors"
	"github.com/tetratelabs/wazero"
)

// unwindGuest returns a module with one page of memory and Asyncify exports
// that do nothing, so a test plays the guest's part by writing the header of
// the unwind region itself.
func unwindGuest() []byte {
	// Declare the exports: the memory and the four functions.
	export := func(name string, kind, index byte) []byte {
		return append(append([]byte{byte(len(name))}, name...), kind, index)
	}
	exports := []byte{5}
	exports = append(exports, export("memory", 2, 0)...)
	exports = append(exports, export("asyncify_start_unwind", 0, 0)...)
	exports = append(exports, export("asyncify_stop_unwind", 0, 1)...)
	exports = append(exports, export("asyncify_start_rewind", 0, 2)...)
	exports = append(exports, export("asyncify_stop_rewind", 0, 3)...)

	// Assemble the sections around them.
	section := func(id byte, payload ...byte) []byte {
		return append([]byte{id, byte(len(payload))}, payload...)
	}
	bin := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	bin = append(bin, section(1, 2, 0x60, 1, 0x7f, 0, 0x60, 0, 0)...)
	bin = append(bin, section(3, 4, 0, 1, 0, 1)...)
	bin = append(bin, section(5, 1, 0, 1)...)
	bin = append(bin, section(7, exports...)...)
	bin = append(bin, section(10, 4, 2, 0, 0x0b, 2, 0, 0x0b, 2, 0, 0x0b, 2, 0, 0x0b)...)
	return bin
}

// TestThreadUnwindBounds checks that the engine takes an unwound stack only
// from inside the unwind region and loads one only when it fits: the guest
// writes the stack's end, and memory outside the region is the guest's own.
func TestThreadUnwindBounds(t *testing.T) {
	// Attach an unwinder to a guest that leaves the region to the test.
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	mod, err := rt.Instantiate(ctx, unwindGuest())
	if err != nil {
		t.Fatal(err)
	}
	u, err := attachUnwinder(mod)
	if err != nil || u == nil {
		t.Fatalf("attach unwinder: %v, %v", u, err)
	}

	// Leave guest memory past the region's end.
	limit := u.base + unwindPages*pageSize
	if _, ok := u.mem.Grow(1); !ok {
		t.Fatal("grow the guest's memory past the region")
	}

	// An unwind starts from an empty region, whatever the last one left.
	u.mem.WriteUint32Le(u.base, limit)
	if err := u.startUnwind(ctx); err != nil {
		t.Fatal(err)
	}
	if end, _ := u.mem.ReadUint32Le(u.base); end != u.base+unwindHeader {
		t.Fatalf("unwind started at %#x, want %#x", end, u.base+unwindHeader)
	}

	// A stack that ends inside the region is copied out.
	u.mem.WriteUint32Le(u.base, u.base+unwindHeader+3)
	u.mem.Write(u.base+unwindHeader, []byte("abc"))
	stack, err := u.stopUnwind(ctx)
	if err != nil || string(stack) != "abc" {
		t.Fatalf("stop unwind = %q, %v", stack, err)
	}

	// An end before the stack's start, past the region or past the memory
	// is refused.
	for _, end := range []uint32{0, u.base, u.base + unwindHeader - 1, limit + 1, ^uint32(0)} {
		u.mem.WriteUint32Le(u.base, end)
		if _, err := u.stopUnwind(ctx); !errors.Is(err, errUnwindBounds) {
			t.Fatalf("stop unwind with end %#x = %v, want %v", end, err, errUnwindBounds)
		}
	}

	// A stack that fills the region is loaded, and a longer one refused.
	full := make([]byte, unwindPages*pageSize-unwindHeader)
	if err := u.startRewind(ctx, full); err != nil {
		t.Fatal(err)
	}
	if end, _ := u.mem.ReadUint32Le(u.base); end != limit {
		t.Fatalf("rewind header ends at %#x, want %#x", end, limit)
	}
	if err := u.startRewind(ctx, append(full, 0)); !errors.Is(err, errUnwindBounds) {
		t.Fatalf("rewind of an oversized stack = %v, want %v", err, errUnwindBounds)
	}
}
