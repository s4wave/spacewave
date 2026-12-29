//go:build !js

package oshost_controller_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/oshost"
	oshost_controller "github.com/s4wave/spacewave/core/oshost/controller"
	"github.com/s4wave/spacewave/core/provider"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	resource_testbed "github.com/s4wave/spacewave/core/resource/testbed"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
	"github.com/s4wave/spacewave/net/transport/inproc"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	os_workspace_authoring_bridge "github.com/s4wave/spacewave/os/workspace/authoring/bridge"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/s4wave/spacewave/testbed"
)

// fixtureSkiffOSSpaceID is the isolated in-memory Space ID exercised by all tests.
const fixtureSkiffOSSpaceID = "01ma72avpxsrv258dne8q9nbqb"

// fixtureDeviceKey is the Linux host's Device World object key in the test Space.
const fixtureDeviceKey = "devices/linux-os-host"

// fixtureOtherDeviceKey is a second Device object key used to test self-peer refusal.
const fixtureOtherDeviceKey = "devices/other-linux-host"

// fixtureWorkspaceKey is the pinned OS workspace key seeded in the test Space.
const fixtureWorkspaceKey = "os/workspaces/skiffos-qemu"

// dynamicSpaceState holds an immutable snapshot of Space participant roles.
type dynamicSpaceState struct {
	sobject.SharedObjectStateSnapshot
	roles map[string]sobject.SOParticipantRole
}

// GetParticipantConfigForPeer looks up peerID in this immutable role snapshot.
func (s *dynamicSpaceState) GetParticipantConfigForPeer(_ context.Context, peerID string) (*sobject.SOParticipantConfig, error) {
	role, ok := s.roles[peerID]
	if !ok {
		return nil, nil
	}
	return &sobject.SOParticipantConfig{Role: role}, nil
}

// dynamicSharedObject simulates a live Space SharedObject with reactive
// membership and role updates for both SpaceResource and SessionTransport.
type dynamicSharedObject struct {
	sobject.SharedObject
	localPeer peer.ID

	mu       sync.Mutex
	roles    map[string]sobject.SOParticipantRole
	stateCtr *ccontainer.CContainer[sobject.SharedObjectStateSnapshot]
	memBcast broadcast.Broadcast
	memRev   uint64
}

// newDynamicSharedObject creates a live SharedObject starting with initialRoles.
func newDynamicSharedObject(localPeer peer.ID, initialRoles map[string]sobject.SOParticipantRole) *dynamicSharedObject {
	// Copy the initial role map into the first immutable state snapshot.
	cp := make(map[string]sobject.SOParticipantRole, len(initialRoles))
	maps.Copy(cp, initialRoles)
	snap := &dynamicSpaceState{roles: cp}
	return &dynamicSharedObject{
		localPeer: localPeer,
		roles:     cp,
		stateCtr:  ccontainer.NewCContainer[sobject.SharedObjectStateSnapshot](snap),
	}
}

// GetPeerID returns the Linux host's Space participant peer ID.
func (d *dynamicSharedObject) GetPeerID() peer.ID {
	return d.localPeer
}

// GetSharedObjectState returns the latest immutable Space role snapshot.
func (d *dynamicSharedObject) GetSharedObjectState(_ context.Context) (sobject.SharedObjectStateSnapshot, error) {
	return d.stateCtr.GetValue(), nil
}

// AccessSharedObjectState exposes the reactive SharedObjectState container.
func (d *dynamicSharedObject) AccessSharedObjectState(
	_ context.Context,
	_ func(),
) (ccontainer.Watchable[sobject.SharedObjectStateSnapshot], func(), error) {
	return d.stateCtr, func() {}, nil
}

// setRole updates peerID's live role and notifies all Space state and member watchers.
func (d *dynamicSharedObject) setRole(peerID peer.ID, role sobject.SOParticipantRole) {
	// Clone the role map under mu and publish the new immutable snapshot.
	d.mu.Lock()
	d.roles[peerID.String()] = role
	next := make(map[string]sobject.SOParticipantRole, len(d.roles))
	maps.Copy(next, d.roles)
	d.mu.Unlock()
	d.stateCtr.SetValue(&dynamicSpaceState{roles: next})
	d.memBcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		d.memRev++
		bcast()
	})
}

// removePeer removes peerID from live Space membership and notifies all watchers.
func (d *dynamicSharedObject) removePeer(peerID peer.ID) {
	// Delete peerID under mu and publish the updated immutable snapshot.
	d.mu.Lock()
	delete(d.roles, peerID.String())
	next := make(map[string]sobject.SOParticipantRole, len(d.roles))
	maps.Copy(next, d.roles)
	d.mu.Unlock()
	d.stateCtr.SetValue(&dynamicSpaceState{roles: next})
	d.memBcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		d.memRev++
		bcast()
	})
}

// authorizeSpacePeer implements transport.SpaceAuthorizer against live Space roles.
func (d *dynamicSharedObject) authorizeSpacePeer(ctx context.Context, spaceID string, remote peer.ID) error {
	// Admit only peers holding a readable role in fixtureSkiffOSSpaceID.
	if spaceID != fixtureSkiffOSSpaceID {
		return errors.New("unknown space")
	}
	state, err := d.GetSharedObjectState(ctx)
	if err != nil {
		return err
	}
	p, err := state.GetParticipantConfigForPeer(ctx, remote.String())
	if err != nil || p == nil || !sobject.CanReadState(p.GetRole()) {
		return errors.New("peer is not a Space reader")
	}
	return nil
}

// watchMembers implements transport.PeerAuthorizationWatch for live revocation.
func (d *dynamicSharedObject) watchMembers(ctx context.Context, changed func()) error {
	// Notify changed whenever roles or membership advance.
	var seen uint64
	for {
		var waitCh <-chan struct{}
		var rev uint64
		d.memBcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			rev = d.memRev
			waitCh = getWait()
		})
		if rev != seen {
			seen = rev
			changed()
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// testSpaceBody implements space.SpaceSharedObjectBody over an in-memory World.
type testSpaceBody struct {
	space.SpaceSharedObjectBody
	engine   world.Engine
	engineID string
	bucketID string
	spaceID  string
	so       sobject.SharedObject
}

// GetWorldEngine returns the in-memory Space World engine.
func (b *testSpaceBody) GetWorldEngine() world.Engine { return b.engine }

// GetWorldEngineID returns the Space World engine ID.
func (b *testSpaceBody) GetWorldEngineID() string { return b.engineID }

// GetWorldEngineBucketID returns the Space World bucket ID.
func (b *testSpaceBody) GetWorldEngineBucketID() string { return b.bucketID }

// GetSharedObject returns the live dynamicSharedObject.
func (b *testSpaceBody) GetSharedObject() sobject.SharedObject { return b.so }

// GetSharedObjectRef returns a SharedObjectRef carrying b.spaceID.
func (b *testSpaceBody) GetSharedObjectRef() *sobject.SharedObjectRef {
	return &sobject.SharedObjectRef{
		BlockStoreId:        b.bucketID,
		ProviderResourceRef: &provider.ProviderResourceRef{Id: b.spaceID},
	}
}

// bulkCatalogEngine wraps os_kconfig.FixtureEngine and can optionally emit a
// >2.5 MiB catalog to test multi-chunk (1 MiB) StreamCatalog non-blocking behavior.
type bulkCatalogEngine struct {
	inner     *os_kconfig.FixtureEngine
	largeMode atomic.Bool
}

// Catalog returns either the baseline QEMU catalog or a >2.5 MiB catalog when largeMode is set.
func (e *bulkCatalogEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	// Delegate to the baseline fixture engine first.
	cat, err := e.inner.Catalog(ctx, req)
	if err != nil {
		return nil, err
	}
	if !e.largeMode.Load() {
		return cat, nil
	}

	// Clone and append deterministic symbols to exceed 2.5 MiB serialized protobuf.
	big := cat.CloneVT()
	padHelp := strings.Repeat("skiffos-kconfig-catalog-payload-", 128)
	for i := range 650 {
		big.Symbols = append(big.Symbols, &os_kconfig.SymbolEntry{
			Name:   "BR2_BULK_SYM_" + string(rune('A'+(i%26))) + "_" + hex.EncodeToString([]byte{byte(i >> 8), byte(i)}),
			Prompt: "Bulk Kconfig symbol",
			Help:   padHelp,
			Type:   os_kconfig.SymbolType_SYMBOL_TYPE_BOOL,
		})
	}
	return big, nil
}

// Evaluate delegates Kconfig resolution to the deterministic FixtureEngine.
func (e *bulkCatalogEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	return e.inner.Evaluate(ctx, req)
}

// fakeBuildProvisioner creates isolated in-memory child Spaces for OSBuildService tests.
type fakeBuildProvisioner struct {
	t      *testing.T
	ctx    context.Context
	mu     sync.Mutex
	spaces map[string]*os_build.ChildSpace
	seq    int
}

// CreateRunSpace creates a disposable in-memory child World for one build run.
func (p *fakeBuildProvisioner) CreateRunSpace(_ context.Context, req os_build_service.CreateRunSpaceRequest) (*os_build_service.IsolatedRunSpace, error) {
	// Allocate a fresh in-memory testbed World bound to the long-lived host context.
	lifeCtx := req.LifecycleCtx
	if lifeCtx == nil {
		lifeCtx = p.ctx
	}
	tb, err := testbed.Default(lifeCtx)
	if err != nil {
		return nil, err
	}

	// Build the ChildSpace policy and register it under p.mu.
	p.mu.Lock()
	p.seq++
	childID := "child-build-" + hex.EncodeToString([]byte{byte(p.seq)})
	policy := &os_build.ChildSpacePolicy{
		ParentSpaceID:       req.ParentSpaceID,
		ChildSpaceID:        childID,
		ReadInputs:          req.ReadInputs,
		WriteOutputPrefixes: []string{"os/runs/", "forge/"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
		PromoteTargets:      req.PromoteTargets,
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	cs, err := os_build.NewChildSpace(policy, tb.Engine, ws, req.Sender)
	if err != nil {
		p.mu.Unlock()
		tb.Release()
		return nil, err
	}

	// Retain the child Space for reconnect readback and schedule test cleanup.
	if p.spaces == nil {
		p.spaces = make(map[string]*os_build.ChildSpace)
	}
	p.spaces[childID] = cs
	p.mu.Unlock()
	p.t.Cleanup(tb.Release)
	return &os_build_service.IsolatedRunSpace{
		Child:        cs,
		ChildSpaceID: childID,
		EngineID:     tb.EngineID,
		ClusterKey:   req.ClusterKey,
		WorkerPeerID: req.Device.DevicePeerID,
		Release:      func() {},
	}, nil
}

// OpenRunSpace returns a previously created in-memory child Space by ID.
func (p *fakeBuildProvisioner) OpenRunSpace(_ context.Context, childSpaceID string) (*os_build.ChildSpace, func(), error) {
	// Look up the previously created in-memory child build Space.
	p.mu.Lock()
	cs, ok := p.spaces[childSpaceID]
	p.mu.Unlock()
	if !ok {
		return nil, nil, errors.New("unknown child build space")
	}
	return cs, func() {}, nil
}

// fakeShowInfoEvaluator returns deterministic Buildroot show-info JSON without host make.
type fakeShowInfoEvaluator struct{}

// EvaluateShowInfo returns a minimal valid Buildroot package graph JSON payload.
func (fakeShowInfoEvaluator) EvaluateShowInfo(_ context.Context, _ os_build_service.ShowInfoRequest) ([]byte, error) {
	return []byte("{\"busybox\":{\"type\":\"target\",\"version\":\"1.38.0\",\"licenses\":\"GPL-2.0\",\"dependencies\":[]}}"), nil
}

// fakeSourcesProvisioner creates isolated in-memory child Spaces for OSSourcesService tests.
type fakeSourcesProvisioner struct {
	t      *testing.T
	ctx    context.Context
	mu     sync.Mutex
	spaces map[string]world.WorldState
	seq    int
}

// CreateSourceSpace allocates a fresh in-memory child World for source staging.
func (p *fakeSourcesProvisioner) CreateSourceSpace(_ context.Context, _ os_sources_service.CreateSourceSpaceRequest) (*os_sources_service.IsolatedSourceSpace, error) {
	// Allocate a disposable in-memory testbed bound to the long-lived host context.
	tb, err := testbed.Default(p.ctx)
	if err != nil {
		return nil, err
	}

	// Register the child World under p.mu and schedule cleanup.
	p.mu.Lock()
	p.seq++
	childID := "child-sources-" + hex.EncodeToString([]byte{byte(p.seq)})
	ws := world.NewEngineWorldState(tb.Engine, true)
	if p.spaces == nil {
		p.spaces = make(map[string]world.WorldState)
	}
	p.spaces[childID] = ws
	p.mu.Unlock()
	p.t.Cleanup(tb.Release)

	return &os_sources_service.IsolatedSourceSpace{
		ChildSpaceID: childID,
		Engine:       tb.Engine,
		WorldState:   ws,
		Release:      func() {},
	}, nil
}

// OpenSourceSpace returns a previously created source child World by ID.
func (p *fakeSourcesProvisioner) OpenSourceSpace(_ context.Context, childSpaceID string) (world.WorldState, func(), error) {
	// Look up the previously created in-memory source child Space.
	p.mu.Lock()
	ws, ok := p.spaces[childSpaceID]
	p.mu.Unlock()
	if !ok {
		return nil, nil, errors.New("unknown child source space")
	}
	return ws, func() {}, nil
}

// fakeBuildRuntime satisfies forge_sandbox.SandboxRuntime for isolated in-memory tests.
type fakeBuildRuntime struct {
	forge_sandbox.SandboxRuntime
}

// Capabilities reports Bubblewrap process confinement.
func (fakeBuildRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendBwrap,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		},
		AbiVersion: "fake-bwrap-v1",
	}, nil
}

// remotePeerNode holds one viewer's independent bus, SessionTransport, and identity.
type remotePeerNode struct {
	tb        *testbed.Testbed
	transport *transport.SessionTransport
	peerID    peer.ID
	cancel    context.CancelFunc
	done      chan error
	stopOnce  sync.Once
}

// stop shuts down the viewer's SessionTransport idempotently and waits for Execute to exit.
func (n *remotePeerNode) stop() {
	n.stopOnce.Do(func() {
		n.cancel()
		<-n.done
	})
}

// osHostMesh wires one Linux OS Host peer and multiple remote viewer peers over
// a single real inproc.NewNetwork() Bifrost transport mesh.
type osHostMesh struct {
	t               *testing.T
	ctx             context.Context
	network         *inproc.Network
	hostTB          *testbed.Testbed
	hostPeerID      peer.ID
	otherHostPeerID peer.ID
	hostTransport   *transport.SessionTransport
	policyStore     *device_policy.PolicyStore
	policyDir       string
	sharedObj       *dynamicSharedObject
	spaceRes        *resource_space.SpaceResource
	kconfigEngine   *bulkCatalogEngine
	skiffSourceKey  string
	skiffSourceRev  string
	sameAccountSet  map[peer.ID]bool
	sameAccountMu   sync.RWMutex
}

// newOSHostMesh boots a complete in-memory two-peer+ Spacewave OS host testbed.
func newOSHostMesh(t *testing.T) *osHostMesh {
	// Start the Linux host's root bus and in-memory World engine.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	hostTB, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hostTB.Release)

	// Configure local DevicePolicy permitting os-host and explicit Space consent for skiffos.
	policyDir := t.TempDir()
	initialPolicy := &device_policy.DevicePolicy{
		NodeTypeId:  []string{s4wave_flowgraph.OSHostNodeTypeID},
		ServedSpace: []*device_policy.ServedSpace{{SpaceId: fixtureSkiffOSSpaceID, SessionIndex: 1}},
	}
	if err := device_policy.WriteFile(policyDir, initialPolicy); err != nil {
		t.Fatal(err)
	}
	policyStore, err := device_policy.NewPolicyStore(policyDir)
	if err != nil {
		t.Fatal(err)
	}

	// Prepare isolated toolroot and a second peer ID for Host B self-peer checks.
	toolRoot := makeFixtureToolRoot(t)
	otherPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPeerID, err := peer.IDFromPrivateKey(otherPriv)
	if err != nil {
		t.Fatal(err)
	}

	// Start the Linux host's real SessionTransport with SpaceReaders and os-host factory.
	netw := inproc.NewNetwork()
	hostPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostPeerID, err := peer.IDFromPrivateKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	sharedObj := newDynamicSharedObject(hostPeerID, map[string]sobject.SOParticipantRole{
		hostPeerID.String(): sobject.SOParticipantRole_SOParticipantRole_WRITER,
	})
	mesh := &osHostMesh{
		t:               t,
		ctx:             ctx,
		network:         netw,
		hostTB:          hostTB,
		hostPeerID:      hostPeerID,
		otherHostPeerID: otherPeerID,
		policyStore:     policyStore,
		policyDir:       policyDir,
		sharedObj:       sharedObj,
		kconfigEngine:   &bulkCatalogEngine{inner: os_kconfig.NewQEMUAuthoringFixture()},
		sameAccountSet:  make(map[peer.ID]bool),
	}

	// Wire PeerAuthorizer (same-account), SpaceAuthorizer (Space readers), and SpaceMemberWatch.
	hostST, err := transport.NewSessionTransport(
		hostTB.Logger,
		hostTB.Bus,
		hostPriv,
		"",
		"",
		transport.WithInprocNetwork(netw),
		transport.WithPeerAuthorizer(func(_ context.Context, remote peer.ID) error {
			// Admit peers marked as belonging to the same account.
			mesh.sameAccountMu.RLock()
			ok := mesh.sameAccountSet[remote]
			mesh.sameAccountMu.RUnlock()
			if !ok {
				return errors.New("not a same-account session")
			}
			return nil
		}),
		transport.WithSpaceAuthorizer(sharedObj.authorizeSpacePeer),
		transport.WithSpaceMemberWatch(sharedObj.watchMembers),
		transport.WithChildFactories(func(sb bus.Bus) controller.Factory {
			return oshost_controller.NewFactory(sb, hostTB.Bus, policyStore)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	hostExecCtx, hostExecCancel := context.WithCancel(ctx)
	hostDone := make(chan error, 1)
	go func() { hostDone <- hostST.Execute(hostExecCtx) }()
	t.Cleanup(func() {
		hostExecCancel()
		<-hostDone
	})
	if err := hostST.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	mesh.hostTransport = hostST

	// Load the os-host controller on the Linux host's Session bus for fixtureSkiffOSSpaceID.
	_, loadRef, err := hostST.GetChildBus().AddDirective(
		ctx,
		resolver.NewLoadControllerWithConfig(&oshost.Config{SpaceId: fixtureSkiffOSSpaceID}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loadRef.Release)

	// Seed the SkiffOS source tree, workspace, and Devices, then register all 3 OS services.
	mesh.seedFixtureWorld(hostTB.Engine)
	mesh.mountHostSpaceResource(toolRoot)
	return mesh
}

// makeFixtureToolRoot builds an isolated verified toolroot directory in t.TempDir.
func makeFixtureToolRoot(t *testing.T) *os_build.ToolRoot {
	// Populate a dedicated toolroot directory and compute its SHA-256 digest.
	t.Helper()
	toolDir := filepath.Join(t.TempDir(), "toolroot")
	if err := os.MkdirAll(filepath.Join(toolDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolDir, "bin", "tool"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	toolDigest, err := os_build.ComputeToolRootDigest(toolDir)
	if err != nil {
		t.Fatal(err)
	}
	return &os_build.ToolRoot{HostPath: toolDir, Digest: toolDigest}
}

// mountHostSpaceResource registers all three OS services and mounts the Linux
// host's long-lived SpaceResource onto hostTB.Bus.
func (m *osHostMesh) mountHostSpaceResource(toolRoot *os_build.ToolRoot) {
	// Register WorkspaceAuthoringService, OSSourcesService, and OSBuildService registrars.
	m.t.Helper()
	consent := forge_sandbox.NewDevicePolicyGate(m.policyStore.Snapshot, []string{forge_sandbox.BackendBwrap}, true)
	unregAuth := resource_space.RegisterSpaceServiceRegistrar(
		os_workspace_authoring_bridge.NewSpaceServiceRegistrar(os_workspace_authoring_bridge.SpaceRegistrarConfig{
			Runtime:     fakeBuildRuntime{},
			Consent:     consent,
			StagingRoot: m.t.TempDir(),
			ScratchRoot: m.t.TempDir(),
			EngineFactory: func(_ string) os_kconfig.Engine {
				return m.kconfigEngine
			},
			Now: func() time.Time { return time.Unix(1700000100, 0).UTC() },
		}),
	)
	m.t.Cleanup(unregAuth)

	unregSources := resource_space.RegisterSpaceServiceRegistrar(
		os_sources_service.NewSpaceServiceRegistrar(os_sources_service.SpaceRegistrarConfig{
			Runtime:   fakeBuildRuntime{},
			Consent:   consent,
			StageMode: os_sources.StageModeFixtureOnly,
			ProvisionerFactory: func(_ *resource_space.SpaceResource) os_sources_service.SubSpaceProvisioner {
				return &fakeSourcesProvisioner{t: m.t, ctx: m.ctx}
			},
			Now: func() time.Time { return time.Unix(1700000100, 0).UTC() },
		}),
	)
	m.t.Cleanup(unregSources)

	unregBuild := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               fakeBuildRuntime{},
			Consent:               consent,
			ToolRoot:              toolRoot,
			DefaultBuildEnvDigest: "env-digest-v1",
			ProvisionerFactory: func(_ *resource_space.SpaceResource) os_build_service.SubSpaceProvisioner {
				return &fakeBuildProvisioner{t: m.t, ctx: m.ctx}
			},
			ShowInfoEvaluatorFactory: func(_ *resource_space.SpaceResource) os_build_service.ShowInfoEvaluator {
				return fakeShowInfoEvaluator{}
			},
			Now: func() time.Time { return time.Unix(1700000100, 0).UTC() },
		}),
	)
	m.t.Cleanup(unregBuild)

	// Mount the long-lived served SpaceResource on the Linux host's root bus.
	body := &testSpaceBody{
		engine:   m.hostTB.Engine,
		engineID: m.hostTB.EngineID,
		bucketID: "skiffos-bucket",
		spaceID:  fixtureSkiffOSSpaceID,
		so:       m.sharedObj,
	}
	m.spaceRes = resource_space.NewSpaceResourceWithSessionPeerID(
		m.hostTB.Logger,
		m.hostTB.Bus,
		body,
		m.hostPeerID.String(),
	)
	m.t.Cleanup(m.spaceRes.Close)
	release, err := resource_space.RegisterServedOSServices(m.hostTB.Bus, fixtureSkiffOSSpaceID, m.hostPeerID.String(),
		func(context.Context, func()) (*resource_space.SpaceResource, func(), error) {
			return m.spaceRes, func() {}, nil
		})
	if err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(release)
}

// seedFixtureWorld populates a valid SkiffOS source tree, workspace, and
// approved Linux Devices (Host A + Host B) in engine.
func (m *osHostMesh) seedFixtureWorld(engine world.Engine) {
	// Build a minimal SkiffOS UnixFS source tree matching NewQEMUAuthoringFixture.
	m.t.Helper()
	ts := time.Unix(1700000000, 0).UTC()
	dirMode := fs.ModeDir | 0o755
	skiffFS := fstest.MapFS{
		"Makefile":                               &fstest.MapFile{Data: []byte("all:\n\t@true\n"), Mode: 0o644, ModTime: ts},
		"configs":                                &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/intel":                          &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/intel/x64":                      &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/intel/x64/buildroot":            &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/intel/x64/metadata":             &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/intel/x64/metadata/description": &fstest.MapFile{Data: []byte("x64\n"), Mode: 0o644, ModTime: ts},
		"configs/intel/x64/buildroot/skiffos":    &fstest.MapFile{Data: []byte("BR2_x86_64=y\n"), Mode: 0o644, ModTime: ts},
		"configs/virt":                           &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/virt/qemu":                      &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/virt/qemu/buildroot":            &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/virt/qemu/kernel":               &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/virt/qemu/metadata":             &fstest.MapFile{Mode: dirMode, ModTime: ts},
		"configs/virt/qemu/metadata/description": &fstest.MapFile{Data: []byte("qemu\n"), Mode: 0o644, ModTime: ts},
		"configs/virt/qemu/buildroot/qemu":       &fstest.MapFile{Data: []byte("BR2_TARGET_ROOTFS_EXT2=y\n"), Mode: 0o644, ModTime: ts},
		"configs/virt/qemu/kernel/qemu":          &fstest.MapFile{Data: []byte("CONFIG_VIRTIO=y\n"), Mode: 0o644, ModTime: ts},
	}

	// Persist the SkiffOS UnixFS source tree and capture its immutable root pin.
	m.skiffSourceKey = "unixfs/skiffos-src"
	var rootStr string
	err := world.ExecTransaction(m.ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, ref, cerr := world.CreateWorldObject(ctx, ws, m.skiffSourceKey, func(bcs *block.Cursor) error {
			return unixfs_block.CreateFromFS(ctx, bcs, skiffFS, timestamppb.New(ts))
		})
		world.ReleaseObjectState(obj)
		if cerr != nil {
			return cerr
		}
		if err := world_types.SetObjectType(ctx, ws, m.skiffSourceKey, unixfs_world.FSNodeTypeID); err != nil {
			return err
		}
		rootStr = ref.GetRootRef().MarshalString()
		return nil
	})
	if err != nil {
		m.t.Fatal(err)
	}
	m.skiffSourceRev = rootStr

	// Seed the initial saved SkiffOSWorkspace pinned to skiffSourceKey@skiffSourceRev.
	ws := &os_workspace.SkiffOSWorkspace{
		Name:                  "qemu-fixture",
		Board:                 "virt/qemu",
		SkiffWorkspaceName:    "qemu",
		SourceMode:            os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SKIFFOS,
		SkiffosSourceKey:      m.skiffSourceKey,
		SkiffosRevision:       m.skiffSourceRev,
		BuildrootConfigDigest: "sha256-br-fixture-v1",
		LinuxConfigDigest:     "sha256-linux-fixture-v1",
		DraftRevision:         1,
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64"},
			{Name: "virt/qemu"},
		},
	}
	saveOp := os_workspace.NewSaveWorkspaceOp(fixtureWorkspaceKey, 0, ws, ts)
	if _, _, err := world.NewEngineWorldState(engine, true).ApplyWorldOp(m.ctx, saveOp, m.hostPeerID); err != nil {
		m.t.Fatal(err)
	}

	// Seed Host A (ready os-host + bwrap forge-worker) and Host B (different peer ID).
	protoID, err := s4wave_device.OSServicesProtocolID(fixtureSkiffOSSpaceID)
	if err != nil {
		m.t.Fatal(err)
	}
	m.seedDeviceObject(engine, fixtureDeviceKey, makeOSHostDevice(m.hostPeerID.String(), "linux-host-a", string(protoID), fixtureSkiffOSSpaceID, true))
	m.seedDeviceObject(engine, fixtureOtherDeviceKey, makeOSHostDevice(m.otherHostPeerID.String(), "linux-host-b", string(protoID), fixtureSkiffOSSpaceID, true))
}

// seedDeviceObject writes a Device block into engine at key.
func (m *osHostMesh) seedDeviceObject(engine world.Engine, key string, dev *s4wave_device.Device) {
	// Store the Device block and tag its World object type.
	m.t.Helper()
	err := world.ExecTransaction(m.ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(dev, true)
			return nil
		})
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, key, s4wave_device.DeviceTypeID)
	})
	if err != nil {
		m.t.Fatalf("seed device %q: %v", key, err)
	}
}

// makeOSHostDevice constructs a Device with forge-worker (bwrap) and optional os-host capability.
func makeOSHostDevice(peerID, label, protocolID, spaceID string, ready bool) *s4wave_device.Device {
	// Build a selectable Device carrying both forge-worker and os-host capabilities.
	osHostState := s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE
	if !ready {
		osHostState = s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	}
	return &s4wave_device.Device{
		PeerId:     peerID,
		Label:      label,
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{
			{
				Id:    "forge-worker-bwrap",
				Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Policy: &s4wave_device.DeviceCapabilityPolicy{
					LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
				WorkerDeclaration: &s4wave_device.ForgeWorkerDeclaration{
					WorkerObjectKey: "forge/workers/" + label,
					Backends:        []string{forge_sandbox.BackendBwrap},
					MilliCpu:        4000,
					MemoryBytes:     4 << 30,
				},
			},
			{
				Id:    "os-host-cap",
				Kind:  s4wave_device.DeviceCapabilityKindOSHost,
				Label: "OS Host",
				State: osHostState,
				Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: protocolID},
				Policy: &s4wave_device.DeviceCapabilityPolicy{
					LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
				OsHost: &s4wave_device.DeviceOSHostCapability{
					SpaceId:        spaceID,
					Services:       s4wave_device.AllowedOSServiceIDs(),
					AuthoringReady: ready,
					SourcesReady:   ready,
					BuildReady:     ready,
					BwrapAvailable: ready,
				},
			},
		},
	}
}

// addViewer starts an independent viewer SessionTransport on the shared inproc network.
func (m *osHostMesh) addViewer(sameAccount bool, role sobject.SOParticipantRole) *remotePeerNode {
	// Create an isolated bus and keypair for this remote viewer peer.
	m.t.Helper()
	vTB, err := testbed.Default(m.ctx)
	if err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(vTB.Release)
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		m.t.Fatal(err)
	}
	peerID, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		m.t.Fatal(err)
	}

	// Register account and Space membership before booting the viewer's transport.
	if sameAccount {
		m.sameAccountMu.Lock()
		m.sameAccountSet[peerID] = true
		m.sameAccountMu.Unlock()
	}
	if role != sobject.SOParticipantRole_SOParticipantRole_UNKNOWN {
		m.sharedObj.setRole(peerID, role)
	}

	// Start the viewer's SessionTransport on the shared in-process network.
	st, err := transport.NewSessionTransport(
		vTB.Logger,
		vTB.Bus,
		priv,
		"",
		"",
		transport.WithInprocNetwork(m.network),
		transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil }),
	)
	if err != nil {
		m.t.Fatal(err)
	}
	vCtx, vCancel := context.WithCancel(m.ctx)
	done := make(chan error, 1)
	go func() { done <- st.Execute(vCtx) }()
	if err := st.AwaitReady(m.ctx); err != nil {
		vCancel()
		<-done
		m.t.Fatal(err)
	}
	node := &remotePeerNode{
		tb:        vTB,
		transport: st,
		peerID:    peerID,
		cancel:    vCancel,
		done:      done,
	}
	m.t.Cleanup(node.stop)
	return node
}

// openOSServices opens DeviceResource.AccessOSServices from viewer to deviceKey
// and returns the forwarded StarPC client plus a cleanup release callback.
func (m *osHostMesh) openOSServices(
	viewer *remotePeerNode,
	deviceKey string,
	boundSpaceID string,
	expectedSpaceID string,
) (srpc.Client, *s4wave_device.AccessOSServicesResponse, func(), error) {
	// Mount a DeviceResource on the viewer's bus pointing at the Space World snapshot.
	devRes := s4wave_device.NewDeviceResourceWithSpaceID(
		viewer.tb.Logger,
		viewer.tb.Bus,
		viewer.peerID,
		m.hostTB.Engine,
		world.NewEngineWorldState(m.hostTB.Engine, false),
		deviceKey,
		boundSpaceID,
	)
	resources, cleanupResources := resource_testbed.SetupResourceClientWithRoot(m.ctx, m.t, devRes.GetMux())
	rootRef := resources.AccessRootResource()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		rootRef.Release()
		cleanupResources()
		return nil, nil, nil, err
	}

	// Open the Space-scoped OS services proxy child resource via AccessOSServices.
	devClient := s4wave_device.NewSRPCDeviceResourceServiceClient(rootClient)
	resp, err := devClient.AccessOSServices(m.ctx, &s4wave_device.AccessOSServicesRequest{
		ExpectedSpaceId: expectedSpaceID,
	})
	if err != nil {
		rootRef.Release()
		cleanupResources()
		return nil, nil, nil, err
	}
	childRef := resources.CreateResourceReference(resp.GetResourceId())
	childClient, err := childRef.GetClient()
	if err != nil {
		childRef.Release()
		rootRef.Release()
		cleanupResources()
		return nil, nil, nil, err
	}
	release := func() {
		childRef.Release()
		rootRef.Release()
		cleanupResources()
	}
	return childClient, resp, release, nil
}

// TestRemoteOSHostServiceIDConstantsMatchGenerated confirms the GoScript-safe
// service ID constants in sdk/device match the generated StarPC constants.
func TestRemoteOSHostServiceIDConstantsMatchGenerated(t *testing.T) {
	// Verify all three OS service IDs match the generated StarPC definitions.
	if s4wave_device.OSWorkspaceAuthoringServiceID != os_workspace.SRPCWorkspaceAuthoringServiceServiceID {
		t.Fatalf("authoring service ID mismatch: %q != %q", s4wave_device.OSWorkspaceAuthoringServiceID, os_workspace.SRPCWorkspaceAuthoringServiceServiceID)
	}
	if s4wave_device.OSSourcesServiceID != os_sources_service.SRPCOSSourcesServiceServiceID {
		t.Fatalf("sources service ID mismatch: %q != %q", s4wave_device.OSSourcesServiceID, os_sources_service.SRPCOSSourcesServiceServiceID)
	}
	if s4wave_device.OSBuildServiceID != os_build_service.SRPCOSBuildServiceServiceID {
		t.Fatalf("build service ID mismatch: %q != %q", s4wave_device.OSBuildServiceID, os_build_service.SRPCOSBuildServiceServiceID)
	}
}

// TestRemoteOSHostCrossPeerAuthAndConfusedDeputy verifies end-to-end two-peer
// transport routing across all three OS services for same-account Writer,
// cross-account Writer, cross-account Reader (confused-deputy blocked),
// non-member peers, whitelist enforcement, and local Linux compatibility.
func TestRemoteOSHostCrossPeerAuthAndConfusedDeputy(t *testing.T) {
	// Boot the Linux OS host mesh and five remote viewers with distinct roles.
	m := newOSHostMesh(t)
	sameAcctWriter := m.addViewer(true, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	crossAcctReader := m.addViewer(false, sobject.SOParticipantRole_SOParticipantRole_READER)
	crossAcctWriter := m.addViewer(false, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	sameAcctNonMember := m.addViewer(true, sobject.SOParticipantRole_SOParticipantRole_UNKNOWN)
	crossAcctOutsider := m.addViewer(false, sobject.SOParticipantRole_SOParticipantRole_UNKNOWN)

	// Open remote OS services as the same-account Writer and check response metadata.
	wClient, resp, relW, err := m.openOSServices(sameAcctWriter, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatalf("same-account writer AccessOSServices: %v", err)
	}
	defer relW()
	if resp.GetPeerId() != m.hostPeerID.String() || resp.GetSpaceId() != fixtureSkiffOSSpaceID {
		t.Fatalf("AccessOSServices response = %+v", resp)
	}

	// Exercise WorkspaceAuthoringService over real two-peer Bifrost transport.
	authClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(wClient)
	impResp, err := authClient.ImportProject(m.ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       fixtureWorkspaceKey,
		SourceRoot:         m.skiffSourceKey + "@" + m.skiffSourceRev,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "qemu",
		SourceMode:         os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SKIFFOS,
	})
	if err != nil || impResp.GetState().GetWorkspaceKey() != fixtureWorkspaceKey {
		t.Fatalf("remote ImportProject = %+v, err=%v", impResp, err)
	}
	catStream, err := authClient.StreamCatalog(m.ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: fixtureWorkspaceKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	})
	if err != nil {
		t.Fatalf("remote StreamCatalog open: %v", err)
	}
	catBytes, catDigest := readStreamCatalog(t, catStream)
	if len(catBytes) == 0 || catDigest == "" {
		t.Fatalf("remote StreamCatalog returned empty payload")
	}

	// Resolve and save a draft remotely, advancing committed revision to 2.
	resResp, err := authClient.ResolveDraft(m.ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          fixtureWorkspaceKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil || resResp.GetSolveState().GetResolved() == nil {
		t.Fatalf("remote ResolveDraft = %+v, err=%v", resResp, err)
	}
	saveResp, err := authClient.SaveDraft(m.ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 1,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("remote SaveDraft = %+v, err=%v", saveResp, err)
	}

	// Exercise OSSourcesService and OSBuildService over the same remote OS host handle.
	srcClient := os_sources_service.NewSRPCOSSourcesServiceClient(wClient)
	if _, err := srcClient.InspectWorkspaceSources(m.ctx, &os_sources_service.InspectWorkspaceSourcesRequest{
		WorkspaceKey: fixtureWorkspaceKey,
	}); err != nil {
		t.Fatalf("remote InspectWorkspaceSources: %v", err)
	}
	buildClient := os_build_service.NewSRPCOSBuildServiceClient(wClient)
	planResp, err := buildClient.PlanBuild(m.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 fixtureDeviceKey,
		ExpectedWorkspaceRevision: 2,
	})
	if err != nil || planResp.GetSnapshot().GetRunId() == "" {
		t.Fatalf("remote PlanBuild = %+v, err=%v", planResp, err)
	}
	listResp, err := buildClient.ListBuildRuns(m.ctx, &os_build_service.ListBuildRunsRequest{})
	if err != nil || len(listResp.GetRuns()) != 1 {
		t.Fatalf("remote ListBuildRuns = %+v, err=%v", listResp, err)
	}

	// Verify cross-account Space READER can read/watch while EVERY mutating RPC fails closed.
	rClient, _, relR, err := m.openOSServices(crossAcctReader, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatalf("cross-account reader AccessOSServices: %v", err)
	}
	defer relR()
	assertReaderReadsSucceedAndWritesFailClosed(t, m.ctx, rClient, planResp.GetSnapshot().GetRunId())

	// Verify cross-account Space WRITER succeeds on mutating RPCs.
	cwClient, _, relCW, err := m.openOSServices(crossAcctWriter, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatalf("cross-account writer AccessOSServices: %v", err)
	}
	defer relCW()
	cwBuild := os_build_service.NewSRPCOSBuildServiceClient(cwClient)
	if _, err := cwBuild.CancelBuildRun(m.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:  planResp.GetSnapshot().GetRunId(),
		Reason: "cross-account writer cancel",
	}); err != nil {
		t.Fatalf("cross-account writer CancelBuildRun failed: %v", err)
	}

	// Verify non-members (cross-account outsider AND same-account non-member) fail closed.
	for _, tc := range []struct {
		name   string
		viewer *remotePeerNode
	}{
		{name: "cross-account-outsider", viewer: crossAcctOutsider},
		{name: "same-account-non-member", viewer: sameAcctNonMember},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Open a handle for the non-member and verify RPC dispatch fails closed.
			client, _, rel, err := m.openOSServices(tc.viewer, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
			if err != nil {
				t.Fatalf("openOSServices: %v", err)
			}
			defer rel()
			bClient := os_build_service.NewSRPCOSBuildServiceClient(client)
			if _, err := bClient.ListBuildRuns(m.ctx, &os_build_service.ListBuildRunsRequest{}); err == nil {
				t.Fatalf("%s ListBuildRuns succeeded, want fail-closed refusal", tc.name)
			}
		})
	}

	// Verify whitelist refuses SpaceResourceService.ReadSecretPayload and AccessWorld
	// on both the child resource proxy and a raw Bifrost stream to the OS protocol.
	assertOSServicesWhitelistRefusesSpaceRPCs(t, m.ctx, wClient)
	protoID, _ := s4wave_device.OSServicesProtocolID(fixtureSkiffOSSpaceID)
	rawClient := srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		sameAcctWriter.transport.GetChildBus(),
		protoID,
		sameAcctWriter.peerID,
		m.hostPeerID,
		0,
	))
	assertOSServicesWhitelistRefusesSpaceRPCs(t, m.ctx, rawClient)

	// Verify existing local Linux in-process SpaceResource callers keep working.
	localClient := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(m.spaceRes.GetMux())))
	localBuild := os_build_service.NewSRPCOSBuildServiceClient(localClient)
	if runs, err := localBuild.ListBuildRuns(m.ctx, &os_build_service.ListBuildRunsRequest{}); err != nil || len(runs.GetRuns()) != 1 {
		t.Fatalf("local Linux ListBuildRuns = %+v, err=%v", runs, err)
	}
}

// assertReaderReadsSucceedAndWritesFailClosed checks that a Space READER can
// execute read/watch RPCs while every mutating RPC across all three services
// fails closed even though the Linux host itself is a WRITER.
func assertReaderReadsSucceedAndWritesFailClosed(t *testing.T, ctx context.Context, client srpc.Client, runID string) {
	// Verify read RPCs and WatchAuthoringState succeed for the Reader.
	t.Helper()
	rAuth := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(client)
	rSrc := os_sources_service.NewSRPCOSSourcesServiceClient(client)
	rBuild := os_build_service.NewSRPCOSBuildServiceClient(client)
	if _, err := rSrc.InspectWorkspaceSources(ctx, &os_sources_service.InspectWorkspaceSourcesRequest{WorkspaceKey: fixtureWorkspaceKey}); err != nil {
		t.Fatalf("reader InspectWorkspaceSources failed: %v", err)
	}
	if _, err := rBuild.ListBuildRuns(ctx, &os_build_service.ListBuildRunsRequest{}); err != nil {
		t.Fatalf("reader ListBuildRuns failed: %v", err)
	}
	watchCtx, watchCancel := context.WithCancel(ctx)
	rWatch, err := rAuth.WatchAuthoringState(watchCtx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		watchCancel()
		t.Fatalf("reader WatchAuthoringState open: %v", err)
	}
	if snap, err := rWatch.Recv(); err != nil || snap.GetWorkspaceKey() != fixtureWorkspaceKey {
		watchCancel()
		_ = rWatch.Close()
		t.Fatalf("reader WatchAuthoringState recv = %+v, err=%v", snap, err)
	}
	watchCancel()
	_ = rWatch.Close()

	// Verify every mutating WorkspaceAuthoringService and OSSourcesService RPC fails closed.
	if _, err := rAuth.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          fixtureWorkspaceKey,
		DraftRevision:         3,
		BaseCommittedRevision: 2,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "n"},
		},
	}); err == nil {
		t.Fatal("reader mutating ResolveDraft succeeded, want write-denied")
	}
	if _, err := rAuth.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		DraftRevision:             3,
		ExpectedCommittedRevision: 2,
	}); err == nil {
		t.Fatal("reader SaveDraft succeeded, want write-denied")
	}
	if _, err := rSrc.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{WorkspaceKey: fixtureWorkspaceKey}); err == nil {
		t.Fatal("reader ApplyProviderSelection succeeded, want write-denied")
	}
	if _, err := rSrc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey: fixtureWorkspaceKey,
		DeviceKey:    fixtureDeviceKey,
	}); err == nil {
		t.Fatal("reader StageAndAssembleHandoff succeeded, want write-denied")
	}
	if _, err := rSrc.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{HandoffId: "fake-handoff"}); err == nil {
		t.Fatal("reader PromoteHandoff succeeded, want write-denied")
	}

	// Verify every mutating OSBuildService RPC fails closed for the Reader.
	if _, err := rBuild.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 fixtureDeviceKey,
		ExpectedWorkspaceRevision: 2,
	}); err == nil {
		t.Fatal("reader PlanBuild succeeded, want write-denied")
	}
	if _, err := rBuild.StartBuild(ctx, &os_build_service.StartBuildRequest{RunId: runID}); err == nil {
		t.Fatal("reader StartBuild succeeded, want write-denied")
	}
	if _, err := rBuild.CancelBuildRun(ctx, &os_build_service.CancelBuildRunRequest{RunId: runID}); err == nil {
		t.Fatal("reader CancelBuildRun succeeded, want write-denied")
	}
	if _, err := rBuild.PromoteArtifact(ctx, &os_build_service.PromoteArtifactRequest{RunId: runID}); err == nil {
		t.Fatal("reader PromoteArtifact succeeded, want write-denied")
	}
}

// assertOSServicesWhitelistRefusesSpaceRPCs confirms SpaceResourceService RPCs
// are rejected on client.
func assertOSServicesWhitelistRefusesSpaceRPCs(t *testing.T, ctx context.Context, client srpc.Client) {
	// Attempt ReadSecretPayload and AccessWorld over the restricted OS services endpoint.
	t.Helper()
	sc := s4wave_space.NewSRPCSpaceResourceServiceClient(client)
	if _, err := sc.ReadSecretPayload(ctx, &s4wave_space.ReadSecretPayloadRequest{ObjectKey: "secrets/x"}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("ReadSecretPayload over OS services = %v, want not allowed", err)
	}
	if _, err := sc.AccessWorld(ctx, &s4wave_space.AccessWorldRequest{}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("AccessWorld over OS services = %v, want not allowed", err)
	}
}

// TestRemoteOSHostLiveRoleDemotionAndRevocation verifies that demoting a remote
// Writer to Reader keeps active read-only watches alive while immediately
// blocking writes, and removing the peer from Space config (both cross-account
// and same-account) or revoking local DevicePolicy terminates active watches promptly.
func TestRemoteOSHostLiveRoleDemotionAndRevocation(t *testing.T) {
	// Start the mesh with a cross-account writer and a same-account writer.
	m := newOSHostMesh(t)
	crossWriter := m.addViewer(false, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	sameWriter := m.addViewer(true, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	cwClient, _, relCW, err := m.openOSServices(crossWriter, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer relCW()
	cwAuth := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(cwClient)
	cwBuild := os_build_service.NewSRPCOSBuildServiceClient(cwClient)

	// Plan a build and open both WatchAuthoringState and WatchBuildRun streams.
	planResp, err := cwBuild.PlanBuild(m.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 fixtureDeviceKey,
		ExpectedWorkspaceRevision: 1,
	})
	if err != nil {
		t.Fatalf("PlanBuild: %v", err)
	}
	authWatch, err := cwAuth.WatchAuthoringState(m.ctx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		t.Fatalf("WatchAuthoringState: %v", err)
	}
	defer authWatch.Close()
	if _, err := authWatch.Recv(); err != nil {
		t.Fatalf("initial WatchAuthoringState recv: %v", err)
	}

	// Subscribe to WatchBuildRun on the planned build.
	buildWatch, err := cwBuild.WatchBuildRun(m.ctx, &os_build_service.WatchBuildRunRequest{
		RunId:        planResp.GetSnapshot().GetRunId(),
		ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
	})
	if err != nil {
		t.Fatalf("WatchBuildRun: %v", err)
	}
	defer buildWatch.Close()
	if _, err := buildWatch.Recv(); err != nil {
		t.Fatalf("initial WatchBuildRun recv: %v", err)
	}

	// Demote crossWriter WRITER -> READER: writes fail closed while buildWatch stays alive.
	m.sharedObj.setRole(crossWriter.peerID, sobject.SOParticipantRole_SOParticipantRole_READER)
	if _, err := cwBuild.PlanBuild(m.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 fixtureDeviceKey,
		ExpectedWorkspaceRevision: 1,
	}); err == nil {
		t.Fatal("demoted READER PlanBuild succeeded, want write-denied")
	}
	if _, err := cwAuth.SaveDraft(m.ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 1,
	}); err == nil {
		t.Fatal("demoted READER SaveDraft succeeded, want write-denied")
	}

	// Cancel the build via sameWriter to prove crossWriter's buildWatch stayed alive after demotion.
	swClient, _, relSW, err := m.openOSServices(sameWriter, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer relSW()
	swBuild := os_build_service.NewSRPCOSBuildServiceClient(swClient)
	if _, err := swBuild.CancelBuildRun(m.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:  planResp.GetSnapshot().GetRunId(),
		Reason: "verify demoted watch stays alive",
	}); err != nil {
		t.Fatalf("sameWriter CancelBuildRun: %v", err)
	}
	if !waitForBuildWatchPhase(t, buildWatch, os_build_service.RunPhase_RUN_PHASE_CANCELED) {
		t.Fatal("demoted reader WatchBuildRun did not remain alive to receive CANCELED update")
	}

	// Remove crossWriter from Space config: active authWatch must terminate promptly.
	assertWatchClosesOn(t, authWatch, func() {
		m.sharedObj.removePeer(crossWriter.peerID)
	}, "cross-account peer removal")

	// Open a watch for sameWriter, then remove sameWriter from Space config:
	// even a same-account peer must have its active watch revoked on Space removal.
	swAuth := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(swClient)
	swWatch, err := swAuth.WatchAuthoringState(m.ctx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		t.Fatalf("sameWriter WatchAuthoringState: %v", err)
	}
	defer swWatch.Close()
	if _, err := swWatch.Recv(); err != nil {
		t.Fatalf("sameWriter initial WatchAuthoringState recv: %v", err)
	}
	assertWatchClosesOn(t, swWatch, func() {
		m.sharedObj.removePeer(sameWriter.peerID)
	}, "same-account peer Space removal")

	// Re-add sameWriter, open a watch, and revoke local DevicePolicy.
	m.sharedObj.setRole(sameWriter.peerID, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	polWatch, err := swAuth.WatchAuthoringState(m.ctx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		t.Fatalf("policy-test WatchAuthoringState: %v", err)
	}
	defer polWatch.Close()
	if _, err := polWatch.Recv(); err != nil {
		t.Fatalf("policy-test initial WatchAuthoringState recv: %v", err)
	}
	assertWatchClosesOn(t, polWatch, func() {
		policy := m.policyStore.Snapshot()
		policy.ServedSpace = nil
		if err := device_policy.WriteFile(m.policyDir, policy); err != nil {
			t.Fatal(err)
		}
		if err := m.policyStore.Reload(); err != nil {
			t.Fatal(err)
		}
	}, "local DevicePolicy Space revocation")
	if _, err := swBuild.ListBuildRuns(m.ctx, &os_build_service.ListBuildRunsRequest{}); err == nil {
		t.Fatal("ListBuildRuns succeeded after local DevicePolicy revoked Space consent")
	}
}

// assertWatchClosesOn runs trigger and requires strm.Recv() to return an error/EOF promptly.
func assertWatchClosesOn(
	t *testing.T,
	strm os_workspace.SRPCWorkspaceAuthoringService_WatchAuthoringStateClient,
	trigger func(),
	reason string,
) {
	// Drain strm in a goroutine, fire trigger, and assert prompt termination.
	t.Helper()
	done := make(chan error, 1)
	go func() {
		for {
			if _, err := strm.Recv(); err != nil {
				done <- err
				return
			}
		}
	}()
	trigger()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("expected error/EOF on WatchAuthoringState after %s", reason)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("WatchAuthoringState did not terminate promptly after %s", reason)
	}
}

// TestRemoteOSHostPerCallerDraftIsolationAndConflict verifies that two remote
// writers editing the same workspace on one Linux host maintain completely
// isolated drafts and WatchAuthoringState streams, and that saving from
// Writer A causes conflict detection on Writer B's stale SaveDraft.
func TestRemoteOSHostPerCallerDraftIsolationAndConflict(t *testing.T) {
	// Connect two distinct remote Writers to the same Linux OS host.
	m := newOSHostMesh(t)
	writerA := m.addViewer(false, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	writerB := m.addViewer(false, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	clientA, _, relA, err := m.openOSServices(writerA, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer relA()
	clientB, _, relB, err := m.openOSServices(writerB, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatal(err)
	}
	defer relB()
	authA := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(clientA)
	authB := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(clientB)

	// Open WatchAuthoringState for both callers on the same workspace key.
	watchA, err := authA.WatchAuthoringState(m.ctx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		t.Fatal(err)
	}
	defer watchA.Close()
	if snapA0, err := watchA.Recv(); err != nil || snapA0.GetCommittedRevision() != 1 {
		t.Fatalf("watchA initial = %+v, err=%v", snapA0, err)
	}
	watchB, err := authB.WatchAuthoringState(m.ctx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		t.Fatal(err)
	}
	defer watchB.Close()
	if snapB0, err := watchB.Recv(); err != nil || snapB0.GetCommittedRevision() != 1 {
		t.Fatalf("watchB initial = %+v, err=%v", snapB0, err)
	}

	// Watch for any leaked events on watchB while only Writer A resolves its draft.
	watchBEvents := make(chan *os_workspace.WorkspaceAuthoringState, 8)
	go func() {
		for {
			s, rerr := watchB.Recv()
			if rerr != nil {
				return
			}
			watchBEvents <- s
		}
	}()
	resA, err := authA.ResolveDraft(m.ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          fixtureWorkspaceKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil || resA.GetSolveState().GetResolved() == nil {
		t.Fatalf("writerA ResolveDraft = %+v, err=%v", resA, err)
	}
	select {
	case leaked := <-watchBEvents:
		t.Fatalf("writerB watch leaked writerA private draft: %+v", leaked)
	case <-time.After(150 * time.Millisecond):
	}

	// Writer B independently resolves its own draft rev 2 against committed rev 1.
	resB, err := authB.ResolveDraft(m.ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          fixtureWorkspaceKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "n"},
		},
	})
	if err != nil || resB.GetSolveState().GetResolved() == nil {
		t.Fatalf("writerB ResolveDraft = %+v, err=%v", resB, err)
	}

	// Writer A saves first (rev 2); Writer B's stale SaveDraft triggers typed SolveConflict.
	saveA, err := authA.SaveDraft(m.ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 1,
	})
	if err != nil || !saveA.GetSaved() || saveA.GetState().GetCommittedRevision() != 2 {
		t.Fatalf("writerA SaveDraft = %+v, err=%v", saveA, err)
	}
	saveB, err := authB.SaveDraft(m.ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 1,
	})
	if err != nil {
		t.Fatalf("writerB SaveDraft unexpected RPC error: %v", err)
	}
	if saveB.GetSaved() || saveB.GetState().GetSolveState().GetConflict() == nil {
		t.Fatalf("writerB stale SaveDraft = %+v, want Saved=false with SolveConflict", saveB)
	}
}

// TestRemoteOSHostInvalidTargetSelfPeerAndDisconnection verifies fail-closed
// target validation (zero fallback), self-peer device_key enforcement on
// PlanBuild/StageAndAssembleHandoff, transport disconnect cleanup, reconnect
// continuity, and non-blocking concurrent 1 MiB-chunked StreamCatalog.
func TestRemoteOSHostInvalidTargetSelfPeerAndDisconnection(t *testing.T) {
	// Boot mesh and seed invalid target Devices alongside valid Host A and Host B.
	m := newOSHostMesh(t)
	writer := m.addViewer(true, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	protoID, _ := s4wave_device.OSServicesProtocolID(fixtureSkiffOSSpaceID)
	unreadyKey := "devices/linux-unready"
	m.seedDeviceObject(m.hostTB.Engine, unreadyKey, makeOSHostDevice(m.hostPeerID.String(), "linux-unready", string(protoID), fixtureSkiffOSSpaceID, false))
	revokedDev := makeOSHostDevice(m.hostPeerID.String(), "linux-revoked", string(protoID), fixtureSkiffOSSpaceID, true)
	revokedDev.RevokedAt = timestamppb.New(time.Unix(1700000000, 0))
	revokedKey := "devices/linux-revoked"
	m.seedDeviceObject(m.hostTB.Engine, revokedKey, revokedDev)

	// Verify AccessOSServices fails closed with no fallback on invalid targets.
	if _, _, _, err := m.openOSServices(writer, unreadyKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID); err == nil {
		t.Fatal("AccessOSServices succeeded on unready os-host Device")
	}
	if _, _, _, err := m.openOSServices(writer, revokedKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID); err == nil {
		t.Fatal("AccessOSServices succeeded on revoked Device")
	}
	if _, _, _, err := m.openOSServices(writer, fixtureDeviceKey, fixtureSkiffOSSpaceID, "wrong-space-id"); err == nil {
		t.Fatal("AccessOSServices succeeded with mismatched expected_space_id")
	}
	if _, _, _, err := m.openOSServices(writer, fixtureDeviceKey, "", ""); err == nil {
		t.Fatal("AccessOSServices succeeded with neither bound Space ID nor expected_space_id")
	}

	// Verify Host A rejects PlanBuild and StageAndAssembleHandoff naming Host B.
	wClient, _, relW, err := m.openOSServices(writer, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatal(err)
	}
	wBuild := os_build_service.NewSRPCOSBuildServiceClient(wClient)
	wSrc := os_sources_service.NewSRPCOSSourcesServiceClient(wClient)
	if _, err := wBuild.PlanBuild(m.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 fixtureOtherDeviceKey,
		ExpectedWorkspaceRevision: 1,
	}); err == nil || !strings.Contains(err.Error(), "does not match executing host peer") {
		t.Fatalf("PlanBuild with Host B device_key = %v, want self-peer mismatch", err)
	}
	if _, err := wSrc.StageAndAssembleHandoff(m.ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey: fixtureWorkspaceKey,
		DeviceKey:    fixtureOtherDeviceKey,
	}); err == nil || !strings.Contains(err.Error(), "does not match executing host peer") {
		t.Fatalf("StageAndAssembleHandoff with Host B device_key = %v, want self-peer mismatch", err)
	}

	// Plan a build and prove a concurrent >2.5 MiB StreamCatalog does not stall WatchBuildRun.
	planResp, err := wBuild.PlanBuild(m.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              fixtureWorkspaceKey,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 fixtureDeviceKey,
		ExpectedWorkspaceRevision: 1,
	})
	if err != nil {
		t.Fatalf("valid PlanBuild: %v", err)
	}
	buildWatch, err := wBuild.WatchBuildRun(m.ctx, &os_build_service.WatchBuildRunRequest{
		RunId:        planResp.GetSnapshot().GetRunId(),
		ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
	})
	if err != nil {
		t.Fatalf("WatchBuildRun: %v", err)
	}
	if _, err := buildWatch.Recv(); err != nil {
		t.Fatalf("initial WatchBuildRun recv: %v", err)
	}

	// Start multi-chunk StreamCatalog, pause after chunk 1, deliver live watch update, then finish catalog.
	m.kconfigEngine.largeMode.Store(true)
	wAuth := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(wClient)
	bigStream, err := wAuth.StreamCatalog(m.ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: fixtureWorkspaceKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	})
	if err != nil {
		t.Fatalf("large StreamCatalog open: %v", err)
	}
	firstChunk, err := bigStream.Recv()
	if err != nil || len(firstChunk.GetData()) == 0 {
		t.Fatalf("large StreamCatalog first chunk = %+v, err=%v", firstChunk, err)
	}

	// Deliver a live CancelBuildRun watch event while StreamCatalog is paused mid-transfer.
	if _, err := wBuild.CancelBuildRun(m.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:  planResp.GetSnapshot().GetRunId(),
		Reason: "non-blocking check during StreamCatalog",
	}); err != nil {
		t.Fatalf("CancelBuildRun during StreamCatalog: %v", err)
	}
	if !waitForBuildWatchPhase(t, buildWatch, os_build_service.RunPhase_RUN_PHASE_CANCELED) {
		t.Fatal("WatchBuildRun stalled while large StreamCatalog was mid-stream")
	}
	drainAndVerifyMultiChunkCatalog(t, bigStream, firstChunk.GetData())

	// Release child resource ref -> active watch cancels promptly; reconnect preserves s.runs.
	authWatch, err := wAuth.WatchAuthoringState(m.ctx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		t.Fatalf("WatchAuthoringState: %v", err)
	}
	if _, err := authWatch.Recv(); err != nil {
		t.Fatalf("initial WatchAuthoringState recv: %v", err)
	}
	assertWatchClosesOn(t, authWatch, relW, "child resource release")

	// Reconnect a fresh AccessOSServices handle and verify host preserved s.runs.
	wClient2, _, relW2, err := m.openOSServices(writer, fixtureDeviceKey, fixtureSkiffOSSpaceID, fixtureSkiffOSSpaceID)
	if err != nil {
		t.Fatalf("reconnect AccessOSServices: %v", err)
	}
	defer relW2()
	wBuild2 := os_build_service.NewSRPCOSBuildServiceClient(wClient2)
	runsAfterReconnect, err := wBuild2.ListBuildRuns(m.ctx, &os_build_service.ListBuildRunsRequest{})
	if err != nil || len(runsAfterReconnect.GetRuns()) != 1 || runsAfterReconnect.GetRuns()[0].GetRunId() != planResp.GetSnapshot().GetRunId() {
		t.Fatalf("ListBuildRuns after reconnect = %+v, err=%v", runsAfterReconnect, err)
	}

	// Re-subscribe WatchBuildRun by (run_id, child_space_id) on the reconnected handle.
	reWatch, err := wBuild2.WatchBuildRun(m.ctx, &os_build_service.WatchBuildRunRequest{
		RunId:        planResp.GetSnapshot().GetRunId(),
		ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
	})
	if err != nil {
		t.Fatalf("WatchBuildRun reconnect: %v", err)
	}
	defer reWatch.Close()
	if snap, err := reWatch.Recv(); err != nil || snap.GetRunId() != planResp.GetSnapshot().GetRunId() {
		t.Fatalf("WatchBuildRun reconnect recv = %+v, err=%v", snap, err)
	}

	// Stop the viewer's SessionTransport and confirm active watch terminates promptly.
	wAuth2 := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(wClient2)
	discWatch, err := wAuth2.WatchAuthoringState(m.ctx, &os_workspace.WatchAuthoringStateRequest{WorkspaceKey: fixtureWorkspaceKey})
	if err != nil {
		t.Fatalf("disconnect WatchAuthoringState: %v", err)
	}
	if _, err := discWatch.Recv(); err != nil {
		t.Fatalf("disconnect initial recv: %v", err)
	}
	assertWatchClosesOn(t, discWatch, writer.stop, "viewer SessionTransport disconnect")
}

// drainAndVerifyMultiChunkCatalog drains remaining chunks from strm after
// firstData, requiring >= 2 chunks and matching SHA-256 digest.
func drainAndVerifyMultiChunkCatalog(
	t *testing.T,
	strm os_workspace.SRPCWorkspaceAuthoringService_StreamCatalogClient,
	firstData []byte,
) {
	// Accumulate all remaining chunks until EOF and verify final SHA-256 digest.
	t.Helper()
	defer strm.Close()
	totalBytes := append([]byte(nil), firstData...)
	chunkCount := 1
	var finalDigest string
	for {
		pkt, err := strm.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("large StreamCatalog recv: %v", err)
		}
		chunkCount++
		totalBytes = append(totalBytes, pkt.GetData()...)
		if pkt.GetEof() {
			finalDigest = pkt.GetPayloadSha256()
		}
	}

	// Require multi-chunk framing and matching SHA-256 across all concatenated bytes.
	if chunkCount < 2 {
		t.Fatalf("expected multi-chunk StreamCatalog (>=2 chunks), got %d chunks (%d bytes)", chunkCount, len(totalBytes))
	}
	sum := sha256.Sum256(totalBytes)
	if hex.EncodeToString(sum[:]) != finalDigest {
		t.Fatalf("StreamCatalog SHA-256 mismatch: got %x, want %s", sum, finalDigest)
	}
}

// readStreamCatalog drains strm and verifies SHA-256 integrity of all chunks.
func readStreamCatalog(
	t *testing.T,
	strm os_workspace.SRPCWorkspaceAuthoringService_StreamCatalogClient,
) ([]byte, string) {
	// Accumulate all chunks until EOF and verify final SHA-256 digest.
	t.Helper()
	defer strm.Close()
	var buf []byte
	var digest string
	for {
		chunk, err := strm.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("StreamCatalog recv: %v", err)
		}
		buf = append(buf, chunk.GetData()...)
		if chunk.GetEof() {
			digest = chunk.GetPayloadSha256()
		}
	}
	sum := sha256.Sum256(buf)
	if hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("StreamCatalog digest mismatch: got %x, want %s", sum, digest)
	}
	return buf, digest
}

// waitForBuildWatchPhase reads buildWatch until wantPhase arrives or timeout elapses.
func waitForBuildWatchPhase(
	t *testing.T,
	strm os_build_service.SRPCOSBuildService_WatchBuildRunClient,
	wantPhase os_build_service.RunPhase,
) bool {
	// Read stream updates in a goroutine bounded by a 5-second timeout.
	t.Helper()
	resultCh := make(chan bool, 1)
	go func() {
		for {
			snap, err := strm.Recv()
			if err != nil {
				resultCh <- false
				return
			}
			if snap.GetPhase() == wantPhase {
				resultCh <- true
				return
			}
		}
	}()
	select {
	case ok := <-resultCh:
		return ok
	case <-time.After(5 * time.Second):
		return false
	}
}
