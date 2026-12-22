//go:build !js

package webrtc_test

import (
	"context"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/net/peer"
	signaling "github.com/s4wave/spacewave/net/signaling/rpc"
	signaling_rpc_client "github.com/s4wave/spacewave/net/signaling/rpc/client"
	signaling_server "github.com/s4wave/spacewave/net/signaling/rpc/server"
	"github.com/s4wave/spacewave/net/sim/graph"
	"github.com/s4wave/spacewave/net/sim/tests"
	stream_srpc_client "github.com/s4wave/spacewave/net/stream/srpc/client"
	stream_srpc_server "github.com/s4wave/spacewave/net/stream/srpc/server"
	webrtc "github.com/s4wave/spacewave/net/transport/webrtc"
	"github.com/sirupsen/logrus"
)

var initSimulator = tests.InitSimulator

// addHashedPeer adds a peer with a post-quantum identity, whose ID only hashes
// its key.
func addHashedPeer(t *testing.T, g *graph.Graph) *graph.Peer {
	t.Helper()
	signing, kemPriv, bundle, _, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := graph.AddPeer(g, peer.WrapBundlePrivKey(signing, kemPriv, bundle))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestTransport tests the webrtc transport end to end, between peers whose IDs
// embed their keys and peers whose IDs only hash them.
func TestTransport(t *testing.T) {
	for _, tc := range []struct {
		// name names the case.
		name string
		// dialerHashed gives the dialing peer an ID that hashes its key.
		dialerHashed bool
		// remoteHashed gives the dialed peer an ID that hashes its key.
		remoteHashed bool
	}{
		{"embedded", false, false},
		{"hashed", true, true},
		{"hashed dialer", true, false},
		{"hashed remote", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) { testTransport(t, tc.dialerHashed, tc.remoteHashed) })
	}
}

// testTransport dials p2 from p0 over a signaling server.
func testTransport(t *testing.T, dialerHashed, remoteHashed bool) {
	// Use the test lifetime for the simulated transport network.
	ctx := t.Context()

	// Configure transport logging for the connectivity check.
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Construct the simulated peer graph and peer creation helper.
	g := graph.NewGraph()
	addPeer := func(ctx context.Context, t *testing.T, g *graph.Graph, hashed bool) *graph.Peer {
		if hashed {
			return addHashedPeer(t, g)
		}
		p, err := graph.GenerateAddPeer(ctx, g)
		if err != nil {
			t.Fatal(err.Error())
		}
		return p
	}

	// Describe the endpoint route through the signaling server.
	descrip := `p0 <- [webrtc signal via p1] -> p2`

	// Create p0
	p0 := addPeer(ctx, t, g, dialerHashed)
	p0.AddFactory(func(b bus.Bus) controller.Factory {
		return signaling_rpc_client.NewFactory(b)
	})
	p0.AddFactory(func(b bus.Bus) controller.Factory {
		return webrtc.NewFactory(b)
	})

	// Create the signaling server peer.
	p1 := addPeer(ctx, t, g, false)
	p1.AddFactory(func(b bus.Bus) controller.Factory {
		return signaling_server.NewFactory(b)
	})
	p1.AddConfig("signaling-server", &signaling_server.Config{
		Server: &stream_srpc_server.Config{
			PeerIds:     []string{p1.GetPeerID().String()},
			ProtocolIds: []string{string(signaling.ProtocolID)},
		},
	})

	// Create p2
	p2 := addPeer(ctx, t, g, remoteHashed)
	p2.AddFactory(func(b bus.Bus) controller.Factory {
		return webrtc.NewFactory(b)
	})
	p2.AddFactory(func(b bus.Bus) controller.Factory {
		return signaling_rpc_client.NewFactory(b)
	})

	// Configure the peers that will contact each other via the signaling server.
	signalingID := "webrtc-signaling"
	signalClientConf := &signaling_rpc_client.Config{
		SignalingId: signalingID,
		Client: &stream_srpc_client.Config{
			ServerPeerIds: []string{p1.GetPeerID().String()},
		},
	}
	p0.AddConfig("signaling-client", signalClientConf)
	p2.AddConfig("signaling-client", signalClientConf)

	// Enable WebRTC transport dialing between the endpoint peers.
	webrtcTptConf := &webrtc.Config{
		SignalingId: signalingID,
		AllPeers:    true,
		BlockPeers:  []string{p1.GetPeerID().String()},
		Verbose:     true,
	}
	p0.AddConfig("webrtc-tpt", webrtcTptConf)
	p2.AddConfig("webrtc-tpt", webrtcTptConf)

	// Connect the initiating peer to the signaling server LAN.
	lan1 := graph.AddLAN(g)
	lan1.AddPeer(g, p0)
	lan1.AddPeer(g, p1)

	// Connect the remote peer to the signaling server LAN.
	lan2 := graph.AddLAN(g)
	lan2.AddPeer(g, p1)
	lan2.AddPeer(g, p2)

	// Start the peer simulator for the configured network.
	sim := initSimulator(t, ctx, le, g)

	// Verify endpoint connectivity through the WebRTC transport.
	le.Infof("attempting to dial %v", descrip)
	if err := sim.GetPeerByID(p0.GetPeerID()).TestConnectivity(ctx, sim.GetPeerByID(p2.GetPeerID())); err != nil {
		t.Fatal(err.Error())
	}

	// Report successful transport connectivity.
	le.Info("tests successful")
}
