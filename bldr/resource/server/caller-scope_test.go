package resource_server_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/echo"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
)

// unusedID is a resource ID and client handle ID the test server never assigns.
const unusedID = 1 << 30

// TestResourceCallerScope opens a root, a child, an attachment and a client
// handle as one plugin, then names each ID as other callers. A plugin outside
// the host set is answered as if the ID did not exist, unless it is the same
// plugin under the same binding key. The host, its pages and host plugins reach
// all four, and the plugin that opened them keeps its access throughout.
func TestResourceCallerScope(t *testing.T) {
	// Serve a root whose Echo adds an echo child and answers with its ID.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	echoMux := srpc.NewMux()
	if err := echo.NewEchoServer(nil).Register(echoMux); err != nil {
		t.Fatal(err)
	}
	rootMux := srpc.InvokerFunc(func(serviceID, methodID string, strm srpc.Stream) (bool, error) {
		// Read the request.
		if err := strm.MsgRecv(&echo.EchoMsg{}); err != nil {
			return true, err
		}

		// Add the child to the calling generation.
		owner, err := resource_server.MustGetResourceClientContext(strm.Context())
		if err != nil {
			return true, err
		}
		id, err := owner.AddResource(echoMux, func() {})
		if err != nil {
			return true, err
		}
		return true, strm.MsgSend(&echo.EchoMsg{Body: strconv.FormatUint(uint64(id), 10)})
	})
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(rootMux, "").Register(mux); err != nil {
		t.Fatal(err)
	}

	// Open the root and the client handle as the first plugin, on a stream that
	// exposes both IDs.
	first := &bldr_plugin.PluginCaller{PluginId: "first", BindingKey: "space-a"}
	firstService := serviceAs(mux, first)
	strm, err := firstService.ResourceClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer strm.Close()
	if err := strm.Send(&resource.ResourceClientRequest{Body: &resource.ResourceClientRequest_Init{Init: &resource.ResourceClientInitRequest{}}}); err != nil {
		t.Fatal(err)
	}
	opened, err := strm.Recv()
	if err != nil {
		t.Fatal(err)
	}
	rootID, handleID := opened.GetInit().GetRootResourceId(), opened.GetInit().GetClientHandleId()

	// Mount the child and lend the attachment as the first plugin.
	client, err := resource_client.NewClient(ctx, firstService)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()
	rootRef := client.AccessRootResource()
	defer rootRef.Release()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	child, err := echo.NewSRPCEchoerClient(rootClient).Echo(ctx, &echo.EchoMsg{})
	if err != nil {
		t.Fatal(err)
	}
	childID, err := strconv.ParseUint(child.GetBody(), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	childRef := client.CreateResourceReference(uint32(childID))
	defer childRef.Release()
	attachedID, err := client.AttachResource(ctx, "lent", echoMux)
	if err != nil {
		t.Fatal(err)
	}

	// Name every ID as each caller, ending with the plugin that opened them.
	resourceIDs := map[string]uint32{"root": rootID, "child": uint32(childID), "attachment": attachedID}
	for _, tc := range []struct {
		// name describes the caller.
		name string
		// caller is the plugin the host stamps, or nil for a page.
		caller *bldr_plugin.PluginCaller
		// admitted is whether the caller may use the first plugin's IDs.
		admitted bool
	}{
		{"other plugin in the same Space", &bldr_plugin.PluginCaller{PluginId: "second", BindingKey: "space-a"}, false},
		{"same plugin in another Space", &bldr_plugin.PluginCaller{PluginId: "first", BindingKey: "space-b"}, false},
		{"same plugin without a binding", &bldr_plugin.PluginCaller{PluginId: "first"}, false},
		{"page", nil, true},
		{"host plugin", &bldr_plugin.PluginCaller{PluginId: "spacewave-app", HostSet: true}, true},
		{"same plugin in the same Space", first, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Call each resource, and require a refusal to read as a missing ID.
			service := serviceAs(mux, tc.caller)
			missing := echoByID(ctx, service, unusedID)
			if missing == nil {
				t.Fatal("reached a resource ID that does not exist")
			}
			for kind, id := range resourceIDs {
				err := echoByID(ctx, service, id)
				if tc.admitted && err != nil {
					t.Fatalf("%s: %v", kind, err)
				}
				if !tc.admitted && (err == nil || err.Error() != missing.Error()) {
					t.Fatalf("%s: got %v, want the answer to a missing ID: %v", kind, err, missing)
				}
			}

			// Attach to the client handle under the same expectation.
			missingAck := attachAck(ctx, t, service, unusedID)
			if missingAck.GetFailure().GetMessage() == "" {
				t.Fatal("attached to a client handle that does not exist")
			}
			ack := attachAck(ctx, t, service, handleID)
			if tc.admitted && ack.GetFailure().GetMessage() != "" {
				t.Fatalf("client handle: %v", ack.GetFailure())
			}
			if !tc.admitted && !ack.EqualVT(missingAck) {
				t.Fatalf("client handle: got %v, want the answer to a missing handle: %v", ack, missingAck)
			}
		})
	}
}

// TestResourceCallerScopeUnstampedOwner names a page's root as a plugin outside
// the host set, which has opened no generation that owns it.
func TestResourceCallerScopeUnstampedOwner(t *testing.T) {
	// Serve an echo root and open it as a page.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	rootMux := srpc.NewMux()
	if err := echo.NewEchoServer(nil).Register(rootMux); err != nil {
		t.Fatal(err)
	}
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(rootMux, "").Register(mux); err != nil {
		t.Fatal(err)
	}
	page := serviceAs(mux, nil)
	client, err := resource_client.NewClient(ctx, page)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()
	rootRef := client.AccessRootResource()
	defer rootRef.Release()
	rootID := rootRef.GetResourceID()

	// Refuse the plugin and serve the page.
	plugin := serviceAs(mux, &bldr_plugin.PluginCaller{PluginId: "first", BindingKey: "space-a"})
	if err := echoByID(ctx, plugin, rootID); err == nil {
		t.Fatal("a plugin reached the page's root")
	}
	if err := echoByID(ctx, page, rootID); err != nil {
		t.Fatal(err)
	}
}

// serviceAs connects to mux with caller on every stream, as the host stamps it.
// A nil caller connects as a page.
func serviceAs(mux srpc.Invoker, caller *bldr_plugin.PluginCaller) resource.SRPCResourceServiceClient {
	inv := mux
	if caller != nil {
		inv = srpc.InvokerFunc(func(serviceID, methodID string, strm srpc.Stream) (bool, error) {
			ctx := bldr_plugin.WithPluginCaller(strm.Context(), caller)
			return mux.InvokeMethod(serviceID, methodID, srpc.NewStreamWithContext(strm, ctx))
		})
	}
	return resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv))))
}

// echoByID calls Echo on the resource id names.
func echoByID(ctx context.Context, service resource.SRPCResourceServiceClient, id uint32) error {
	_, err := echo.NewSRPCEchoerClient(resource.NewResourceRpcClient(service.ResourceRpc, id)).Echo(ctx, &echo.EchoMsg{Body: "hello"})
	return err
}

// attachAck opens an attach session on a client handle and returns the answer.
func attachAck(ctx context.Context, t *testing.T, service resource.SRPCResourceServiceClient, handleID uint32) *resource.ResourceAttachAck {
	// Open the attach stream for the handle.
	t.Helper()
	strm, err := service.ResourceAttach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer strm.Close()
	if err := strm.Send(&resource.ResourceAttachRequest{Body: &resource.ResourceAttachRequest_Init{Init: &resource.ResourceAttachInit{ClientHandleId: handleID}}}); err != nil {
		t.Fatal(err)
	}

	// Read the session answer.
	resp, err := strm.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetAck() == nil {
		t.Fatalf("got %v, want a session ack", resp)
	}
	return resp.GetAck()
}
