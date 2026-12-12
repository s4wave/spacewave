package plugin_host_scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	web_fetch "github.com/s4wave/spacewave/bldr/web/fetch"
	web_runtime_http "github.com/s4wave/spacewave/bldr/web/runtime/http"
	"github.com/s4wave/spacewave/db/testbed"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// stubFrontendServer serves one transformed module over Fetch and emits one
// snapshot plus one update over Watch.
type stubFrontendServer struct {
	routePrefix string
	moduleBody  string
	updateBody  string
}

// Watch sends one initial session snapshot and one ordered update payload.
func (s *stubFrontendServer) Watch(_ *frontend.WatchRequest, stream frontend.SRPCFrontend_WatchStream) error {
	// Emit the initial session snapshot at sequence 0.
	if err := stream.Send(&frontend.Event{
		Session: &frontend.Session{
			Id:          "sess1",
			RoutePrefix: s.routePrefix,
			Entrypoints: []string{"App.tsx"},
		},
		Sequence: 0,
	}); err != nil {
		return err
	}

	// Emit one update payload at sequence 1.
	return stream.Send(&frontend.Event{
		Sequence: 1,
		Payload:  s.updateBody,
	})
}

// Send acknowledges client messages.
func (s *stubFrontendServer) Send(_ context.Context, _ *frontend.SendRequest) (*frontend.SendResponse, error) {
	return &frontend.SendResponse{}, nil
}

// Fetch serves the stub module bytes over the streamed HTTP protocol.
func (s *stubFrontendServer) Fetch(stream frontend.SRPCFrontend_FetchStream) error {
	return web_fetch.HandleFetch(stream, func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Content-Type", "text/javascript")
		_, _ = rw.Write([]byte(s.moduleBody))
	})
}

// Invoke acknowledges backend module runner invoke calls.
func (s *stubFrontendServer) Invoke(_ context.Context, _ *frontend.InvokeRequest) (*frontend.InvokeResponse, error) {
	return &frontend.InvokeResponse{Payload: `{"result":null}`}, nil
}

// staticFrontendService answers LookupRpcService on the host bus for one service ID.
type staticFrontendService struct {
	serviceID string
	invoker   srpc.Invoker
}

// GetControllerInfo describes staticFrontendService.
func (s *staticFrontendService) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/frontend-service", controller.MustParseVersion("0.0.1"), "test frontend service")
}

// Execute keeps staticFrontendService running until ctx is canceled.
func (s *staticFrontendService) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective serves LookupRpcService for the configured frontend service ID.
func (s *staticFrontendService) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(bifrost_rpc.LookupRpcService)
	if !ok || dir.LookupRpcServiceID() != s.serviceID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]bifrost_rpc.LookupRpcServiceValue{s.invoker}), nil)
}

// Close is a no-op for staticFrontendService.
func (s *staticFrontendService) Close() error {
	return nil
}

// TestNativeHostFrontendServiceRoute verifies that a web plugin's bus reaches
// the host's Frontend service through a plugin-host/ service route for both
// module Fetch and Watch updates.
func TestNativeHostFrontendServiceRoute(t *testing.T) {
	// Start the host testbed bus and register the Frontend service on it.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	serviceID := bldr_plugin.HostServiceIDPrefix + frontend.SRPCFrontendServiceID
	routePrefix := frontend.ServiceRoutePrefix(serviceID) + "sess1/"
	stub := &stubFrontendServer{
		routePrefix: routePrefix,
		moduleBody:  "export default 'transformed-module'",
		updateBody:  `{"type":"update","updates":[{"type":"js-update","path":"/App.tsx"}]}`,
	}
	frontendMux := srpc.NewMux()
	if err := frontend.SRPCRegisterFrontend(frontendMux, stub); err != nil {
		t.Fatal(err)
	}
	if _, err := tb.Bus.AddController(ctx, &staticFrontendService{
		serviceID: frontend.SRPCFrontendServiceID,
		invoker:   frontendMux,
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Wire a web plugin bus through a plugin-host/ RPC client stripping the prefix.
	hostMux := srpc.NewMux(srpc.InvokerFunc(func(svcID, methodID string, stream srpc.Stream) (bool, error) {
		stripped := svcID
		if len(svcID) > len(bldr_plugin.HostServiceIDPrefix) && svcID[:len(bldr_plugin.HostServiceIDPrefix)] == bldr_plugin.HostServiceIDPrefix {
			stripped = svcID[len(bldr_plugin.HostServiceIDPrefix):]
		}
		return bifrost_rpc.NewInvoker(tb.Bus, "host", true).InvokeMethod(stripped, methodID, stream)
	}))
	webToHost := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(hostMux)))
	webTb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer webTb.Release()
	webBus := webTb.Bus
	if _, err := webBus.AddController(ctx, bifrost_rpc.NewClientController(
		le,
		webBus,
		controller.NewInfo("test/web-to-host", controller.MustParseVersion("0.0.1"), "web to host"),
		webToHost,
		[]string{bldr_plugin.HostServiceIDPrefix},
	), nil); err != nil {
		t.Fatal(err)
	}

	// Fetch one transformed module through web_runtime_http using the service route.
	handler := web_runtime_http.NewHandler(le, webBus)
	req := httptest.NewRequest(http.MethodGet, routePrefix+"@bldr-view/App.tsx", nil)
	rec := httptest.NewRecorder()
	if !handler.ServeBldrHTTP(rec, req) {
		t.Fatal("expected ServeBldrHTTP to handle /b/fe/rpc/ route")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from frontend route, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != stub.moduleBody {
		t.Fatalf("got body %q, want %q", rec.Body.String(), stub.moduleBody)
	}

	// Open Watch through the web plugin bus and verify snapshot plus one update.
	client := frontend.NewSRPCFrontendClientWithServiceID(bifrost_rpc.NewBusClient(webBus), serviceID)
	stream, err := client.Watch(ctx, &frontend.WatchRequest{})
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}
	defer stream.Close()
	snap, err := stream.Recv()
	if err != nil {
		t.Fatalf("Recv snapshot failed: %v", err)
	}
	if snap.GetSession().GetRoutePrefix() != routePrefix {
		t.Fatalf("got route prefix %q, want %q", snap.GetSession().GetRoutePrefix(), routePrefix)
	}
	upd, err := stream.Recv()
	if err != nil {
		t.Fatalf("Recv update failed: %v", err)
	}
	if upd.GetPayload() != stub.updateBody {
		t.Fatalf("got update %q, want %q", upd.GetPayload(), stub.updateBody)
	}
}
