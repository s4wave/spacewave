package resource_space

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/s4wave/spacewave/testbed"
)

// TestSpaceResourceAccessWorldPluginWriteGuard verifies that a stamped non-host
// plugin calling SpaceResource.AccessWorld receives a write-guarded Engine that
// refuses SpaceSettings and manifest mutations while permitting ordinary plugin
// writes, and that host-set and unstamped callers remain unguarded.
func TestSpaceResourceAccessWorldPluginWriteGuard(t *testing.T) {
	// Set up a testbed World containing an existing manifest object.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	const manifestKey = "plugins/manifest/existing"
	seedTx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	manifestObj, err := seedTx.CreateObject(ctx, manifestKey, nil)
	if err != nil {
		seedTx.Discard()
		t.Fatal(err)
	}
	world.ReleaseObjectState(manifestObj)
	if err := world_types.SetObjectType(ctx, seedTx, manifestKey, bldr_manifest_world.ManifestTypeID); err != nil {
		seedTx.Discard()
		t.Fatal(err)
	}
	if err := seedTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Serve SpaceResource behind stamped PluginRpc.
	body := &spaceResourceChatBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
	}
	spaceRes := NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, tb.Volume.GetPeerID().String())
	coreMux := srpc.NewMux()
	server := resource_server.NewResourceServer(spaceRes.GetMux(), "")
	if err := server.Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, accessWorldStampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	pluginClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))

	// openWorldAs opens SpaceResource.AccessWorld as caller (or unstamped when nil).
	openWorldAs := func(caller *bldr_plugin.PluginCaller) world.Engine {
		t.Helper()
		var conn srpc.Client
		if caller != nil {
			conn = rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, caller.ComponentID(), true)
		} else {
			conn = srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(coreMux)))
		}
		rc, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(conn))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rc.Release)
		rootRef := rc.AccessRootResource()
		t.Cleanup(rootRef.Release)
		rootClient, err := rootRef.GetClient()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := s4wave_space.NewSRPCSpaceResourceServiceClient(rootClient).AccessWorld(ctx, &s4wave_space.AccessWorldRequest{})
		if err != nil {
			t.Fatalf("AccessWorld: %v", err)
		}
		engineRef := rc.CreateResourceReference(resp.GetResourceId())
		eng, err := sdk_world_engine.NewSDKEngine(rc, engineRef)
		if err != nil {
			engineRef.Release()
			t.Fatal(err)
		}
		t.Cleanup(eng.Release)
		return eng
	}

	// Open a guarded World handle as a non-host plugin.
	pluginEngine := openWorldAs(&bldr_plugin.PluginCaller{PluginId: "glados-core", BindingKey: tb.EngineID})

	// Ordinary plugin object creation and graph quads succeed.
	tx, err := pluginEngine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("plugin NewTransaction: %v", err)
	}
	obj, err := tx.CreateObject(ctx, "glados/note/1", nil)
	if err != nil {
		tx.Discard()
		t.Fatalf("plugin CreateObject ordinary key: %v", err)
	}
	world.ReleaseObjectState(obj)
	if err := tx.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("glados/note/1", "glados/rel", "glados/note/2", "")); err != nil {
		tx.Discard()
		t.Fatalf("plugin SetGraphQuad ordinary quad: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("plugin Commit ordinary write: %v", err)
	}

	// Creating SpaceSettingsObjectKey through AccessWorld is refused.
	settingsTx, err := pluginEngine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("plugin settings NewTransaction: %v", err)
	}
	settingsObj, err := settingsTx.CreateObject(ctx, space_world.SpaceSettingsObjectKey, nil)
	world.ReleaseObjectState(settingsObj)
	settingsTx.Discard()
	if err == nil || !strings.Contains(err.Error(), "plugin glados-core may not write") {
		t.Fatalf("plugin CreateObject(SpaceSettings) = %v, want plugin write refusal", err)
	}

	// Deleting an existing manifest object through AccessWorld is refused.
	manifestTx, err := pluginEngine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("plugin manifest NewTransaction: %v", err)
	}
	_, err = manifestTx.DeleteObject(ctx, manifestKey)
	manifestTx.Discard()
	if err == nil || !strings.Contains(err.Error(), "plugin glados-core may not write") {
		t.Fatalf("plugin DeleteObject(manifest) = %v, want plugin write refusal", err)
	}

	// Setting a type edge to ManifestTypeID is refused and leaves no manifest type edge.
	edgeTx, err := pluginEngine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("plugin edge NewTransaction: %v", err)
	}
	partialObj, err := edgeTx.CreateObject(ctx, "glados/note/partial", nil)
	if err != nil {
		edgeTx.Discard()
		t.Fatalf("plugin CreateObject partial: %v", err)
	}
	world.ReleaseObjectState(partialObj)
	err = world_types.SetObjectType(ctx, edgeTx, "glados/note/partial", bldr_manifest_world.ManifestTypeID)
	if err == nil || !strings.Contains(err.Error(), "plugin glados-core may not write") {
		edgeTx.Discard()
		t.Fatalf("plugin SetObjectType(ManifestTypeID) = %v, want plugin write refusal", err)
	}
	edgeTx.Discard()
	verifyTx, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	gotType, err := world_types.GetObjectType(ctx, verifyTx, "glados/note/partial")
	verifyTx.Discard()
	if err != nil || gotType != "" {
		t.Fatalf("refused type edge leaked: type=%q err=%v", gotType, err)
	}

	// Stage PutBlock + SetRootRef works for ordinary plugin objects and refuses manifests.
	stage, err := pluginEngine.StageWorldState(ctx)
	if err != nil {
		t.Fatalf("plugin StageWorldState: %v", err)
	}
	stageCursor, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		stage.Release()
		t.Fatalf("plugin stage BuildStorageCursor: %v", err)
	}
	stagedRef, _, err := stageCursor.PutBlock(ctx, []byte("glados-body"), nil)
	stageCursor.Release()
	if err != nil {
		stage.Release()
		t.Fatalf("plugin stage PutBlock: %v", err)
	}
	stageTx, err := pluginEngine.NewTransaction(ctx, true)
	if err != nil {
		stage.Release()
		t.Fatalf("plugin stage NewTransaction: %v", err)
	}
	stagedObj, err := stageTx.CreateObject(ctx, "glados/note/staged", nil)
	if err != nil {
		stageTx.Discard()
		stage.Release()
		t.Fatalf("plugin CreateObject staged: %v", err)
	}
	if _, err := stagedObj.SetRootRef(ctx, &bucket.ObjectRef{RootRef: stagedRef}, world.ObjectRootExpectation(nil)); err != nil {
		world.ReleaseObjectState(stagedObj)
		stageTx.Discard()
		stage.Release()
		t.Fatalf("plugin SetRootRef ordinary object: %v", err)
	}
	world.ReleaseObjectState(stagedObj)
	if err := stageTx.Commit(ctx); err != nil {
		stage.Release()
		t.Fatalf("plugin Commit staged object: %v", err)
	}
	stage.Release()

	// Executing SetSpaceSettingsOpTypeID through AccessWorld is refused.
	opTx, err := pluginEngine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("plugin op NewTransaction: %v", err)
	}
	_, _, err = opTx.ApplyWorldOp(ctx, space_world_ops.NewSetSpaceSettingsOp("", &space_world.SpaceSettings{}, true, time.Unix(1, 0)), tb.Volume.GetPeerID())
	opTx.Discard()
	var rejection *world.OperationRejection
	if !errors.As(err, &rejection) || rejection.Code != space_world_optypes.PluginWriteRefusedCode {
		t.Fatalf("plugin ApplyWorldOp(SetSpaceSettings) = %v, want %s", err, space_world_optypes.PluginWriteRefusedCode)
	}

	// Host-set and unstamped native callers remain unguarded and can write SpaceSettings and manifests.
	for _, tc := range []struct {
		name   string
		caller *bldr_plugin.PluginCaller
		key    string
	}{
		{name: "host-set", caller: &bldr_plugin.PluginCaller{PluginId: "spacewave-app", HostSet: true}, key: space_world.SpaceSettingsObjectKey},
		{name: "native", caller: nil, key: manifestKey},
	} {
		eng := openWorldAs(tc.caller)
		wtx, err := eng.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("%s NewTransaction: %v", tc.name, err)
		}
		if tc.key == space_world.SpaceSettingsObjectKey {
			o, err := wtx.CreateObject(ctx, tc.key, nil)
			if err != nil {
				wtx.Discard()
				t.Fatalf("%s CreateObject(%s): %v", tc.name, tc.key, err)
			}
			world.ReleaseObjectState(o)
		} else {
			if _, err := wtx.DeleteObject(ctx, tc.key); err != nil {
				wtx.Discard()
				t.Fatalf("%s DeleteObject(%s): %v", tc.name, tc.key, err)
			}
		}
		if err := wtx.Commit(ctx); err != nil {
			t.Fatalf("%s Commit: %v", tc.name, err)
		}
	}
}

// accessWorldStampedPlugin serves PluginRpc calls with inv, stamping PluginCaller.
type accessWorldStampedPlugin struct {
	// inv is the wrapped Resource server invoker.
	inv srpc.Invoker
}

// PluginRpc serves one stamped PluginRpc stream.
func (p accessWorldStampedPlugin) PluginRpc(strm bldr_plugin.SRPCPlugin_PluginRpcStream) error {
	return bldr_plugin.ServePluginRpc(strm, func(*bldr_plugin.PluginCaller) srpc.Invoker { return p.inv })
}
