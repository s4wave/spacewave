package v86_wazero

import (
	"bytes"
	"context"
	"testing"
)

// TestNE2KKeepsFramesForFullRing queues more frames than the receive ring holds
// and reads them as the Linux driver does. None may be lost or overwritten,
// since the network stack sends a TCP segment once.
func TestNE2KKeepsFramesForFullRing(t *testing.T) {
	// Start the adapter with the ring empty, as lib8390 leaves it.
	ctx := context.Background()
	_, dev := newNE2KTestDevice(t)
	dev.cr = 0
	dev.pstart, dev.pstop = ne2kStartRXPage, ne2kStopPage
	dev.boundary, dev.curpg = ne2kStopPage-1, ne2kStartRXPage

	// Queue frames that take two pages each.
	const count = 200
	for i := range count {
		frame := bytes.Repeat([]byte{byte(i)}, 400)
		copy(frame, dev.mac[:])
		dev.QueueInbound(frame)
	}

	// Read until the adapter has nothing more.
	var got []byte
	for range count {
		dev.DrainInbound(ctx)
		page := dev.boundary + 1
		if page == dev.pstop {
			page = dev.pstart
		}
		for page != dev.curpg {
			at := int(page) << 8
			got = append(got, dev.memory[at+20])
			page = dev.memory[at+1]
			dev.boundary = page - 1
			if page == dev.pstart {
				dev.boundary = dev.pstop - 1
			}
		}
	}

	// Compare the order.
	if len(got) != count {
		t.Fatalf("the driver read %d frames of %d", len(got), count)
	}
	for i, value := range got {
		if value != byte(i) {
			t.Fatalf("frame %d holds %d", i, value)
		}
	}
}

// TestSerialOutputKeepsTail checks that a long-running guest's console output
// takes bounded memory and ends with the latest bytes.
func TestSerialOutputKeepsTail(t *testing.T) {
	// Transmit 8 MiB.
	h := &HostRuntime{}
	for i := range 8 << 20 {
		h.serialLog.write(byte(i % 251))
	}

	// Keep the end of it.
	out := h.SerialOutput()
	if len(out) > 1<<20 || cap(h.serialLog.out) > 4<<20 {
		t.Fatalf("kept %d bytes in a buffer of %d", len(out), cap(h.serialLog.out))
	}
	if got, want := out[len(out)-1], byte((8<<20-1)%251); got != want {
		t.Fatalf("last byte = %d, want %d", got, want)
	}
}
