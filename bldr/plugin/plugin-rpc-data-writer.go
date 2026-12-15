package bldr_plugin

import (
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
)

// rpcStreamPacketDataField is the field number of the data body in
// rpcstream.RpcStreamPacket.
const rpcStreamPacketDataField = 3

// pluginRpcDataWriter writes the SRPC packets of a served PluginRpc call as
// data bodies of the PluginRpc stream.
//
// A packet is not marshaled on its own. WritePacketMessage nests it inside the
// RpcStreamPacket data field and the stream encodes the whole frame in one
// pass, so a reply such as a GetBlock response is copied once on its way to
// the transport instead of once per layer. The bytes on the wire match
// rpcstream.RpcStreamWriter, which marshals the packet and then the frame.
//
// Ownership: the writer only reads the packet and the message it wraps, and
// only until MsgSend returns. NestedMessage keeps no copy, and the stream
// encodes the frame into its own buffer, or a fresh one, before it returns.
// So a reply's data may alias a block the store returned, and the writer
// never retains, writes or pools a buffer it did not allocate.
type pluginRpcDataWriter struct {
	// stream is the PluginRpc stream the call is served on.
	stream rpcstream.RpcStream
}

// WritePacket writes a decoded packet as a data body.
func (w *pluginRpcDataWriter) WritePacket(p *srpc.Packet) error {
	return w.WritePacketMessage(p)
}

// WritePacketMessage writes a packet as a data body, encoding it directly
// into the frame the stream sends.
func (w *pluginRpcDataWriter) WritePacketMessage(p srpc.SizedMessage) error {
	return w.stream.MsgSend(srpc.NewNestedMessage(rpcStreamPacketDataField, p))
}

// Close ends the sending half of the PluginRpc stream.
func (w *pluginRpcDataWriter) Close() error {
	return w.stream.CloseSend()
}

// _ is a type assertion.
var _ srpc.PacketMessageWriter = (*pluginRpcDataWriter)(nil)
