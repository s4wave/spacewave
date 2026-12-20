package plugin_host

import (
	"context"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
)

// ServeHostCalls serves every host RPC stream the plugin opens on mc until
// accepting fails, normally because mc closed, and returns the accept error
// after every call it started has returned. Unlike
// srpc.Server.AcceptMuxedConn, no handler outlives the return, so a host may
// release what invoker uses once ServeHostCalls returned.
func ServeHostCalls(ctx context.Context, mc srpc.MuxedConn, invoker srpc.Invoker) error {
	var calls sync.WaitGroup
	defer calls.Wait()
	return AcceptHostCalls(ctx, mc, invoker, &calls)
}

// AcceptHostCalls serves every host RPC stream the plugin opens on mc until
// accepting fails and returns the accept error at once. Each call runs under
// calls, which the caller joins before releasing what invoker uses.
func AcceptHostCalls(ctx context.Context, mc srpc.MuxedConn, invoker srpc.Invoker, calls *sync.WaitGroup) error {
	for {
		stream, err := mc.AcceptStream()
		if err != nil {
			return err
		}
		calls.Go(func() { serveHostCall(ctx, invoker, stream) })
	}
}

// serveHostCall runs one host RPC call from the plugin and returns after its
// handler returned. srpc.Server.HandleStream returns when the stream's read
// side ends while the handler may still run; this waits for the handler too.
// Like HandleStream it cancels the call context when the read side ends. A
// handler that ignores its context holds the caller open.
func serveHostCall(ctx context.Context, invoker srpc.Invoker, stream srpc.MuxedStream) {
	// Read packets until the stream ends, then wait for the handler.
	callCtx, cancel := context.WithCancel(ctx)
	prw := srpc.NewPacketReadWriter(stream)
	call := srpc.NewServerRPC(callCtx, invoker, prw)
	prw.ReadPump(call.HandlePacketData, call.HandleStreamClose)
	cancel()
	_ = call.Wait(context.WithoutCancel(ctx))
}
