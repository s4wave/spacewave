package plugin_access

import (
	"sync/atomic"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource "github.com/s4wave/spacewave/resource"
)

// resourceRPCMethodID is the Resource service method whose messages carry
// nested SRPC calls.
const resourceRPCMethodID = "ResourceRpc"

// nestedCallStream refuses the calls a plugin nests in a Resource service
// stream when the closed table refuses them. A plugin's own handler can serve a
// Resource service whose resources have listed methods, such as GLaDOS's
// Console serving Question.Answer, and the outer call names only the Resource
// service.
//
// Only a ResourceRpc packet's data holds nested calls. ResourceClient messages
// carry lifecycle controls, and the filter refuses ResourceAttach.
type nestedCallStream struct {
	// Stream carries the plugin's Resource service call.
	srpc.Stream
	// invoker evaluates each nested call.
	invoker *callerInvoker
	// caller is the plugin that opened the stream.
	caller *bldr_plugin.PluginCaller
	// methodID is the Resource service method the stream calls.
	methodID string
	// refused is the refusal of a nested call, or nil. A forwarding invoker
	// receives on its own goroutine, so InvokeMethod reads it from another.
	refused atomic.Pointer[error]
}

// MsgRecv receives the next message and fails when it starts a refused call, so
// the message never reaches the handler.
func (s *nestedCallStream) MsgRecv(msg srpc.Message) error {
	// Receive the message, which only ResourceRpc fills with nested calls.
	if err := s.Stream.MsgRecv(msg); err != nil || s.methodID != resourceRPCMethodID {
		return err
	}

	// Decode the route packet. Controls carry no nested call.
	raw, err := msg.MarshalVT()
	if err != nil {
		return err
	}
	routed := &resource.ResourceRpcPacket{}
	if err := routed.UnmarshalVT(raw); err != nil {
		return errors.Wrap(err, "decode nested resource packet")
	}
	data, ok := routed.GetBody().(*resource.ResourceRpcPacket_Data)
	if !ok {
		return nil
	}

	// Evaluate the call the packet starts, if any.
	packet := &srpc.Packet{}
	if err := packet.UnmarshalVT(data.Data); err != nil {
		return errors.Wrap(err, "decode nested call packet")
	}
	start, ok := packet.GetBody().(*srpc.Packet_CallStart)
	if !ok {
		return nil
	}
	return s.checkCall(Method(start.CallStart.GetRpcService(), start.CallStart.GetRpcMethod()))
}

// checkCall returns ErrPluginCallerDenied for a nested call the filter refuses.
// It refuses a Resource service nested in another, whose calls it cannot see.
func (s *nestedCallStream) checkCall(key MethodKey) error {
	if key.ServiceID == resource.SRPCResourceServiceServiceID || !s.invoker.admit(key, s.caller) {
		err := errors.Wrap(ErrPluginCallerDenied, key.String())
		s.refused.Store(&err)
		return err
	}
	return nil
}

// _ is a type assertion
var _ srpc.Stream = (*nestedCallStream)(nil)
