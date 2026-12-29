//go:build !js

package plugin_space_runtime

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	bus_bridge "github.com/aperturerobotics/controllerbus/bus/bridge"
	"github.com/aperturerobotics/controllerbus/controller"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	plugin_space "github.com/s4wave/spacewave/core/plugin/space"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	objecttype_controller "github.com/s4wave/spacewave/sdk/world/objecttype/controller"
	"github.com/sirupsen/logrus"
)

// TestWorldServicePluginLookup runs a plugin's World lookup through its host:
// the plugin bus reaches the generation's World service over the plugin host
// RPC, writes to the Space's World, and leaves other engines unresolved.
func TestWorldServicePluginLookup(t *testing.T) {
	// Hold an in-memory Space World on the parent bus.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Serve the World on a generation bus bridged from the parent.
	child, _, err := controllerbus_core.NewCoreBus(ctx, tb.Logger)
	if err != nil {
		t.Fatal(err)
	}
	addTestController(t, child, bus_bridge.NewBusBridge(tb.Bus, bridgeFilter(&plugin_space.Config{EngineId: tb.EngineID}, nil)))
	addTestController(t, child, newWorldService(tb.Logger, child, tb.EngineID, ""))

	// Connect a plugin bus to the generation as the plugin host does,
	// recording the plugin in the server ID: the service serves no unnamed
	// lookup.
	pluginBus, _, err := controllerbus_core.NewCoreBus(ctx, tb.Logger)
	if err != nil {
		t.Fatal(err)
	}
	host := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux(bifrost_rpc.NewInvoker(child, bldr_plugin.PluginServerID("test-plugin", ""), true)))))
	info := controller.NewInfo("test/plugin-host", controller.MustParseVersion("0.0.1"), "")
	addTestController(t, pluginBus, bifrost_rpc.NewClientController(tb.Logger, pluginBus, info, host, []string{bldr_plugin.HostServiceIDPrefix}))
	addTestController(t, pluginBus, sdk_world_engine.NewSpaceWorldController(pluginBus))

	// Look up the Space World as a plugin controller does.
	engine, _, engineRef, err := world.ExLookupWorldEngine(ctx, pluginBus, false, tb.EngineID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engineRef.Release)

	// Commit the object in one transaction.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := tx.CreateObject(ctx, "plugin/written", nil)
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(obj)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// An op writing the Space settings is refused as it writes, and its
	// refusal discards the transaction holding an earlier write.
	tx2, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	obj, err = tx2.CreateObject(ctx, "plugin/partial", nil)
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(obj)
	op := unixfs_world.NewFsInitOp(space_world.SpaceSettingsObjectKey, unixfs_world.FSType_FSType_FS_NODE, nil, true, time.Unix(1, 0))
	_, _, err = tx2.ApplyWorldOp(ctx, op, tb.Volume.GetPeerID())
	var rejection *world.OperationRejection
	if !errors.As(err, &rejection) || rejection.Code != space_world_optypes.PluginWriteRefusedCode {
		t.Fatalf("fs-init of settings: error = %v, want rejection %q", err, space_world_optypes.PluginWriteRefusedCode)
	}
	if err := tx2.Commit(ctx); err == nil {
		t.Fatal("transaction committed after a refused op")
	}
	tx2.Discard()

	// The parent's engine sees the write.
	read, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Discard()
	written, found, err := read.GetObject(ctx, "plugin/written")
	world.ReleaseObjectState(written)
	if err != nil || !found {
		t.Fatalf("parent World lacks the plugin's object: found=%v err=%v", found, err)
	}
	partial, found, err := read.GetObject(ctx, "plugin/partial")
	world.ReleaseObjectState(partial)
	if err != nil || found {
		t.Fatalf("parent World kept the refused transaction's write: found=%v err=%v", found, err)
	}

	// A lookup of another engine stays unresolved.
	other, _, otherRef, err := world.ExLookupWorldEngine(ctx, pluginBus, true, "other-engine", nil)
	if err != nil {
		t.Fatal(err)
	}
	if otherRef != nil {
		otherRef.Release()
	}
	if other != nil {
		t.Fatal("plugin resolved an engine other than its Space's")
	}
}

// TestWorldServiceEnforcesClosedPluginTable verifies that SpaceWorldServiceID
// applies the closed plugin access table to typed objects opened from the
// Space World: Question reads pass, while Question.Answer, Sitting.Apply, and
// unlisted services are refused.
func TestWorldServiceEnforcesClosedPluginTable(t *testing.T) {
	// Start a Space World containing Question, Sitting, and custom objects.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	t.Setenv(plugin_access.UnlistedServiceModeEnv, "")
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, obj := range [][2]string{
		{"question/q1", "glados/question"},
		{"sitting/s1", "glados/sitting"},
		{"custom/u1", "example/custom"},
	} {
		st, err := tx.CreateObject(ctx, obj[0], nil)
		if err != nil {
			tx.Discard()
			t.Fatal(err)
		}
		world.ReleaseObjectState(st)
		if err := world_types.SetObjectType(ctx, tx, obj[0], obj[1]); err != nil {
			tx.Discard()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Serve the generation's World service with counting typed-object handlers.
	var listCalls, deniedCalls atomic.Int32
	child, _, err := controllerbus_core.NewCoreBus(ctx, tb.Logger)
	if err != nil {
		t.Fatal(err)
	}
	addTestController(t, child, bus_bridge.NewBusBridge(tb.Bus, bridgeFilter(&plugin_space.Config{EngineId: tb.EngineID}, nil)))
	addTestController(t, child, objecttype_controller.NewController(func(_ context.Context, typeID string) (objecttype.ObjectType, error) {
		switch typeID {
		case "glados/question", "glados/sitting", "example/custom":
			return objecttype.NewObjectType(typeID, func(context.Context, *logrus.Entry, bus.Bus, world.Engine, world.WorldState, string) (srpc.Invoker, func(), error) {
				return srpc.InvokerFunc(func(_, methodID string, strm srpc.Stream) (bool, error) {
					if err := strm.MsgRecv(&s4wave_world.GetEngineInfoRequest{}); err != nil {
						return true, err
					}
					if methodID == "ListQuestions" {
						listCalls.Add(1)
					} else {
						deniedCalls.Add(1)
					}
					return true, strm.MsgSend(&s4wave_world.GetEngineInfoResponse{})
				}), func() {}, nil
			}), nil
		default:
			return nil, nil
		}
	}))
	addTestController(t, child, newWorldService(tb.Logger, child, tb.EngineID, ""))

	// Connect as a Space plugin directly to SpaceWorldServiceID.
	host := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux(bifrost_rpc.NewInvoker(child, bldr_plugin.PluginServerID("space-plugin", ""), true)))))
	rc, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClientWithServiceID(host, sdk_world_engine.SpaceWorldServiceID))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rc.Release)
	rootRef := rc.AccessRootResource()
	t.Cleanup(rootRef.Release)
	rootRPC, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	typedClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(rootRPC)

	// Open each typed object and verify allowed reads vs refused mutations/unlisted services.
	openTyped := func(key string) srpc.Client {
		t.Helper()
		resp, err := typedClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{ObjectKey: key})
		if err != nil {
			t.Fatalf("AccessTypedObject(%s): %v", key, err)
		}
		ref := rc.CreateResourceReference(resp.GetResourceId())
		t.Cleanup(ref.Release)
		c, err := ref.GetClient()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	qRPC := openTyped("question/q1")
	if err := qRPC.ExecCall(ctx, plugin_access.QuestionResourceServiceID, "ListQuestions", &s4wave_world.GetEngineInfoRequest{}, &s4wave_world.GetEngineInfoResponse{}); err != nil {
		t.Fatalf("ListQuestions failed: %v", err)
	}
	for _, tc := range []struct {
		name      string
		client    srpc.Client
		serviceID string
		methodID  string
	}{
		{"Question.Answer", qRPC, plugin_access.QuestionResourceServiceID, "Answer"},
		{"Sitting.Apply", openTyped("sitting/s1"), plugin_access.SittingResourceServiceID, "Apply"},
		{"Unlisted.Mutate", openTyped("custom/u1"), "example.plugin.UnlistedService", "Mutate"},
	} {
		err := tc.client.ExecCall(ctx, tc.serviceID, tc.methodID, &s4wave_world.GetEngineInfoRequest{}, &s4wave_world.GetEngineInfoResponse{})
		if err == nil || !strings.Contains(err.Error(), plugin_access.ErrPluginCallerDenied.Error()) {
			t.Errorf("%s: err=%v, want closed-table refusal", tc.name, err)
		}
	}
	if listCalls.Load() != 1 || deniedCalls.Load() != 0 {
		t.Fatalf("dispatch counts list=%d denied=%d, want 1/0", listCalls.Load(), deniedCalls.Load())
	}
}
