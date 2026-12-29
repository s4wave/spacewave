//go:build !js && !tinygo

package space_exec

import (
	"context"
	"io"

	frontend "github.com/s4wave/spacewave/bldr/frontend"
)

// sandboxFrontendProxy implements frontend.SRPCFrontendServer by forwarding
// Watch, Send, Fetch, and Invoke calls over the single per-build Unix socket
// client to the sandboxed `bldr frontend-socket` process.
type sandboxFrontendProxy struct {
	// client dials SRPCFrontend RPCs over the persistent Unix socket mux.
	client frontend.SRPCFrontendClient
}

// newSandboxFrontendProxy constructs a proxy forwarding SRPCFrontend calls to client.
func newSandboxFrontendProxy(client frontend.SRPCFrontendClient) *sandboxFrontendProxy {
	return &sandboxFrontendProxy{client: client}
}

// Watch subscribes to the sandboxed compiler session and forwards ordered
// updates until the upstream stream ends or the author closes Watch.
func (p *sandboxFrontendProxy) Watch(
	req *frontend.WatchRequest,
	stream frontend.SRPCFrontend_WatchStream,
) error {
	// Open the upstream Watch stream on the sandbox socket mux.
	upstream, err := p.client.Watch(stream.Context(), req)
	if err != nil {
		return err
	}
	defer func() { _ = upstream.Close() }()

	// Relay every snapshot and HMR event in order until EOF or error.
	for {
		ev, err := upstream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := stream.Send(ev); err != nil {
			return err
		}
	}
}

// Send forwards an opaque Vite client payload or reload report to the sandbox.
func (p *sandboxFrontendProxy) Send(
	ctx context.Context,
	req *frontend.SendRequest,
) (*frontend.SendResponse, error) {
	return p.client.Send(ctx, req)
}

// Fetch proxies bidirectional streamed HTTP module fetches across the sandbox
// Unix socket while propagating half-closes and cancellation cleanly.
func (p *sandboxFrontendProxy) Fetch(stream frontend.SRPCFrontend_FetchStream) error {
	// Open the upstream Fetch stream under a cancelable call context.
	callCtx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	upstream, err := p.client.Fetch(callCtx)
	if err != nil {
		return err
	}
	defer func() { _ = upstream.Close() }()

	// Forward client request frames to the sandbox until EOF or error.
	reqDone := make(chan error, 1)
	go func() {
		for {
			req, recvErr := stream.Recv()
			if recvErr == io.EOF {
				_ = upstream.CloseSend()
				reqDone <- nil
				return
			}
			if recvErr != nil {
				cancel()
				reqDone <- recvErr
				return
			}
			if sendErr := upstream.Send(req); sendErr != nil {
				cancel()
				reqDone <- sendErr
				return
			}
		}
	}()

	// Forward sandbox response frames back to the author until EOF or error.
	var respErr error
	for {
		resp, recvErr := upstream.Recv()
		if recvErr == io.EOF {
			break
		}
		if recvErr != nil {
			respErr = recvErr
			cancel()
			break
		}
		if sendErr := stream.Send(resp); sendErr != nil {
			respErr = sendErr
			cancel()
			break
		}
	}

	// Ensure the request pump exits before returning so stream is never touched concurrently.
	if respErr != nil {
		_ = stream.Close()
	}
	_ = upstream.Close()
	reqErr := <-reqDone
	if respErr != nil {
		return respErr
	}
	return reqErr
}

// Invoke forwards one Vite module runner invoke request to the sandbox.
func (p *sandboxFrontendProxy) Invoke(
	ctx context.Context,
	req *frontend.InvokeRequest,
) (*frontend.InvokeResponse, error) {
	return p.client.Invoke(ctx, req)
}

// _ is a type assertion
var _ frontend.SRPCFrontendServer = (*sandboxFrontendProxy)(nil)
