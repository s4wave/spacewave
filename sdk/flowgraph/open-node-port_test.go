//go:build !js

package s4wave_flowgraph_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/echo"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_srpc_server "github.com/s4wave/spacewave/net/stream/srpc/server"
	net_testbed "github.com/s4wave/spacewave/net/testbed"
	"github.com/s4wave/spacewave/net/transport/inproc"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// TestOpenNodePortMultiReplicaCopyTargeting verifies default primary placement
// routing, explicit non-primary replica copy targeting, concurrent targeting
// under -race, and fail-closed rejection for unknown, unplaced, offline, and
// control-byte-tainted target Device keys.
func TestOpenNodePortMultiReplicaCopyTargeting(t *testing.T) {
	// Set up an in-memory World and an in-process authenticated peer network.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	tb := world_testbed.MustDefault(t, ctx)

	const graphKey = "flowgraph/replicas"
	const nodeID = "pod"
	const portName = "logs"
	protocolID, err := s4wave_flowgraph.NodePortProtocolID(graphKey, nodeID, portName)
	if err != nil {
		t.Fatal(err)
	}

	// Start a granting caller Session and two live replica Device Sessions on
	// the same inproc network, plus an unlinked offline peer identity.
	network := inproc.NewNetwork()
	callerSession, callerBus := startReplicaSession(t, ctx, le, network)
	replicaASession, _ := startReplicaSession(t, ctx, le, network)
	replicaBSession, _ := startReplicaSession(t, ctx, le, network)
	offlinePeer, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	unplacedPeer, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}

	// Mount distinct Echoer services on replica A, replica B, and the local caller Session.
	mountReplicaEcho(t, ctx, le, replicaASession.GetChildBus(), protocolID, "replica-a")
	mountReplicaEcho(t, ctx, le, replicaBSession.GetChildBus(), protocolID, "replica-b")
	mountReplicaEcho(t, ctx, le, callerSession.GetChildBus(), protocolID, "replica-self")

	// Establish authenticated links from the granting Session to both online replicas.
	for _, targetPeer := range []peer.ID{replicaASession.GetPeerID(), replicaBSession.GetPeerID()} {
		_, linkRef, linkErr := callerSession.GetChildBus().AddDirective(ctx, link.NewEstablishLinkWithPeer(callerSession.GetPeerID(), targetPeer), nil)
		if linkErr != nil {
			t.Fatal(linkErr)
		}
		t.Cleanup(linkRef.Release)
		waitSessionPeerOnline(t, ctx, callerSession, targetPeer)
	}

	// Seed the World with Device objects and a multi-replica node placed on
	// device/replica-a (canonical .First()), device/replica-b, device/replica-offline,
	// and device/replica-self, while leaving device/unplaced out of placements.
	tx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	devices := map[string]string{
		"device/replica-a":       replicaASession.GetPeerID().String(),
		"device/replica-b":       replicaBSession.GetPeerID().String(),
		"device/replica-offline": offlinePeer.GetPeerID().String(),
		"device/replica-self":    callerSession.GetPeerID().String(),
		"device/unplaced":        unplacedPeer.GetPeerID().String(),
	}
	for devKey, peerStr := range devices {
		obj, _, createErr := world.CreateWorldObject(ctx, tx, devKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_device.Device{PeerId: peerStr, Label: devKey}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if createErr != nil {
			t.Fatal(createErr)
		}
		if err := world_types.SetObjectType(ctx, tx, devKey, s4wave_device.DeviceTypeID); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "replicas"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, graphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			nodeID: {
				TypeId:               "k8s/pod",
				RequirementsPresence: &s4wave_flowgraph.FlowgraphNode_Requirements{Requirements: &s4wave_flowgraph.FlowgraphRequirements{Replicas: 4}},
				Ports: []*s4wave_flowgraph.FlowgraphPort{{
					Name:      portName,
					Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
					TypeId:    "stream",
				}},
			},
		},
		SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
			nodeID: {
				Copies: []*s4wave_flowgraph.FlowgraphPlacement{
					{Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/replica-b"},
					{Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/replica-a"},
					{Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/replica-offline"},
					{Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/replica-self"},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Serve FlowgraphResource bound to the granting caller Session.
	resource := s4wave_flowgraph.NewFlowgraphResource(
		tb.WorldState,
		tb.Engine,
		callerBus,
		tb.EngineID,
		graphKey,
		callerSession.GetPeerID(),
		nil,
	)
	client := s4wave_flowgraph.NewSRPCFlowgraphResourceServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux()))),
	)

	// Default OpenNodePort (unset target Device) preserves canonical .First() routing to replica-a.
	defaultPort, err := s4wave_flowgraph.OpenNodePort(client, nodeID, portName)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := echo.NewSRPCEchoerClient(defaultPort).Echo(ctx, &echo.EchoMsg{Body: "ping"})
	if err != nil || reply.GetBody() != "replica-a:ping" {
		t.Fatalf("default OpenNodePort reply = %v, %v; want replica-a:ping", reply, err)
	}

	// Explicit OpenNodePortOnDevice reaches both primary, non-primary, and local self copies concurrently.
	var wg sync.WaitGroup
	targets := []struct {
		deviceKey string
		want      string
	}{
		{deviceKey: "device/replica-a", want: "replica-a:hello"},
		{deviceKey: "device/replica-b", want: "replica-b:hello"},
		{deviceKey: "device/replica-self", want: "replica-self:hello"},
	}
	for _, tc := range targets {
		wg.Go(func() {
			for range 4 {
				portClient, openErr := s4wave_flowgraph.OpenNodePortOnDevice(client, nodeID, portName, tc.deviceKey)
				if openErr != nil {
					t.Errorf("OpenNodePortOnDevice(%q): %v", tc.deviceKey, openErr)
					return
				}
				got, callErr := echo.NewSRPCEchoerClient(portClient).Echo(ctx, &echo.EchoMsg{Body: "hello"})
				if callErr != nil || got.GetBody() != tc.want {
					t.Errorf("OpenNodePortOnDevice(%q) = %v, %v; want %q", tc.deviceKey, got, callErr, tc.want)
					return
				}
			}
		})
	}
	wg.Wait()

	// Reject unknown, unplaced, and offline target Devices fail-closed.
	for _, tc := range []struct {
		name      string
		deviceKey string
		wantErr   string
	}{
		{name: "unknown device", deviceKey: "device/missing", wantErr: "not placed on target Device"},
		{name: "unplaced device", deviceKey: "device/unplaced", wantErr: "not placed on target Device"},
		{name: "offline device", deviceKey: "device/replica-offline", wantErr: "target Device is offline"},
	} {
		portClient, openErr := s4wave_flowgraph.OpenNodePortOnDevice(client, nodeID, portName, tc.deviceKey)
		if openErr != nil {
			t.Fatalf("%s: OpenNodePortOnDevice unexpected client error: %v", tc.name, openErr)
		}
		_, callErr := echo.NewSRPCEchoerClient(portClient).Echo(ctx, &echo.EchoMsg{Body: "must-fail"})
		if callErr == nil || !strings.Contains(callErr.Error(), tc.wantErr) {
			t.Fatalf("%s: err = %v, want substring %q", tc.name, callErr, tc.wantErr)
		}
	}

	// Reject raw control bytes and untrimmed keys before trimming on both client and raw server routes.
	badKeys := []string{
		"",
		" ",
		" device/replica-b",
		"device/replica-b ",
		"device/replica-b\n",
		"\tdevice/replica-b",
		"device/replica-b\r",
		"device/replica-b\x00",
		"device/replica-b\x1f",
		"device/replica-b\x7f",
	}
	for _, bad := range badKeys {
		if _, openErr := s4wave_flowgraph.OpenNodePortOnDevice(client, nodeID, portName, bad); openErr == nil {
			t.Fatalf("OpenNodePortOnDevice accepted malformed deviceKey %q", bad)
		}
		rawClient := rpcstream.NewRpcStreamClient(client.OpenNodePort, nodeID+"/"+portName+"/"+bad, true)
		if _, callErr := echo.NewSRPCEchoerClient(rawClient).Echo(ctx, &echo.EchoMsg{Body: "must-fail"}); callErr == nil {
			t.Fatalf("server OpenNodePort accepted malformed raw route for deviceKey %q", bad)
		}
	}
	if _, openErr := s4wave_flowgraph.OpenNodePort(client, nodeID+"\n", portName); openErr == nil {
		t.Fatal("OpenNodePort accepted control byte in nodeID")
	}
	if _, openErr := s4wave_flowgraph.OpenNodePort(client, nodeID, portName+"\r"); openErr == nil {
		t.Fatal("OpenNodePort accepted control byte in port")
	}
}

// startReplicaSession starts an authenticated in-process SessionTransport peer.
func startReplicaSession(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	network *inproc.Network,
) (*transport.SessionTransport, bus.Bus) {
	t.Helper()
	peerCtx, cancel := context.WithCancel(ctx)
	ntb, err := net_testbed.NewTestbed(peerCtx, le, net_testbed.TestbedOpts{NoEcho: true})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	st, err := transport.NewSessionTransport(le, ntb.Bus, ntb.PrivKey, "", "", transport.WithInprocNetwork(network))
	if err != nil {
		cancel()
		ntb.Release()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- st.Execute(peerCtx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		ntb.Release()
	})
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	return st, ntb.Bus
}

// mountReplicaEcho registers a prefixed SRPC Echoer on childBus at protocolID.
func mountReplicaEcho(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	childBus bus.Bus,
	protocolID protocol.ID,
	prefix string,
) {
	t.Helper()
	mux := srpc.NewMux()
	if err := echo.SRPCRegisterEchoer(mux, newPrefixEchoServer(prefix)); err != nil {
		t.Fatal(err)
	}
	info := controller.NewInfo("test/replica-echo/"+prefix, controller.MustParseVersion("0.0.1"), "replica echo server")
	srv := stream_srpc_server.NewServerWithMux(childBus, le, info, mux, []protocol.ID{protocolID}, nil, true)
	release, err := childBus.AddController(ctx, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// waitSessionPeerOnline blocks until session reports a live link to target.
func waitSessionPeerOnline(t *testing.T, ctx context.Context, session *transport.SessionTransport, target peer.ID) {
	t.Helper()
	for {
		_, linked, waitChs := session.PeerPathWithWait(target)
		if linked {
			return
		}
		if err := broadcast.WaitAny(ctx, waitChs...); err != nil {
			t.Fatalf("timed out waiting for peer %s to come online: %v", target, err)
		}
	}
}
