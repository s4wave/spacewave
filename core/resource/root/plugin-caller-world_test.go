package resource_root_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_root "github.com/s4wave/spacewave/core/resource/root"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// worldRoot mounts engine for every MountSessionByIdx. Its other methods are
// unimplemented.
type worldRoot struct {
	s4wave_root.SRPCRootResourceServiceServer
	// engine serves the World engine handle.
	engine srpc.Invoker
}

// MountSessionByIdx adds the World engine as a child Resource of the call.
func (r *worldRoot) MountSessionByIdx(ctx context.Context, _ *s4wave_root.MountSessionByIdxRequest) (*s4wave_root.MountSessionByIdxResponse, error) {
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	id, err := client.AddResource(r.engine, func() {})
	if err != nil {
		return nil, err
	}
	return &s4wave_root.MountSessionByIdxResponse{ResourceId: id}, nil
}

// TestPluginCallerFilterWorldHandle opens a World engine handle as a page and as
// a plugin, behind the core root's filter. It checks that a World handle serves
// the plugin that opened it and no other plugin.
func TestPluginCallerFilterWorldHandle(t *testing.T) {
	// Serve a real World engine behind the filter, to pages directly and to
	// plugins through a Plugin service that serves stamped PluginRpc calls.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	engine := resource_world.NewMount(tb.Logger, nil, nil).NewEngineResource(tb.Engine, nil)
	rootMux := srpc.NewMux()
	if err := s4wave_root.SRPCRegisterRootResourceService(rootMux, &worldRoot{engine: engine.GetMux()}); err != nil {
		t.Fatal(err)
	}
	coreMux := srpc.NewMux()
	server := resource_server.NewFilteredResourceServer(rootMux, resource_root.NewPluginCallerFilter(tb.Logger, nil), "")
	if err := server.Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	pluginClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))
	serviceFor := func(caller *bldr_plugin.PluginCaller) resource.SRPCResourceServiceClient {
		return resource.NewSRPCResourceServiceClient(rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, caller.ComponentID(), true))
	}
	page := resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(coreMux))))
	owner := serviceFor(&bldr_plugin.PluginCaller{PluginId: "owner", BindingKey: "space-a"})
	other := serviceFor(&bldr_plugin.PluginCaller{PluginId: "other", BindingKey: "space-b"})

	// Open one World handle as the page and one as the owning plugin.
	for name, service := range map[string]resource.SRPCResourceServiceClient{"page": page, "plugin": owner} {
		t.Run(name, func(t *testing.T) {
			// Mount the World engine on the opener's own generation.
			client, err := resource_client.NewClient(ctx, service)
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
			resp, err := s4wave_root.NewSRPCRootResourceServiceClient(rootClient).MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: 1})
			if err != nil {
				t.Fatal(err)
			}
			ref := client.CreateResourceReference(resp.GetResourceId())
			defer ref.Release()

			// Refuse the other plugin a read and a write transaction.
			stranger := s4wave_world.NewSRPCEngineResourceServiceClient(resource.NewResourceRpcClient(other.ResourceRpc, resp.GetResourceId()))
			if _, err := stranger.GetSeqno(ctx, &s4wave_world.GetSeqnoRequest{}); err == nil || err.Error() != resource.ErrResourceOrClientReleased.Error() {
				t.Fatalf("other plugin read: got %v, want %v", err, resource.ErrResourceOrClientReleased)
			}
			if _, err := stranger.NewTransaction(ctx, &s4wave_world.NewTransactionRequest{Write: true}); err == nil || err.Error() != resource.ErrResourceOrClientReleased.Error() {
				t.Fatalf("other plugin write: got %v, want %v", err, resource.ErrResourceOrClientReleased)
			}

			// Serve the opener on its own handle.
			engineClient, err := ref.GetClient()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s4wave_world.NewSRPCEngineResourceServiceClient(engineClient).GetSeqno(ctx, &s4wave_world.GetSeqnoRequest{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
