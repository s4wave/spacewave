package bldr_plugin

import (
	"context"
	"encoding/base64"
	"runtime/pprof"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/starpc/echo"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
	"github.com/sirupsen/logrus"
)

func TestPluginServerResourceServiceFallsThroughToBus(t *testing.T) {
	// Build a core bus to host the resource service invoker.
	ctx := t.Context()

	// Attach a logger for bus diagnostics.
	log := logrus.New()
	le := logrus.NewEntry(log)
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}

	// Register a sentinel resource service on the target mux.
	targetMux := srpc.NewMux()
	if err := resource.SRPCRegisterResourceService(targetMux, sentinelResourceService{}); err != nil {
		t.Fatal(err)
	}
	ctrl := bifrost_rpc.NewInvokerController(
		le,
		b,
		controller.NewInfo("bldr/plugin/test-resource-service", controller.MustParseVersion("0.0.1"), ""),
		targetMux,
		[]string{resource.SRPCResourceServiceServiceID},
	)
	rel, err := b.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Reach the sentinel service through the plugin server's RPC stream.
	pluginMux := srpc.NewMux()
	if err := SRPCRegisterPlugin(pluginMux, NewPluginServer(b)); err != nil {
		t.Fatal(err)
	}
	pluginClient := NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))
	openStream := rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, (&PluginCaller{PluginId: "spacewave-app"}).ComponentID(), true)
	resClient := resource.NewSRPCResourceServiceClient(openStream)

	// Open a resource client stream and complete the init handshake.
	strm, err := resClient.ResourceClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer strm.Close()
	if err := strm.Send(&resource.ResourceClientRequest{
		Body: &resource.ResourceClientRequest_Init{
			Init: &resource.ResourceClientInitRequest{},
		},
	}); err != nil {
		t.Fatal(err)
	}
	resp, err := strm.Recv()
	if err != nil {
		t.Fatal(err)
	}

	// The sentinel service answered, so the plugin server fell through to the bus.
	init := resp.GetInit()
	if init == nil {
		t.Fatalf("expected init response, got %T", resp.GetBody())
	}
	if init.GetClientHandleId() != 88 || init.GetRootResourceId() != 99 {
		t.Fatalf("expected bus resource service init, got client=%d root=%d", init.GetClientHandleId(), init.GetRootResourceId())
	}
}

// TestServePluginRpcCallerStamp checks that PluginRpc refuses a stream without
// a valid host stamp, and that a stamped call carries its caller and its
// plugin pprof label on the context its handler sees.
func TestServePluginRpcCallerStamp(t *testing.T) {
	ctx := t.Context()
	seen := &callerResourceService{}
	target := srpc.NewMux()
	if err := resource.SRPCRegisterResourceService(target, seen); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: target}); err != nil {
		t.Fatal(err)
	}
	pluginClient := NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))
	open := func(componentID string) error {
		conn := rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, componentID, true)
		strm, err := resource.NewSRPCResourceServiceClient(conn).ResourceClient(ctx)
		if err != nil {
			return err
		}
		defer strm.Close()
		if err := strm.Send(&resource.ResourceClientRequest{Body: &resource.ResourceClientRequest_Init{Init: &resource.ResourceClientInitRequest{}}}); err != nil {
			return err
		}
		_, err = strm.Recv()
		return err
	}

	// Every unstamped or undecodable component ID is refused.
	for name, componentID := range map[string]string{
		"empty":        "",
		"bare plugin":  "spacewave-app",
		"not proto":    base64.RawURLEncoding.EncodeToString([]byte{0xff, 0xff}),
		"invalid id":   (&PluginCaller{PluginId: "Not A Plugin"}).ComponentID(),
		"no plugin id": (&PluginCaller{HostSet: true}).ComponentID(),
	} {
		if err := open(componentID); err == nil {
			t.Fatalf("%s: stream was served", name)
		}
	}
	if caller := seen.caller.Load(); caller != nil {
		t.Fatalf("refused stream reached the handler as %q", caller.GetPluginId())
	}

	// A stamped stream reaches the handler with its caller.
	want := &PluginCaller{PluginId: "colors", BindingKey: "key", HostSet: true}
	if err := open(want.ComponentID()); err != nil {
		t.Fatal(err)
	}
	if got := seen.caller.Load(); !got.EqualVT(want) {
		t.Fatalf("handler saw caller %v, want %v", got, want)
	}
	if got := seen.label.Load(); got == nil || *got != "colors" {
		t.Fatalf("handler saw plugin label %v, want colors", got)
	}
}

// stampedPlugin serves PluginRpc calls with inv.
type stampedPlugin struct {
	inv srpc.Invoker
}

// PluginRpc serves the stamped stream with inv.
func (p stampedPlugin) PluginRpc(strm SRPCPlugin_PluginRpcStream) error {
	return ServePluginRpc(strm, func(*PluginCaller) srpc.Invoker { return p.inv })
}

// callerResourceService records the caller of its ResourceClient call and
// the plugin pprof label on its stream context.
type callerResourceService struct {
	sentinelResourceService
	caller atomic.Pointer[PluginCaller]
	label  atomic.Pointer[string]
}

// ResourceClient records the caller and label, then answers as the sentinel.
func (s *callerResourceService) ResourceClient(strm resource.SRPCResourceService_ResourceClientStream) error {
	s.caller.Store(PluginCallerFromContext(strm.Context()))
	if label, ok := pprof.Label(strm.Context(), "plugin"); ok {
		s.label.Store(&label)
	}
	return s.sentinelResourceService.ResourceClient(strm)
}

type sentinelResourceService struct{}

func (sentinelResourceService) ResourceClient(
	strm resource.SRPCResourceService_ResourceClientStream,
) error {
	// Require an init request before answering with fixed handles.
	req, err := strm.Recv()
	if err != nil {
		return err
	}
	if req.GetInit() == nil {
		return errors.New("expected resource client init")
	}

	// Reply with the sentinel init and hold the stream until it closes.
	if err := strm.Send(&resource.ResourceClientResponse{
		Body: &resource.ResourceClientResponse_Init{
			Init: &resource.ResourceClientInit{
				ClientHandleId: 88,
				RootResourceId: 99,
			},
		},
	}); err != nil {
		return err
	}
	<-strm.Context().Done()
	return context.Canceled
}

func (sentinelResourceService) ResourceRpc(resource.SRPCResourceService_ResourceRpcStream) error {
	return errors.New("unexpected resource rpc")
}

func (sentinelResourceService) ResourceAttach(resource.SRPCResourceService_ResourceAttachStream) error {
	return errors.New("unexpected resource attach")
}

// TestWithPluginCallerScopesResourceServer checks that WithPluginCaller stamps
// the ResourceServer CallerScope on the stream context so a non-host-set plugin
// cannot name another caller's resources while the same plugin and host-set
// callers remain admitted.
func TestWithPluginCallerScopesResourceServer(t *testing.T) {
	// Serve an echo root through ResourceServer.
	ctx := t.Context()
	rootMux := srpc.NewMux()
	if err := echo.NewEchoServer(nil).Register(rootMux); err != nil {
		t.Fatal(err)
	}
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(rootMux, "").Register(mux); err != nil {
		t.Fatal(err)
	}
	serviceFor := func(caller *PluginCaller) resource.SRPCResourceServiceClient {
		inv := srpc.InvokerFunc(func(serviceID, methodID string, strm srpc.Stream) (bool, error) {
			return mux.InvokeMethod(serviceID, methodID, srpc.NewStreamWithContext(strm, WithPluginCaller(strm.Context(), caller)))
		})
		return resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv))))
	}

	// Open a generation as one bound plugin and read its root resource ID.
	owner := &PluginCaller{PluginId: "first", BindingKey: "space-a"}
	client, err := resource_client.NewClient(ctx, serviceFor(owner))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()
	rootRef := client.AccessRootResource()
	defer rootRef.Release()
	rootID := rootRef.GetResourceID()

	// Require another plugin to be refused and the same or host-set plugin admitted.
	callEcho := func(caller *PluginCaller) error {
		_, err := echo.NewSRPCEchoerClient(resource.NewResourceRpcClient(serviceFor(caller).ResourceRpc, rootID)).Echo(ctx, &echo.EchoMsg{Body: "hi"})
		return err
	}
	if err := callEcho(&PluginCaller{PluginId: "second", BindingKey: "space-a"}); err == nil {
		t.Fatal("other plugin reached owner root resource")
	}
	if err := callEcho(&PluginCaller{PluginId: "first", BindingKey: "space-b"}); err == nil {
		t.Fatal("other binding reached owner root resource")
	}
	if err := callEcho(owner); err != nil {
		t.Fatalf("owner plugin refused: %v", err)
	}
	if err := callEcho(&PluginCaller{PluginId: "spacewave-app", HostSet: true}); err != nil {
		t.Fatalf("host-set plugin refused: %v", err)
	}
	if err := callEcho(nil); err != nil {
		t.Fatalf("unstamped caller refused: %v", err)
	}
}
