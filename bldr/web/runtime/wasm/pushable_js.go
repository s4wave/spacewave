//go:build js

package web_runtime_wasm

import (
	"io"
	"sync/atomic"
	"syscall/js"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/util/jsbuf"
)

// PushablePacketWriter is a PacketWriter which writes packets to a Pushable<Uint8Array>.
type PushablePacketWriter struct {
	// closed indicates whether the writer already ended the pushable.
	closed atomic.Bool
	// pushable is the JS Pushable<Uint8Array> sink.
	pushable js.Value
}

// NewPushablePacketWriter creates a new PushablePacketWriter.
func NewPushablePacketWriter(pushable js.Value) *PushablePacketWriter {
	return &PushablePacketWriter{pushable: pushable}
}

// WritePacket writes a packet to the remote.
func (w *PushablePacketWriter) WritePacket(pkt *srpc.Packet) error {
	// Reject writes after close.
	if w.closed.Load() {
		return io.ErrClosedPipe
	}

	// Marshal the packet and delegate the write.
	data, err := pkt.MarshalVT()
	if err != nil {
		return err
	}

	return w.WritePacketData(data)
}

// WritePacketData writes marshaled packet data to the remote.
func (w *PushablePacketWriter) WritePacketData(data []byte) error {
	// Reject writes after close.
	if w.closed.Load() {
		return io.ErrClosedPipe
	}

	// Push a JS-owned copy of the data directly into the sink.
	arr, err := jsbuf.CopyBytesToJS(data)
	if err != nil {
		return err
	}
	w.pushable.Get("push").Invoke(arr)
	return nil
}

// Close closes the writer.
func (w *PushablePacketWriter) Close() error {
	if !w.closed.Swap(true) {
		w.pushable.Get("end").Invoke()
	}
	return nil
}

// _ is a type assertion
var _ srpc.PacketWriter = (*PushablePacketWriter)(nil)
