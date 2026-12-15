package bldr_plugin

import (
	"context"
	"io"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
)

// servePluginRpcStream serves one PluginRpc stream with the invoker lookup
// returns for its component ID. It follows rpcstream.HandleRpcStream, Init
// then Ack then one SRPC call, but writes the call's packets through
// pluginRpcDataWriter so a reply is encoded once into the outgoing frame.
func servePluginRpcStream(stream rpcstream.RpcStream, lookup func(componentID string) (srpc.Invoker, error)) error {
	// Read the Init packet that names the component.
	initPkt, err := stream.Recv()
	if err != nil {
		return err
	}
	init, ok := initPkt.GetBody().(*rpcstream.RpcStreamPacket_Init)
	if !ok || init.Init == nil {
		return rpcstream.ErrUnexpectedPacket
	}

	// Look up the invoker for the component while the stream is live.
	ctx := stream.Context()
	mux, err := lookup(init.Init.GetComponentId())
	if err == nil && ctx.Err() != nil {
		err = context.Canceled
	}
	if err == nil && mux == nil {
		err = rpcstream.ErrNoServerForComponent
	}

	// Answer with an Ack carrying any lookup error.
	var errStr string
	if err != nil {
		errStr = err.Error()
	}
	sendErr := stream.Send(&rpcstream.RpcStreamPacket{
		Body: &rpcstream.RpcStreamPacket_Ack{Ack: &rpcstream.RpcAck{Error: errStr}},
	})
	if err != nil {
		return err
	}
	if sendErr != nil {
		return sendErr
	}

	// Serve the call until it ends. The ServerRPC cancels its own context
	// when the call finishes, and the wait outlives cancellation so the
	// invoker's resources outlive the method running on them.
	serverRPC := srpc.NewServerRPC(ctx, mux, &pluginRpcDataWriter{stream: stream})
	go rpcstream.ReadPump(stream, serverRPC.HandlePacketData, serverRPC.HandleStreamClose)
	err = serverRPC.Wait(context.WithoutCancel(ctx))
	if err == context.Canceled && ctx.Err() == nil {
		return nil
	}
	return err
}

// ProxyPluginRpc proxies a PluginRpc stream to the remote stream getter
// opens for its component ID. It follows rpcstream.HandleProxyRpcStream,
// forwarding Init to the remote with the getter's component ID and then every
// packet both ways, but hands each received frame to the other side without
// copying its bytes; see forwardPluginRpc.
func ProxyPluginRpc[T rpcstream.RpcStream](stream rpcstream.RpcStream, getter rpcstream.RpcProxyGetter[T]) error {
	// Read the Init packet that names the component.
	initPkt, err := stream.Recv()
	if err != nil {
		return err
	}
	init, ok := initPkt.GetBody().(*rpcstream.RpcStreamPacket_Init)
	if !ok || init.Init == nil {
		return rpcstream.ErrUnexpectedPacket
	}

	// Look up the remote caller for the component and open its stream.
	ctx := stream.Context()
	remoteCaller, remoteComponentID, remoteRel, err := getter(ctx, init.Init.GetComponentId())
	if remoteRel != nil {
		defer remoteRel()
	}
	if err == nil && remoteCaller == nil {
		err = rpcstream.ErrNoServerForComponent
	}
	var remote rpcstream.RpcStream
	if err == nil {
		remote, err = remoteCaller(ctx)
		if remote != nil {
			defer remote.Close()
		} else if err == nil {
			err = rpcstream.ErrNoServerForComponent
		}
	}

	// Forward Init to the remote, which answers with the Ack the proxy relays.
	if err == nil {
		err = remote.Send(&rpcstream.RpcStreamPacket{
			Body: &rpcstream.RpcStreamPacket_Init{Init: &rpcstream.RpcStreamInit{ComponentId: remoteComponentID}},
		})
	}

	// Answer a failed lookup or open with an Ack carrying the error.
	if err != nil {
		_ = stream.Send(&rpcstream.RpcStreamPacket{
			Body: &rpcstream.RpcStreamPacket_Ack{Ack: &rpcstream.RpcAck{Error: err.Error()}},
		})
		return err
	}

	// Forward packets both ways and report the first failure.
	errCh := make(chan error, 2)
	go forwardPluginRpc(remote, stream, errCh)
	go forwardPluginRpc(stream, remote, errCh)
	var outErr error
	for range 2 {
		if err := <-errCh; err != nil && outErr == nil && err != io.EOF {
			outErr = err
		}
	}
	return outErr
}

// forwardPluginRpc forwards every message from src to dst, forwarding a clean
// end as CloseSend and closing both streams on error, then reports the result
// to errCh.
//
// Ownership: an SRPC MsgStream's MsgRecv hands over a slice that nothing else
// references: the call decoded it into a fresh buffer, never a pooled frame,
// and removed it from its queue. The RawMessage retains that slice without
// copying it. The forwarder only reads it, MsgSend encodes or marshals it
// before returning, and the next MsgRecv replaces the slice without writing
// to it. So a forwarded slice is never written after it is sent and never
// shared with a buffer that is reused.
func forwardPluginRpc(src, dst rpcstream.RpcStream, errCh chan<- error) {
	// Forward messages until src ends.
	err := func() error {
		msg := srpc.NewRawMessage(nil, false)
		for {
			if err := src.MsgRecv(msg); err != nil {
				if err == io.EOF {
					return nil
				}
				return err
			}
			if len(msg.GetData()) == 0 {
				continue
			}
			if err := dst.MsgSend(msg); err != nil {
				return err
			}
		}
	}()

	// Tear down both streams on failure, or end dst's sending half.
	if err != nil {
		_ = src.Close()
		_ = dst.Close()
		errCh <- err
		return
	}
	errCh <- dst.CloseSend()
}
