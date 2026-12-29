//go:build !js && !tinygo

package space_exec

import (
	"context"
	"strings"
	"testing"
	"time"

	frontend "github.com/s4wave/spacewave/bldr/frontend"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	net_testbed "github.com/s4wave/spacewave/net/testbed"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	"github.com/s4wave/spacewave/net/transport/inproc"
	uuid "github.com/satori/go.uuid"
	"github.com/sirupsen/logrus"
)

// TestPluginFrontendRefusesWithoutSandboxRuntime verifies that a live plugin
// frontend execution queued on a Worker without a sandbox runtime fails closed
// with ErrSandboxRuntimeRequired and never starts an unsandboxed host compiler.
func TestPluginFrontendRefusesWithoutSandboxRuntime(t *testing.T) {
	// Set up peer transport and a Worker registry with no sandbox runtime.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	peers := pluginFrontendPeers(t, ctx)
	author, device := peers[0], peers[1]
	tb, _ := setupIntegrationTest(t, NewDefaultRegistryWithBus(device.Bus))

	// Register the device peer on the execution controller bus.
	nativePeer, err := peer.NewPeer(device.PrivKey)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, nativePeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releasePeer()
	sender := device.PeerID

	// Seed a live frontend project and queue an execution on the no-sandbox Worker.
	const sourceKey = "projects/live-nosbx"
	const config = `{"id":"colors","manifests":{"colors":{"builder":{"id":"bldr/plugin/compiler/js","config":{"modules":[{"kind":"JS_MODULE_KIND_FRONTEND","path":"./Viewer.ts"}]}}}}}`
	createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(config))
	object, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	source, err := forge_value.NewWorldObjectSnapshot(ctx, object, tb.WorldState)
	world.ReleaseObjectState(object)
	if err != nil {
		t.Fatal(err)
	}
	buildConfig := &PluginBuildConfig{
		ManifestId:          "colors",
		FrontendId:          uuid.NewV4().String(),
		FrontendPeerId:      author.PeerID.String(),
		FrontendRoutePrefix: frontend.ServiceRoutePrefix("test/" + frontend.SRPCFrontendServiceID),
	}
	data, err := buildConfig.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	const executionKey = "plugin-builds/live-nosbx"
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, executionKey, BuildPluginConfigID, data,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)}})
	_, executionRef, err := execution_controller.StartControllerWithConfig(ctx, tb.Bus,
		execution_controller.NewConfig(tb.EngineID, executionKey, sender, &forge_target.InputWorld{EngineId: tb.EngineID}))
	if err != nil {
		t.Fatal(err)
	}
	defer executionRef.Release()

	// Wait for execution completion and verify fail-closed refusal.
	completed, err := forge_execution.WaitExecutionComplete(ctx, tb.Logger, tb.WorldState, executionKey)
	if err != nil {
		t.Fatal(err)
	}
	if completed.GetResult().GetSuccess() {
		t.Fatal("live frontend unexpectedly succeeded without a sandbox runtime")
	}
	if !strings.Contains(completed.GetResult().GetFailError(), ErrSandboxRuntimeRequired.Error()) {
		t.Fatalf("live frontend fail error = %q, want %q", completed.GetResult().GetFailError(), ErrSandboxRuntimeRequired.Error())
	}
}

// pluginFrontendPeers connects the real encrypted transport between two Sessions.
func pluginFrontendPeers(t *testing.T, ctx context.Context) []*net_testbed.Testbed {
	// Mark the helper and create the three peer testbeds.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	var peers []*net_testbed.Testbed
	var transports []*inproc.Inproc
	for range 3 {
		peer, err := net_testbed.NewTestbed(ctx, le, net_testbed.TestbedOpts{NoEcho: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(peer.Release)
		peers = append(peers, peer)
	}

	// Wire each peer's inproc transport with dialers to the other peers.
	for _, peer := range peers {
		dialers := make(map[string]*dialer.DialerOpts)
		for _, other := range peers {
			if peer != other {
				dialers[other.PeerID.String()] = &dialer.DialerOpts{Address: inproc.NewAddr(other.PeerID).String()}
			}
		}
		ctrl := inproc.BuildInprocController(le, peer.Bus, peer.PeerID, &inproc.Config{
			TransportPeerId: peer.PeerID.String(),
			Dialers:         dialers,
		})
		release, err := peer.Bus.AddController(ctx, ctrl, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		transport, err := ctrl.GetTransport(ctx)
		if err != nil {
			t.Fatal(err)
		}
		transports = append(transports, transport.(*inproc.Inproc))
	}

	// Connect every transport pair so the peers form a mesh.
	for _, transport := range transports {
		for _, other := range transports {
			if transport != other {
				transport.ConnectToInproc(ctx, other)
			}
		}
	}
	return peers
}
