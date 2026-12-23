package plugin_host

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/echo"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

func TestPluginHostServerResolvesCallerInstance(t *testing.T) {
	s := &PluginHostServer{pluginID: "core", instanceKey: "space-a", registrationInstanceKey: "space-a", hostExportPluginIDs: []string{"core"}}
	if got, err := s.loadInstanceKey("p", "", selectsNoBuild); err != nil || got != "space-a" {
		t.Fatalf("unqualified instance = %q, %v, want space-a", got, err)
	}
	if got, err := s.loadInstanceKey("p", "vm-1", selectsNoBuild); err != nil || got != "vm-1" {
		t.Fatalf("qualified instance = %q, %v, want vm-1", got, err)
	}
	s.pluginID = "p"
	if _, err := s.loadInstanceKey("p", "vm-1", selectsNoBuild); err == nil {
		t.Fatal("a plugin outside the host exports named another instance")
	}
}

// TestPluginRpcMissingManifestFails keeps an exact RPC from becoming an ordinary
// instance demand that waits forever for the newest version of the plugin.
func TestPluginRpcMissingManifestFails(t *testing.T) {
	// Bound the test with a three second timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Start a bus and serve the plugin host over an in-memory pipe.
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	root, err := hash.Sum(hash.RecommendedHashType, []byte("missing executable"))
	if err != nil {
		t.Fatal(err)
	}
	mux := srpc.NewMux()
	if err := plugin.SRPCRegisterPluginHost(mux, &PluginHostServer{b: b, le: le, pluginID: "caller", hostExportPluginIDs: []string{"caller"}}); err != nil {
		t.Fatal(err)
	}

	// The exact-manifest RPC must settle with an unavailable error.
	host := plugin.NewSRPCPluginHostClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	client := rpcstream.NewRpcStreamClient(host.PluginRpc,
		plugin.BuildPluginRpcComponentID("colors", "space-a", root.MarshalString()), true)
	_, err = echo.NewSRPCEchoerClient(client).Echo(ctx, &echo.EchoMsg{Body: "exact"})
	if err == nil || !strings.Contains(err.Error(), "unavailable") || ctx.Err() != nil {
		t.Fatalf("missing executable did not settle: %v (caller: %v)", err, ctx.Err())
	}
}

// TestHostPluginBuildSelectionRefused checks no plugin runs a build of a host
// plugin and only a host plugin reads one's files. A manifest root in a
// PluginRpc component ID is refused at once for every caller, and in a
// PluginFsRpc artifact ID for a plugin outside the host set, at the
// scheduler's own key and at the caller's Space key. A root a resolver serves,
// as the scheduler's files resolver does for a root linked in its World, is
// refused before any lookup reaches that resolver, and served to a host
// plugin.
func TestHostPluginBuildSelectionRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	root, err := hash.Sum(hash.RecommendedHashType, []byte("pinned core"))
	if err != nil {
		t.Fatal(err)
	}
	const corePluginID = "spacewave-core"
	hostSet := []string{corePluginID, "spacewave-app"}
	pinned := plugin.PluginArtifactID(corePluginID, root.MarshalString())
	callers := []struct{ name, pluginID, key string }{
		{"plugin outside the host set, own key", "attacker", ""},
		{"plugin outside the host set, Space key", "attacker", "space-a"},
		{"host plugin", "spacewave-app", ""},
	}
	newServer := func(pluginID, key string) *PluginHostServer {
		return NewPluginHostServer(ctx, b, le, PluginHostServerConfig{
			PluginID:                pluginID,
			InstanceKey:             key,
			RegistrationInstanceKey: key,
			HostExportPluginIDs:     hostSet,
		})
	}

	// Refuse each selection at once while no resolver serves the root.
	for _, caller := range callers {
		mux := srpc.NewMux()
		if err := plugin.SRPCRegisterPluginHost(mux, newServer(caller.pluginID, caller.key)); err != nil {
			t.Fatal(err)
		}
		host := plugin.NewSRPCPluginHostClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
		entries := []struct {
			name   string
			client srpc.Client
		}{
			{"PluginRpc", rpcstream.NewRpcStreamClient(host.PluginRpc, plugin.BuildPluginRpcComponentID(corePluginID, caller.key, root.MarshalString()), true)},
		}
		if caller.pluginID != "spacewave-app" {
			entries = append(entries, struct {
				name   string
				client srpc.Client
			}{"PluginFsRpc", rpcstream.NewRpcStreamClient(host.PluginFsRpc, plugin.PluginAssetsFsId(pinned), true)})
		}
		for _, entry := range entries {
			start := time.Now()
			_, err := echo.NewSRPCEchoerClient(entry.client).Echo(ctx, &echo.EchoMsg{Body: "pinned"})
			took := time.Since(start)
			t.Logf("%s, %s: %v (%s)", caller.name, entry.name, err, took.Round(time.Millisecond))
			if err == nil || !strings.Contains(err.Error(), "may not select a build of host plugin") || took > 500*time.Millisecond {
				t.Errorf("%s, %s: want a refusal at once, got %v after %s", caller.name, entry.name, err, took)
			}
		}
	}

	// Serve the pinned files as the scheduler's files resolver does for a
	// root linked in its World, counting the lookups that reach it.
	assetsID := plugin.PluginAssetsFsId(pinned)
	files := &countingFilesController{
		Controller: unixfs_access.NewController(le, b,
			controller.NewInfo("test/"+assetsID, controller.MustParseVersion("0.0.1"), "linked plugin files"),
			[]string{assetsID}, func(context.Context, func()) (*unixfs.FSHandle, func(), error) {
				return nil, nil, errors.New("unused")
			}),
		id: assetsID,
	}
	releaseFiles, err := b.AddController(ctx, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFiles()

	// A plugin outside the host set is refused before any lookup; a host
	// plugin reads the files.
	for _, caller := range callers {
		srv := newServer(caller.pluginID, caller.key)
		before := files.lookups.Load()
		ref, tracker, _ := srv.pluginFsTracker.AddKeyRef(pinned)
		_, err := tracker.resultPromiseCtr.Await(ctx)
		ref.Release()
		lookups := files.lookups.Load() - before
		t.Logf("%s, linked root: %v, %d lookups", caller.name, err, lookups)
		if caller.pluginID == "spacewave-app" {
			if err != nil || lookups == 0 {
				t.Errorf("%s, linked root: want the files, got %v after %d lookups", caller.name, err, lookups)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "may not select a build of host plugin") || lookups != 0 {
			t.Errorf("%s, linked root: want a refusal before any lookup, got %v after %d lookups", caller.name, err, lookups)
		}
	}
}

// countingFilesController counts the AccessUnixFS lookups of one filesystem.
type countingFilesController struct {
	*unixfs_access.Controller
	// id is the filesystem ID whose lookups are counted.
	id string
	// lookups counts the AccessUnixFS directives for id.
	lookups atomic.Int32
}

// HandleDirective counts a lookup of the filesystem, then resolves it.
func (c *countingFilesController) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	if d, ok := inst.GetDirective().(unixfs_access.AccessUnixFS); ok && d.AccessUnixFSID() == c.id {
		c.lookups.Add(1)
	}
	return c.Controller.HandleDirective(ctx, inst)
}

// TestLoadPluginRefusesBorrowedPeer keeps a plugin from selecting another peer
// whose approvals would admit the roots it asks to load: only a plugin the
// scheduler trusts to run plugins on its hosts may select one.
func TestLoadPluginRefusesBorrowedPeer(t *testing.T) {
	// Bound the test and start a bus with no LoadPlugin resolver, so an
	// accepted load answers not running once its directive goes idle.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	root, err := hash.Sum(hash.RecommendedHashType, []byte("approved root"))
	if err != nil {
		t.Fatal(err)
	}
	ref := &bldr_manifest.ManifestRef{ManifestRef: &bucket.ObjectRef{RootRef: &block.BlockRef{Hash: root}}}

	// load sends one LoadPlugin request from caller and returns the first
	// response or the refusal.
	load := func(caller string, namesPeers bool, peerID string) error {
		srv := NewPluginHostServer(ctx, b, le, PluginHostServerConfig{
			PluginID:   caller,
			NamesPeers: namesPeers,
		})
		mux := srpc.NewMux()
		if err := plugin.SRPCRegisterPluginHost(mux, srv); err != nil {
			t.Fatal(err)
		}
		host := plugin.NewSRPCPluginHostClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
		strm, err := host.LoadPlugin(ctx, &plugin.LoadPluginRequest{
			PluginId:  "colors",
			Manifests: []*bldr_manifest.ManifestRef{ref},
			PeerId:    peerID,
		})
		if err != nil {
			return err
		}
		defer strm.Close()
		_, err = strm.Recv()
		return err
	}

	// A plugin outside the trusted set that selects a peer is refused.
	err = load("space-plugin", false, "session-peer")
	if err == nil || !strings.Contains(err.Error(), "may not name the approving peer") {
		t.Fatalf("untrusted caller naming a peer: %v, want refused", err)
	}

	// The same plugin selecting no peer loads, as does a trusted plugin
	// that forwards a session's load selecting the session's peer.
	if err := load("space-plugin", false, ""); err != nil {
		t.Fatalf("untrusted caller naming no peer: %v", err)
	}
	if err := load("spacewave-core", true, "session-peer"); err != nil {
		t.Fatalf("trusted caller naming a peer: %v", err)
	}
}

// TestHostBusInvokerMissingFrontendFails verifies that a host plugin probing
// an absent Frontend service settles immediately instead of waiting until
// caller timeout.
func TestHostBusInvokerMissingFrontendFails(t *testing.T) {
	// Start a bus with no Frontend service registered.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}

	// Invoke each Frontend service ID form through the host bus invoker.
	s := &PluginHostServer{b: b, le: le, pluginID: "web", hostExportPluginIDs: []string{"web"}}
	mux := srpc.NewMux(s.HostBusInvoker(nil))
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))
	for _, svcID := range []string{
		bldr_frontend.SRPCFrontendServiceID,
		"devtool/" + bldr_frontend.SRPCFrontendServiceID,
		bldr_frontend.AttachedServicePrefix + "sess/" + bldr_frontend.SRPCFrontendServiceID,
	} {
		fc := bldr_frontend.NewSRPCFrontendClientWithServiceID(client, svcID)
		strm, err := fc.Fetch(ctx)
		if err == nil {
			_, err = strm.Recv()
			_ = strm.Close()
		}
		if err == nil || ctx.Err() != nil {
			t.Fatalf("service %q did not settle immediately: err=%v ctx=%v", svcID, err, ctx.Err())
		}
	}
}
