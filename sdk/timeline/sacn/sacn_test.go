package s4wave_timeline_sacn

import (
	"encoding/binary"
	"net"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

// TestDataPacketRoundtrip verifies the E1.31 data packet layout and that
// UnmarshalBinary inverts MarshalBinary.
func TestDataPacketRoundtrip(t *testing.T) {
	// Encode a full-universe packet with distinctive slots.
	slots := make([]byte, MaxSlots)
	for i := range slots {
		slots[i] = byte(i * 7)
	}
	pkt := &DataPacket{
		CID:        [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		SourceName: "test source",
		Priority:   150,
		Sequence:   42,
		Options:    OptionPreview,
		Universe:   0x0102,
		Slots:      slots,
	}
	b, err := pkt.MarshalBinary()
	assert.NilError(t, err)

	// Check the total size, PDU lengths, vectors, and start code.
	assert.Equal(t, len(b), headerSize+MaxSlots)
	assert.Equal(t, binary.BigEndian.Uint16(b[16:]), uint16(flagsHigh|(len(b)-16)))
	assert.Equal(t, binary.BigEndian.Uint16(b[38:]), uint16(flagsHigh|(len(b)-38)))
	assert.Equal(t, binary.BigEndian.Uint16(b[115:]), uint16(flagsHigh|(len(b)-115)))

	// Check the layer vectors, address type, and null start code.
	assert.Equal(t, binary.BigEndian.Uint32(b[18:]), uint32(vectorRootData))
	assert.Equal(t, binary.BigEndian.Uint32(b[40:]), uint32(vectorFramingData))
	assert.Equal(t, b[117], byte(vectorDMPSetProperty))
	assert.Equal(t, b[118], byte(dmpAddressType))
	assert.Equal(t, b[125], byte(0))

	// Decode the packet and compare every field.
	var got DataPacket
	assert.NilError(t, got.UnmarshalBinary(b))
	assert.DeepEqual(t, got, *pkt)

	// Reject a corrupted identifier and an out-of-range universe.
	bad := append([]byte(nil), b...)
	bad[4] = 'X'
	assert.Assert(t, got.UnmarshalBinary(bad) != nil)
	_, err = (&DataPacket{Universe: 64000}).MarshalBinary()
	assert.Assert(t, err != nil)
	assert.Equal(t, MulticastAddr(0x0102).String(), "239.255.1.2:5568")
}

// TestSenderLoopbackSequence verifies that a Sender numbers packets per
// universe and that the loopback transport delivers copies.
func TestSenderLoopbackSequence(t *testing.T) {
	// Build a Sender on a loopback transport with default name and priority.
	ctx := t.Context()
	lb := NewLoopbackTransport(8)
	snd, err := NewSender(lb, [16]byte{9}, "", 0)
	assert.NilError(t, err)

	// Send two frames on universe 1 and one on universe 2.
	slots := []byte{10, 20, 30}
	assert.NilError(t, snd.Send(ctx, 1, slots, 0))
	slots[0] = 11
	assert.NilError(t, snd.Send(ctx, 1, slots, 0))
	assert.NilError(t, snd.Send(ctx, 2, slots, 0))

	// Decode the deliveries and check sequence, defaults, and slot copies.
	var seqs []uint8
	for range 3 {
		lp := <-lb.Packets()
		var pkt DataPacket
		assert.NilError(t, pkt.UnmarshalBinary(lp.Data))
		assert.Equal(t, pkt.Universe, lp.Universe)
		assert.Equal(t, pkt.SourceName, DefaultSourceName)
		assert.Equal(t, pkt.Priority, DefaultPriority)
		seqs = append(seqs, pkt.Sequence)
		if len(seqs) == 1 {
			assert.Equal(t, pkt.Slots[0], byte(10))
		}
	}
	assert.DeepEqual(t, seqs, []uint8{0, 1, 0})
}

// TestUDPTransport verifies that a UDPTransport delivers E1.31 packets to a
// unicast destination.
func TestUDPTransport(t *testing.T) {
	// Listen for sACN on a loopback UDP socket.
	rx, err := net.ListenPacket("udp4", "127.0.0.1:0")
	assert.NilError(t, err)
	defer rx.Close()

	// Send one universe through a UDP transport aimed at the socket.
	tx, err := ListenUDPTransport(rx.LocalAddr().String())
	assert.NilError(t, err)
	defer tx.Close()
	snd, err := NewSender(tx, [16]byte{1}, "udp", 0)
	assert.NilError(t, err)
	assert.NilError(t, snd.Send(t.Context(), 7, []byte{1, 2, 3}, 0))

	// Receive and decode the packet.
	buf := make([]byte, 1024)
	assert.NilError(t, rx.SetReadDeadline(time.Now().Add(5*time.Second)))
	n, _, err := rx.ReadFrom(buf)
	assert.NilError(t, err)
	var pkt DataPacket
	assert.NilError(t, pkt.UnmarshalBinary(buf[:n]))
	assert.Equal(t, pkt.Universe, uint16(7))
	assert.DeepEqual(t, pkt.Slots, []byte{1, 2, 3})
}
