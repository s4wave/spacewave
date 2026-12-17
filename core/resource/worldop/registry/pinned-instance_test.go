package resource_worldop_registry

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/hash"
	registry "github.com/s4wave/spacewave/sdk/worldop/registry"
	"github.com/sirupsen/logrus"
)

// TestPinnedOperationKeepsInstallation checks that a pinned operation runs its
// retained executable in the installation that registers its handler for the
// engine, and in the global binding when no installation does.
func TestPinnedOperationKeepsInstallation(t *testing.T) {
	// Open a World testbed and hash the retained executable's identity.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	le := logrus.NewEntry(logrus.New())
	oldHash, err := hash.Sum(hash.RecommendedHashType, []byte("old executable"))
	if err != nil {
		t.Fatal(err)
	}
	root := oldHash.MarshalString()

	// Serve the same executable root differently in each installation and
	// globally, so the effect shows where the operation ran.
	client := func(key string) srpc.Client {
		return handlerClient(t, &pinnedTestHandler{key: key})
	}
	load := &testWorldOpPluginLoadController{
		manifests: map[string]srpc.Client{root: client("pinned/global")},
		instancedManifests: map[string]map[string]srpc.Client{
			tb.EngineID: {root: client("pinned/installation")},
			"space/b":   {root: client("pinned/other-installation")},
		},
	}
	release, err := tb.Bus.AddController(ctx, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Bridge pinned operations through a registry whose handler for the
	// operation is registered by a plugin bound to the testbed's installation.
	ops := NewWorldOpRegistryResource(nil)
	scoped := resource_server.WithResourceClientContext(
		bldr_plugin.WithPluginCaller(ctx, &bldr_plugin.PluginCaller{PluginId: "test-plugin", BindingKey: tb.EngineID}),
		&fakeResourceClientContext{},
	)
	if _, err := ops.RegisterWorldOp(scoped, &registry.RegisterWorldOpRequest{OperationTypeId: "colors/like", PluginId: "test-plugin"}); err != nil {
		t.Fatal(err)
	}
	releaseBridge, err := tb.Bus.AddController(ctx, NewWorldOpRegistryBridgeController(le, tb.Bus, ops), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseBridge()

	// apply resolves the pinned operation for engineID through the bridge and
	// applies it in a write transaction.
	apply := func(engineID string) {
		// Resolve the operation through the bridge.
		t.Helper()
		id := registry.PinnedOperationID("test-plugin", root, "colors/like")
		lookups, _, ref, err := world.ExLookupWorldOp(ctx, tb.Bus, le, id, engineID)
		if err != nil {
			t.Fatal(err)
		}
		defer ref.Release()
		if len(lookups) != 1 {
			t.Fatalf("operation lookups = %d", len(lookups))
		}
		op, err := lookups[0](ctx, id)
		if err != nil {
			t.Fatal(err)
		}

		// Apply and commit it.
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if _, err := op.ApplyWorldOp(ctx, le, tx, tb.Volume.GetPeerID()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// The engine's installation runs its own copy of the executable.
	apply(tb.EngineID)
	assertWorldObjectExists(t, ctx, tb.Engine, "pinned/installation")

	// An engine no installation registered for runs the global executable.
	apply("space/unregistered")
	assertWorldObjectExists(t, ctx, tb.Engine, "pinned/global")

	// No other installation's copy ran.
	read, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Discard()
	if found, err := read.HasObject(ctx, "pinned/other-installation"); err != nil || found {
		t.Fatalf("a neighboring installation ran: found=%t, err=%v", found, err)
	}
}

// TestPinnedOperationTargetsInstallation applies a bridge operation pinned to
// an executable root with an explicit installation: the installation's copy of
// the root runs, a global target keeps running the global copy, and an
// installation that holds no copy of the root rejects the operation as
// unavailable.
func TestPinnedOperationTargetsInstallation(t *testing.T) {
	// Open a World testbed and hash the retained executable's identity.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	le := logrus.NewEntry(logrus.New())

	// Hash the retained executable's identity.
	rootHash, err := hash.Sum(hash.RecommendedHashType, []byte("retained executable"))
	if err != nil {
		t.Fatal(err)
	}
	root := rootHash.MarshalString()

	// Serve one root differently per installation and globally.
	load := &testWorldOpPluginLoadController{
		manifests: map[string]srpc.Client{root: handlerClient(t, &pinnedTestHandler{key: "target/global"})},
		instancedManifests: map[string]map[string]srpc.Client{
			"space/a": {root: handlerClient(t, &pinnedTestHandler{key: "target/space-a"})},
			"space/b": {},
		},
	}
	release, err := tb.Bus.AddController(ctx, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// apply runs the pinned operation of the installation instanceKey.
	reg := &registry.WorldOpRegistration{PluginId: "test-plugin", OperationTypeId: "colors/like"}
	apply := func(instanceKey string) error {
		// Bind the operation to the executable and installation.
		op := newBridgeOperation(le, tb.Bus, reg, registry.PinnedOperationID("test-plugin", root, "colors/like"), tb.EngineID, pluginLoadDeadline, bridgeOperationTarget{
			manifestRoot: root,
			instanceKey:  instanceKey,
		})

		// Apply and commit it.
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if _, err := op.ApplyWorldOp(ctx, le, tx, tb.Volume.GetPeerID()); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	// The named installation and the global binding each run their own copy.
	if err := apply("space/a"); err != nil {
		t.Fatal(err)
	}
	assertWorldObjectExists(t, ctx, tb.Engine, "target/space-a")
	if err := apply(""); err != nil {
		t.Fatal(err)
	}
	assertWorldObjectExists(t, ctx, tb.Engine, "target/global")

	// An installation without the root does not fall back to the global copy.
	var unavailable *world.PluginUnavailableError
	if err := apply("space/b"); !errors.As(err, &unavailable) {
		t.Fatalf("installation without the executable returned %v, want an unavailable plugin", err)
	}
}

// TestPinnedOperationRetiredHandlerKeepsInstallation checks that a pinned
// operation whose handler the installed plugin no longer registers still runs
// its retained executable in the engine's installation, and that an engine the
// plugin is not installed in uses the global executable.
func TestPinnedOperationRetiredHandlerKeepsInstallation(t *testing.T) {
	// Open a World testbed and hash the retained executable's identity.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	le := logrus.NewEntry(logrus.New())
	rootHash, err := hash.Sum(hash.RecommendedHashType, []byte("retained executable"))
	if err != nil {
		t.Fatal(err)
	}
	root := rootHash.MarshalString()

	// Serve the root in the installation and globally.
	load := &testWorldOpPluginLoadController{
		manifests: map[string]srpc.Client{root: handlerClient(t, &pinnedTestHandler{key: "retired/global"})},
		instancedManifests: map[string]map[string]srpc.Client{
			tb.EngineID: {root: handlerClient(t, &pinnedTestHandler{key: "retired/installation"})},
		},
	}
	release, err := tb.Bus.AddController(ctx, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// The installed plugin registers only a newer handler: "colors/like", the
	// handler the pinned operation names, was retired.
	ops := NewWorldOpRegistryResource(nil)
	scoped := resource_server.WithResourceClientContext(
		bldr_plugin.WithPluginCaller(ctx, &bldr_plugin.PluginCaller{PluginId: "test-plugin", BindingKey: tb.EngineID}),
		&fakeResourceClientContext{},
	)
	if _, err := ops.RegisterWorldOp(scoped, &registry.RegisterWorldOpRequest{OperationTypeId: "colors/current", PluginId: "test-plugin"}); err != nil {
		t.Fatal(err)
	}

	// Bridge the pinned operations through that registry.
	releaseBridge, err := tb.Bus.AddController(ctx, NewWorldOpRegistryBridgeController(le, tb.Bus, ops), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseBridge()

	// apply resolves the retired handler's pinned operation for engineID
	// through the bridge and applies it in a write transaction.
	apply := func(engineID string) {
		// Resolve the operation through the bridge.
		t.Helper()
		id := registry.PinnedOperationID("test-plugin", root, "colors/like")
		lookups, _, ref, err := world.ExLookupWorldOp(ctx, tb.Bus, le, id, engineID)
		if err != nil {
			t.Fatal(err)
		}
		defer ref.Release()
		op, err := lookups[0](ctx, id)
		if err != nil {
			t.Fatal(err)
		}

		// Apply and commit it.
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if _, err := op.ApplyWorldOp(ctx, le, tx, tb.Volume.GetPeerID()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// The installation keeps its own copy of the executable.
	apply(tb.EngineID)
	assertWorldObjectExists(t, ctx, tb.Engine, "retired/installation")

	// An engine the plugin is not installed in runs the global copy.
	apply("space/uninstalled")
	assertWorldObjectExists(t, ctx, tb.Engine, "retired/global")
}
