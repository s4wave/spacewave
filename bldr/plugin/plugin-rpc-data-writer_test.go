package bldr_plugin

import (
	"bytes"
	"testing"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
)

// frameRecorder is an RpcStream that records the encoding of each message
// sent on it.
type frameRecorder struct {
	rpcstream.RpcStream
	// frames are the encoded messages in send order.
	frames [][]byte
}

// MsgSend records the encoding of msg.
func (r *frameRecorder) MsgSend(msg srpc.Message) error {
	// Encode the message as the transport would and keep the frame.
	data, err := msg.MarshalVT()
	if err != nil {
		return err
	}
	r.frames = append(r.frames, data)
	return nil
}

// TestPluginRpcDataWriterWireFormat checks that a nested packet encodes to the
// same RpcStreamPacket bytes rpcstream.RpcStreamWriter sends, for a call data
// packet carrying a block-sized payload and for an empty completion.
func TestPluginRpcDataWriterWireFormat(t *testing.T) {
	// Encode each packet through the writer.
	payload := bytes.Repeat([]byte{0xa5}, 64<<10)
	pkts := []*srpc.Packet{
		srpc.NewCallDataPacket(payload, false, false, nil),
		srpc.NewCallDataPacket(nil, false, true, nil),
	}
	rec := &frameRecorder{}
	w := &pluginRpcDataWriter{stream: rec}
	for _, pkt := range pkts {
		if err := w.WritePacket(pkt); err != nil {
			t.Fatal(err)
		}
	}

	// Compare each frame with the packet marshaled into an RpcStreamPacket.
	for i, pkt := range pkts {
		data, err := pkt.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		want, err := (&rpcstream.RpcStreamPacket{Body: &rpcstream.RpcStreamPacket_Data{Data: data}}).MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rec.frames[i], want) {
			t.Fatalf("frame %d differs from the rpcstream encoding", i)
		}
	}
}
