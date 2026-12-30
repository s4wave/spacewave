package resource_objecttype_registry

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	resource_server "github.com/s4wave/spacewave/resource/server"
	sdk_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	sdk_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	objecttype_controller "github.com/s4wave/spacewave/sdk/world/objecttype/controller"
	"github.com/sirupsen/logrus"
)

// lentEngineProbeHandler receives an owner-lent World engine in
// InvokeObjectType and attempts allowed and disallowed typed-object calls on it.
type lentEngineProbeHandler struct {
	// results records errors returned by each attempted RPC on the lent engine.
	listQuestionsErr  error
	answerQuestionErr error
	sittingApplyErr   error
	unlistedErr       error
}

// InvokeObjectType exercises AccessTypedObject on the owner-lent World engine.
func (h *lentEngineProbeHandler) InvokeObjectType(ctx context.Context, req *sdk_registry.InvokeObjectTypeRequest) (*sdk_registry.InvokeObjectTypeResponse, error) {
	// Resolve the attached owner-lent World engine client.
	resources, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	engineRPC, err := resources.GetAttachedResource(req.GetAttachedEngineResourceId())
	if err != nil {
		return nil, err
	}
	typedClient := sdk_world.NewSRPCTypedObjectResourceServiceClient(engineRPC)

	// Open the Question typed object and call ListQuestions (allowed) and Answer (refused).
	qResp, err := typedClient.AccessTypedObject(ctx, &sdk_world.AccessTypedObjectRequest{ObjectKey: "question/q1"})
	if err != nil {
		return nil, errors.Wrap(err, "access question typed object")
	}
	qRPC, err := resources.GetAttachedResource(qResp.GetResourceId())
	if err != nil {
		return nil, err
	}
	h.listQuestionsErr = qRPC.ExecCall(ctx, plugin_access.QuestionResourceServiceID, "ListQuestions", &testPingMessage{}, &testPingMessage{})
	h.answerQuestionErr = qRPC.ExecCall(ctx, plugin_access.QuestionResourceServiceID, "Answer", &testPingMessage{}, &testPingMessage{})

	// Open the Sitting typed object and call Apply (refused).
	sResp, err := typedClient.AccessTypedObject(ctx, &sdk_world.AccessTypedObjectRequest{ObjectKey: "sitting/s1"})
	if err != nil {
		return nil, errors.Wrap(err, "access sitting typed object")
	}
	sRPC, err := resources.GetAttachedResource(sResp.GetResourceId())
	if err != nil {
		return nil, err
	}
	h.sittingApplyErr = sRPC.ExecCall(ctx, plugin_access.SittingResourceServiceID, "Apply", &testPingMessage{}, &testPingMessage{})

	// Open an unlisted typed object service and call it (refused in default enforce mode).
	uResp, err := typedClient.AccessTypedObject(ctx, &sdk_world.AccessTypedObjectRequest{ObjectKey: "custom/u1"})
	if err != nil {
		return nil, errors.Wrap(err, "access unlisted typed object")
	}
	uRPC, err := resources.GetAttachedResource(uResp.GetResourceId())
	if err != nil {
		return nil, err
	}
	h.unlistedErr = uRPC.ExecCall(ctx, "example.plugin.UnlistedTypedService", "Mutate", &testPingMessage{}, &testPingMessage{})

	// Return a minimal child resource so the bridge invocation completes cleanly.
	id, err := resources.AddResource(srpc.NewMux(), nil)
	if err != nil {
		return nil, err
	}
	return &sdk_registry.InvokeObjectTypeResponse{ResourceId: id}, nil
}

// spaceServedInvoker is a typed object served by the Space's own installation of
// third-party-plugin.
type spaceServedInvoker struct {
	srpc.Invoker
}

// ServingPlugin returns the Space installation's identity.
func (*spaceServedInvoker) ServingPlugin() (string, string) {
	return "third-party-plugin", "space/local/acct/s1"
}

// TestLentOwnerEngineEnforcesClosedPluginTable proves that when BridgeController
// lends the Space owner's World engine to a plugin's ObjectType handler, the
// closed plugin access table propagates to every child typed-object handle:
// ListQuestions is admitted, while Question.Answer, Sitting.Apply, and unlisted
// services are refused before reaching the underlying handlers. The probe
// registers globally, so its claim to be third-party-plugin is unproven and must
// not open the unlisted service the Space's third-party-plugin serves.
func TestLentOwnerEngineEnforcesClosedPluginTable(t *testing.T) {
	// Create a World with Question, Sitting, and custom objects.
	ctx := t.Context()
	t.Setenv(plugin_access.UnlistedServiceModeEnv, "")
	tb := world_testbed.MustDefault(t, ctx)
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

	// Register typed-object handlers that count every call reaching them.
	var listCalls, answerCalls, sittingCalls, unlistedCalls atomic.Int32
	pingInvoker := func(counter *atomic.Int32) srpc.Invoker {
		return srpc.InvokerFunc(func(_, _ string, strm srpc.Stream) (bool, error) {
			if err := strm.MsgRecv(&testPingMessage{}); err != nil {
				return true, err
			}
			counter.Add(1)
			return true, strm.MsgSend(&testPingMessage{})
		})
	}
	questionInvoker := srpc.InvokerFunc(func(serviceID, methodID string, strm srpc.Stream) (bool, error) {
		if err := strm.MsgRecv(&testPingMessage{}); err != nil {
			return true, err
		}
		if methodID == "ListQuestions" {
			listCalls.Add(1)
		} else {
			answerCalls.Add(1)
		}
		return true, strm.MsgSend(&testPingMessage{})
	})
	typeCtrl := objecttype_controller.NewController(func(_ context.Context, typeID string) (objecttype.ObjectType, error) {
		switch typeID {
		case "glados/question":
			return objecttype.NewObjectType(typeID, func(context.Context, *logrus.Entry, bus.Bus, world.Engine, world.WorldState, string) (srpc.Invoker, func(), error) {
				return questionInvoker, func() {}, nil
			}), nil
		case "glados/sitting":
			return objecttype.NewObjectType(typeID, func(context.Context, *logrus.Entry, bus.Bus, world.Engine, world.WorldState, string) (srpc.Invoker, func(), error) {
				return pingInvoker(&sittingCalls), func() {}, nil
			}), nil
		case "example/custom":
			return objecttype.NewObjectType(typeID, func(context.Context, *logrus.Entry, bus.Bus, world.Engine, world.WorldState, string) (srpc.Invoker, func(), error) {
				return &spaceServedInvoker{Invoker: pingInvoker(&unlistedCalls)}, func() {}, nil
			}), nil
		default:
			return nil, nil
		}
	})
	typeRel, err := tb.Bus.AddController(ctx, typeCtrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(typeRel)

	// Register the probe plugin handler on the real ObjectType bridge.
	registry, resources, client := newRegistryResourceClient(t, ctx)
	t.Cleanup(resources.Release)
	probe := &lentEngineProbeHandler{}
	handlerRoot := srpc.NewMux()
	if err := sdk_registry.SRPCRegisterObjectTypeHandlerService(handlerRoot, probe); err != nil {
		t.Fatal(err)
	}
	handlerService := srpc.NewMux()
	if err := resource_server.NewResourceServer(handlerRoot, "").Register(handlerService); err != nil {
		t.Fatal(err)
	}
	handlerID, err := resources.AttachResource(ctx, "probe-handler", handlerService)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.RegisterObjectType(ctx, &sdk_registry.RegisterObjectTypeRequest{
		TypeId: "test/probe", PluginId: "third-party-plugin", AttachedHandlerResourceId: handlerID,
	})
	if err != nil {
		t.Fatal(err)
	}
	logger := logrus.NewEntry(logrus.New())
	bridgeRel, err := tb.Bus.AddController(ctx, NewBridgeController(logger, tb.Bus, registry), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bridgeRel)

	// Invoke the plugin handler with the Space owner's participant identity (as in GLaDOS PR 764).
	typed, ref, err := objecttype.ExLookupObjectType(ctx, tb.Bus, "test/probe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	ownerPeer := peer.ID("\x00\x05owner")
	ownerCtx := objecttype.WithCaller(ctx, objecttype.Caller{
		PeerID: ownerPeer.String(),
		Participant: &sobject.SOParticipantConfig{
			PeerId: "shared-object-owner-peer",
			Role:   sobject.SOParticipantRole_SOParticipantRole_OWNER,
		},
	})
	ownerCtx = objecttype.WithEngineID(ownerCtx, "space/local/acct/s1")
	_, cleanup, err := typed.GetFactory()(ownerCtx, logger, tb.Bus, tb.Engine, nil, "probe/obj")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)

	// Verify ListQuestions succeeded while Answer, Sitting.Apply, and unlisted calls were refused.
	if probe.listQuestionsErr != nil {
		t.Fatalf("ListQuestions on lent owner engine failed: %v", probe.listQuestionsErr)
	}
	for name, gotErr := range map[string]error{
		"Question.Answer": probe.answerQuestionErr,
		"Sitting.Apply":   probe.sittingApplyErr,
		"Unlisted.Mutate": probe.unlistedErr,
	} {
		if gotErr == nil || !strings.Contains(gotErr.Error(), plugin_access.ErrPluginCallerDenied.Error()) {
			t.Errorf("%s on lent owner engine: err=%v, want closed-table refusal", name, gotErr)
		}
	}
	if listCalls.Load() != 1 || answerCalls.Load() != 0 || sittingCalls.Load() != 0 || unlistedCalls.Load() != 0 {
		t.Fatalf("dispatch counts list=%d answer=%d sitting=%d unlisted=%d, want 1/0/0/0",
			listCalls.Load(), answerCalls.Load(), sittingCalls.Load(), unlistedCalls.Load())
	}
}
