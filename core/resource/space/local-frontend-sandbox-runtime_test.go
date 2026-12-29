//go:build !js && !tinygo

package resource_space

import (
	"context"
	"io"
	"net"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	web_fetch "github.com/s4wave/spacewave/bldr/web/fetch"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// localFrontendSandboxRuntime is an in-process SandboxRuntime test double that
// binds the per-build Unix socket and serves SRPCFrontend plus
// SandboxFrontendSync so TestLocalPluginFrontend exercises the full sandboxed
// local frontend attachment, live diff sync, and Stop cleanup without host Vite.
type localFrontendSandboxRuntime struct {
	// mtx guards files, watcher, seq, and instances.
	mtx sync.Mutex
	// files holds the in-memory workspace files served by Fetch.
	files map[string]string
	// updates delivers synthetic HMR events to the active Watch stream.
	updates chan string
	// seq increments for each emitted WatchEvent.
	seq uint64
	// instances maps runtime IDs to active Unix socket servers.
	instances map[string]*localFrontendSandboxInstance
	// stopped counts Stop calls to verify teardown on Resource release.
	stopped atomic.Int64
}

// localFrontendSandboxInstance tracks one active mock sandbox listener.
type localFrontendSandboxInstance struct {
	// listener accepts the Worker's Unix socket connection.
	listener net.Listener
	// cancel ends the accept loop and active Watch stream.
	cancel context.CancelFunc
	// done closes once the accept loop exits.
	done chan struct{}
}

// newLocalFrontendSandboxRuntime creates a mock Unix-socket sandbox runtime
// preloaded with initialFiles.
func newLocalFrontendSandboxRuntime(initialFiles map[string]string) *localFrontendSandboxRuntime {
	copied := make(map[string]string, len(initialFiles))
	for k, v := range initialFiles {
		copied[k] = v
	}
	return &localFrontendSandboxRuntime{
		files:     copied,
		updates:   make(chan string, 16),
		instances: make(map[string]*localFrontendSandboxInstance),
	}
}

// Capabilities advertises s4fs-ns with NETWORK_MODE_NONE and NETWORK_MODE_SPACE_ONLY.
func (r *localFrontendSandboxRuntime) Capabilities(context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendS4fsNs,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		},
		AbiVersion: "local-frontend-test-v1",
	}, nil
}

// Start binds the per-build Unix socket and serves SRPCFrontend and
// SandboxFrontendSync over starpc until Stop or ctx cancellation.
func (r *localFrontendSandboxRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Require NETWORK_MODE_SPACE_ONLY and a private socket directory.
	if req.Spec.GetNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY {
		return nil, errors.New("expected NETWORK_MODE_SPACE_ONLY for live frontend")
	}
	sockPath := filepath.Join(req.SpaceSocketPath, bldr_sandbox.DefaultFrontendSocketName)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}

	// Register SRPCFrontend and SandboxFrontendSync on a shared SRPC mux.
	mux := srpc.NewMux()
	if err := frontend.SRPCRegisterFrontend(mux, r); err != nil {
		_ = ln.Close()
		return nil, err
	}
	if err := bldr_sandbox.SRPCRegisterSandboxFrontendSync(mux, r); err != nil {
		_ = ln.Close()
		return nil, err
	}
	server := srpc.NewServer(mux)

	// Accept the Worker's Unix socket connection and serve starpc until stopped.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	inst := &localFrontendSandboxInstance{listener: ln, cancel: cancel, done: make(chan struct{})}
	r.mtx.Lock()
	r.instances[req.RuntimeID] = inst
	r.mtx.Unlock()
	go func() {
		defer close(inst.done)
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				mc, mcErr := srpc.NewMuxedConnWithRwc(runCtx, c, false, nil)
				if mcErr != nil {
					return
				}
				defer mc.Close()
				_ = server.AcceptMuxedConn(runCtx, mc)
			}(conn)
		}
	}()
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{Backend: forge_sandbox.BackendS4fsNs, Id: req.RuntimeID},
		Wait: func(waitCtx context.Context) (int, string, error) {
			select {
			case <-inst.done:
				return 0, "", nil
			case <-waitCtx.Done():
				return 0, "", waitCtx.Err()
			}
		},
	}, nil
}

// Stop closes the Unix socket listener and waits for the accept loop to exit.
func (r *localFrontendSandboxRuntime) Stop(_ context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	r.stopped.Add(1)
	r.mtx.Lock()
	inst := r.instances[runtimeID]
	delete(r.instances, runtimeID)
	r.mtx.Unlock()
	if inst != nil {
		inst.cancel()
		_ = inst.listener.Close()
		<-inst.done
	}
	return &forge_runtime.CleanupReceipt{RuntimeStopped: true}, nil
}

// Attach is unused by the live frontend test runtime.
func (r *localFrontendSandboxRuntime) Attach(context.Context, string, *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unused by the live frontend test runtime.
func (r *localFrontendSandboxRuntime) Snapshot(context.Context, string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unused by the live frontend test runtime.
func (r *localFrontendSandboxRuntime) Restore(context.Context, *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports no adopted instances.
func (r *localFrontendSandboxRuntime) Reconcile(context.Context, *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// Watch sends an initial session snapshot and relays update events pushed by
// ApplySourceChanges until the stream context ends.
func (r *localFrontendSandboxRuntime) Watch(_ *frontend.WatchRequest, stream frontend.SRPCFrontend_WatchStream) error {
	// Send the initial snapshot with a valid route prefix.
	r.mtx.Lock()
	r.seq++
	seq := r.seq
	r.mtx.Unlock()
	if err := stream.Send(&frontend.Event{
		Sequence: seq,
		Session:  &frontend.Session{Id: "local-sandbox-session", RoutePrefix: "/"},
	}); err != nil {
		return err
	}

	// Stream update events pushed by ApplySourceChanges until cancelled.
	ctx := stream.Context()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case changedPath := <-r.updates:
			r.mtx.Lock()
			r.seq++
			seq = r.seq
			r.mtx.Unlock()
			if err := stream.Send(&frontend.Event{
				Sequence: seq,
				Payload:  changedPath,
			}); err != nil {
				return err
			}
		}
	}
}

// Send acknowledges a Vite client message.
func (r *localFrontendSandboxRuntime) Send(context.Context, *frontend.SendRequest) (*frontend.SendResponse, error) {
	return &frontend.SendResponse{}, nil
}

// Fetch serves files from the in-memory workspace over SRPCFetchService framing.
func (r *localFrontendSandboxRuntime) Fetch(stream frontend.SRPCFrontend_FetchStream) error {
	// Read the request head frame to extract the requested file path.
	reqMsg, err := stream.Recv()
	if err != nil {
		return err
	}
	if reqMsg.GetRequestInfo().GetHasBody() {
		for {
			chunk, drainErr := stream.Recv()
			if drainErr == io.EOF {
				break
			}
			if drainErr != nil {
				return drainErr
			}
			if chunk.GetRequestData().GetDone() {
				break
			}
		}
	}
	reqPath := path.Base(strings.TrimSpace(reqMsg.GetRequestInfo().GetUrl()))

	// Look up the file and return a 200 or 404 streamed response.
	r.mtx.Lock()
	body, ok := r.files[reqPath]
	r.mtx.Unlock()
	status := uint32(http.StatusOK)
	if !ok {
		status = http.StatusNotFound
		body = "not found"
	}
	if err := stream.Send(&web_fetch.FetchResponse{
		Body: &web_fetch.FetchResponse_ResponseInfo{
			ResponseInfo: &web_fetch.ResponseInfo{Status: status, Ok: status == http.StatusOK},
		},
	}); err != nil {
		return err
	}
	if err := stream.Send(&web_fetch.FetchResponse{
		Body: &web_fetch.FetchResponse_ResponseData{
			ResponseData: &web_fetch.ResponseData{Data: []byte(body), Done: true},
		},
	}); err != nil {
		return err
	}
	return stream.CloseSend()
}

// Invoke returns an empty invoke response.
func (r *localFrontendSandboxRuntime) Invoke(context.Context, *frontend.InvokeRequest) (*frontend.InvokeResponse, error) {
	return &frontend.InvokeResponse{}, nil
}

// ApplySourceChanges updates the in-memory workspace files and notifies Watch.
func (r *localFrontendSandboxRuntime) ApplySourceChanges(
	_ context.Context,
	req *bldr_sandbox.ApplySourceChangesRequest,
) (*bldr_sandbox.ApplySourceChangesResponse, error) {
	// Apply each file add, change, or unlink under the state lock.
	r.mtx.Lock()
	var changed []string
	for _, ch := range req.GetChanges() {
		switch ch.GetKind() {
		case bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNLINK:
			delete(r.files, ch.GetPath())
		default:
			r.files[ch.GetPath()] = string(ch.GetContent())
		}
		changed = append(changed, ch.GetPath())
	}
	r.mtx.Unlock()
	for _, p := range changed {
		select {
		case r.updates <- p:
		default:
		}
	}
	return &bldr_sandbox.ApplySourceChangesResponse{}, nil
}

// _ is a type assertion
var (
	_ forge_sandbox.SandboxRuntime               = (*localFrontendSandboxRuntime)(nil)
	_ frontend.SRPCFrontendServer                = (*localFrontendSandboxRuntime)(nil)
	_ bldr_sandbox.SRPCSandboxFrontendSyncServer = (*localFrontendSandboxRuntime)(nil)
)
