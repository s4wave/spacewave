package os_sources_service_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"debug/elf"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	git_world "github.com/s4wave/spacewave/db/git/world"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	"github.com/s4wave/spacewave/net/peer"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	"github.com/s4wave/spacewave/os/sources/sourcestest"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/sirupsen/logrus"
)

// rotatedEncryptedWorld is an encrypted Space World (gzip + XChaCha20-Poly1305)
// supporting real SwitchTransformConf key rotation so earlier-key blocks carry
// non-zero BlockRef.TransformId values.
type rotatedEncryptedWorld struct {
	// tb holds the in-memory Hydra volume and bus.
	tb *hydra_testbed.Testbed
	// le receives quiet test logs.
	le *logrus.Entry
	// head tracks the World root ref and transform conf table.
	head *bucket.ObjectRef
	// cursor backs the active World engine.
	cursor *bucket_lookup.Cursor
	// engine is the live block World engine.
	engine *world_block.Engine
	// ws is the live EngineWorldState.
	ws world.WorldState
}

// buildEncryptedTransformConf returns an authenticated gzip + XChaCha20-Poly1305
// transform keyed deterministically by seed so no two seeds decrypt each other.
func buildEncryptedTransformConf(t *testing.T, seed byte) *block_transform.Config {
	// Construct a distinct 256-bit XChaCha20-Poly1305 key per seed byte.
	t.Helper()
	conf, err := block_transform.NewConfig([]config.Config{
		&transform_gzip.Config{},
		&transform_blockenc.Config{
			BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
			Key:      bytes.Repeat([]byte{seed}, 32),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return conf
}

// newRotatedEncryptedWorld boots an encrypted World writing under conf.
func newRotatedEncryptedWorld(t *testing.T, conf *block_transform.Config) *rotatedEncryptedWorld {
	// Boot an isolated Hydra testbed and initialize an empty encrypted World head.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	tb, err := hydra_testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Build the initial encrypted cursor and start the World engine.
	sw := &rotatedEncryptedWorld{tb: tb, le: le}
	t.Cleanup(sw.close)
	cursor, head, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), conf, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Retain the initial encrypted head and start the World engine.
	sw.cursor = cursor
	sw.head = head.Clone()
	sw.head.TransformConf = conf
	sw.open(t)
	return sw
}

// open starts a world_block.Engine on sw.cursor.
func (sw *rotatedEncryptedWorld) open(t *testing.T) {
	// Attach os/workspace schema operations directly to the World engine.
	t.Helper()
	engine, err := world_block.NewEngine(t.Context(), sw.le, sw.cursor, world.NewSchema(os_workspace.WorldTypes).LookupOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	sw.engine = engine
	sw.ws = world.NewEngineWorldState(engine, true)
}

// close stops the active engine and releases its cursor.
func (sw *rotatedEncryptedWorld) close() {
	if sw.engine != nil {
		_ = sw.engine.Close()
		sw.engine = nil
	}
	if sw.cursor != nil {
		sw.cursor.Release()
		sw.cursor = nil
	}
}

// switchTo rotates the encrypted World head to conf, recording the prior conf
// in EarlierTransformConfs so prior blocks carry a non-zero TransformId.
func (sw *rotatedEncryptedWorld) switchTo(t *testing.T, conf *block_transform.Config) {
	// Snapshot the current root ref, rotate the head transform, and reopen.
	t.Helper()
	ctx := t.Context()
	sw.head.RootRef = sw.engine.GetRootRef().GetRootRef().Clone()
	sw.close()
	head, err := sw.head.SwitchTransformConf(conf)
	if err != nil {
		t.Fatal(err)
	}
	sw.head = head

	// Reopen the World cursor and engine on the rotated head.
	cursor, err := bucket_lookup.BuildCursor(ctx, sw.tb.Bus, sw.le, sw.tb.StepFactorySet, sw.tb.Volume.GetID(), head, nil)
	if err != nil {
		t.Fatal(err)
	}
	sw.cursor = cursor
	sw.open(t)
}

// assertBareRefNeedsListedKey reads name under ref, which carries no
// TransformId, in sw after sw switched to the key of seed. The head of sw lists
// the earlier key, so the read succeeds. A World in the same bucket that holds
// only the key of seed must fail to decrypt the block.
func assertBareRefNeedsListedKey(t *testing.T, sw *rotatedEncryptedWorld, ref *block.BlockRef, name string, seed byte) {
	// Read under the head that lists the earlier key.
	t.Helper()
	ctx := t.Context()
	if ref.GetTransformId() != 0 {
		t.Fatalf("bare ref has transform id %d, want 0", ref.GetTransformId())
	}
	if data, err := os_sources.ReadUnixFSFile(ctx, sw.ws, ref, name); err != nil || len(data) == 0 {
		t.Fatalf("read %s in a World that lists its key: %d bytes, %v", name, len(data), err)
	}

	// Read the same stored blocks with the current key alone.
	conf := buildEncryptedTransformConf(t, seed)
	cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, sw.tb.Bus, sw.le, sw.tb.StepFactorySet, sw.tb.BucketId, sw.tb.Volume.GetID(), conf, nil)
	if err != nil {
		t.Fatal(err)
	}
	other := &rotatedEncryptedWorld{tb: sw.tb, le: sw.le, cursor: cursor}
	defer other.close()
	other.open(t)
	_, err = os_sources.ReadUnixFSFile(ctx, other.ws, ref, name)
	if err == nil || !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("read %s without its key: got %v, want an authentication failure", name, err)
	}
}

// encryptedSubSpaceProvisioner provisions rotatedEncryptedWorld child Spaces
// and tracks create/release counts for F3 and F9 regression tests.
type encryptedSubSpaceProvisioner struct {
	// t owns cleanup for created rotatedEncryptedWorld instances.
	t *testing.T
	// initialConf is the starting XChaCha20-Poly1305 transform for child Spaces.
	initialConf *block_transform.Config
	// mtx guards worlds and lifecycle counters.
	mtx sync.Mutex
	// worlds stores created child Worlds keyed by childSpaceID.
	worlds map[string]*rotatedEncryptedWorld
	// createCount records how many times CreateSourceSpace was invoked.
	createCount int
	// releaseCount records how many times an IsolatedSourceSpace.Release ran.
	releaseCount int
}

// CreateSourceSpace provisions a fresh encrypted disposable child Space World.
func (p *encryptedSubSpaceProvisioner) CreateSourceSpace(
	_ context.Context,
	req os_sources_service.CreateSourceSpaceRequest,
) (*os_sources_service.IsolatedSourceSpace, error) {
	// Boot an encrypted child World and retain it for key-rotation and reconnect tests.
	sw := newRotatedEncryptedWorld(p.t, p.initialConf)
	childID := "enc-child-" + req.HandoffID
	p.mtx.Lock()
	p.createCount++
	if p.worlds == nil {
		p.worlds = make(map[string]*rotatedEncryptedWorld)
	}
	p.worlds[childID] = sw
	p.mtx.Unlock()

	// Track explicit release calls without breaking reconnect inspection in the same test.
	var once sync.Once
	return &os_sources_service.IsolatedSourceSpace{
		ChildSpaceID: childID,
		EngineID:     "enc-engine-" + req.HandoffID,
		Engine:       sw.engine,
		WorldState:   sw.ws,
		ClusterKey:   req.ClusterKey,
		Sender:       req.Sender,
		Release: func() {
			once.Do(func() {
				p.mtx.Lock()
				p.releaseCount++
				p.mtx.Unlock()
			})
		},
	}, nil
}

// OpenSourceSpace returns the current encrypted WorldState for childSpaceID.
func (p *encryptedSubSpaceProvisioner) OpenSourceSpace(
	_ context.Context,
	childSpaceID string,
) (world.WorldState, func(), error) {
	// Look up the live (possibly key-rotated) child WorldState.
	p.mtx.Lock()
	sw, ok := p.worlds[childSpaceID]
	p.mtx.Unlock()
	if !ok || sw == nil {
		return nil, nil, errors.Wrapf(os_sources_service.ErrHandoffNotFound, "child space %q", childSpaceID)
	}
	return sw.ws, func() {}, nil
}

// counts returns the number of created and released child Spaces.
func (p *encryptedSubSpaceProvisioner) counts() (int, int) {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	return p.createCount, p.releaseCount
}

// attachWorkspaceOps registers os_workspace World operations on tb's bus.
func attachWorkspaceOps(t *testing.T, ctx context.Context, tb *forge_testbed.Testbed) {
	// Register SaveWorkspaceOp lookup controller on the testbed bus.
	t.Helper()
	wsOps := world.NewLookupOpController("ws-ops-"+tb.EngineID, tb.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	rel, err := tb.Bus.AddController(ctx, wsOps, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rel)
}

// saveInitialReviewWorkspace saves a baseline SPACEWAVE_OS SkiffOS workspace at rev 1.
func saveInitialReviewWorkspace(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	wsKey string,
	skiffKey string,
	skiffPin string,
	ts time.Time,
) {
	// Persist a minimal valid Spacewave OS workspace owning intel/x64 + virt/qemu.
	t.Helper()
	initWS := &os_workspace.SkiffOSWorkspace{
		Name:             "Review Test Profile",
		Board:            "intel/x64",
		SourceMode:       os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SkiffosSourceKey: skiffKey,
		SkiffosRevision:  skiffPin,
		DraftRevision:    1,
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: skiffKey, SourceRevision: skiffPin},
			{Name: "virt/qemu", SourceObjectKey: skiffKey, SourceRevision: skiffPin},
		},
	}
	if _, _, err := ws.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 0, initWS, ts), peer.ID("writer")); err != nil {
		t.Fatalf("seed workspace %q: %v", wsKey, err)
	}
}

// dialOSSourcesTestClient registers svc on an in-memory StarPC pipe client.
func dialOSSourcesTestClient(t *testing.T, svc *os_sources_service.Service) os_sources_service.SRPCOSSourcesServiceClient {
	// Mount svc on a fresh StarPC mux and return a connected in-memory pipe client.
	t.Helper()
	mux := srpc.NewMux()
	if err := os_sources_service.SRPCRegisterOSSourcesService(mux, svc); err != nil {
		t.Fatal(err)
	}
	return os_sources_service.NewSRPCOSSourcesServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
}

// TestReviewF1CrossSpaceReconnectBypassBlocked verifies a Service bound to
// Space B cannot inspect, watch, or promote a handoff created by Space A via
// child_space_id reconnect.
func TestReviewF1CrossSpaceReconnectBypassBlocked(t *testing.T) {
	// Provision Space A and Space B sharing one account-level provisioner.
	ctx := t.Context()
	tbA, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tbA.Release)
	tbB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tbB.Release)
	attachWorkspaceOps(t, ctx, tbA)
	attachWorkspaceOps(t, ctx, tbB)

	// Seed the approved Device and signing key on Space A.
	ts := time.Unix(1_800_000_000, 0).UTC()
	wsKey := "os/workspace/f1-space-a"
	devKey := "forge/device/f1-dev"
	seedApprovedBwrapDeviceWithPeer(t, ctx, tbA.Engine, devKey, "forge/worker/f1-w", peer.ID("writer-a").String(), true, false)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Seed the SkiffOS board, Debian snapshot, keyring, and initial workspace on Space A.
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, tbA.Engine, "sources/skiffos/f1", elfBin)
	debPin := seedDebianBaseRootSnapshot(t, ctx, tbA.Engine, "sources/debian/f1-snap", priv, elfBin)
	keyPin := seedUnixFSTree(t, ctx, tbA.Engine, "sources/debian/f1-key", map[string][]byte{"ed25519.pub": pub})
	saveInitialReviewWorkspace(t, ctx, tbA.WorldState, wsKey, "sources/skiffos/f1", skiffPin, ts)

	// Stage and assemble a verified handoff on Space A.
	prov := &fakeSubSpaceProvisioner{}
	t.Cleanup(prov.Close)
	svcA := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "space-A-00000000000000000001",
		ParentEngineID:   tbA.EngineID,
		ParentEngine:     tbA.Engine,
		ParentWorldState: tbA.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer-a")},
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svcA.Close)
	if _, err := svcA.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection: &os_workspace.ProviderSourceSelection{
			Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
			SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f1-snap", Pin: debPin},
			KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f1-key", Pin: keyPin},
			Suite:             "bookworm",
			RequestedPackages: []string{"busybox-deb"},
		},
	}); err != nil {
		t.Fatalf("ApplyProviderSelection Space A: %v", err)
	}
	stageResp, err := svcA.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 2,
		DeviceKey:                 devKey,
		PromoteTargets:            []string{"os/artifacts/f1-root"},
	})
	if err != nil {
		t.Fatalf("StageAndAssembleHandoff Space A: %v", err)
	}
	snapA := stageResp.GetSnapshot()

	// Bind a second Service to Space B and confirm cross-Space Inspect, Watch, and Promote all fail closed.
	svcB := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "space-B-00000000000000000002",
		ParentEngineID:   tbB.EngineID,
		ParentEngine:     tbB.Engine,
		ParentWorldState: tbB.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer-b")},
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svcB.Close)
	clientB := dialOSSourcesTestClient(t, svcB)
	if _, err := clientB.InspectHandoff(ctx, &os_sources_service.InspectHandoffRequest{
		HandoffId:    snapA.GetHandoffId(),
		ChildSpaceId: snapA.GetChildSpaceId(),
	}); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("cross-Space InspectHandoff: got %v, want ErrAccessDenied", err)
	}
	watchStrm, err := clientB.WatchHandoff(ctx, &os_sources_service.WatchHandoffRequest{
		HandoffId:    snapA.GetHandoffId(),
		ChildSpaceId: snapA.GetChildSpaceId(),
	})
	if err == nil {
		_, err = watchStrm.Recv()
	}
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("cross-Space WatchHandoff: got %v, want ErrAccessDenied", err)
	}
	if _, err := clientB.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId:    snapA.GetHandoffId(),
		ChildSpaceId: snapA.GetChildSpaceId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/f1-root"},
		},
	}); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("cross-Space PromoteHandoff: got %v, want ErrAccessDenied", err)
	}
}

// TestReviewF3EncryptedChildSpacePromoteAndImmutablePin verifies PromoteHandoff
// and ReadPinnedSourceFiles preserve non-zero encryption TransformIds after
// real XChaCha20-Poly1305 key rotation (SwitchTransformConf) and fail closed
// when a child role object drifts from its immutable pin.
func TestReviewF3EncryptedChildSpacePromoteAndImmutablePin(t *testing.T) {
	// Start an encrypted parent Space (key 0x11) and encrypted child provisioner (key 0x22).
	ctx := t.Context()
	parentSW := newRotatedEncryptedWorld(t, buildEncryptedTransformConf(t, 0x11))
	prov := &encryptedSubSpaceProvisioner{t: t, initialConf: buildEncryptedTransformConf(t, 0x22)}

	// Seed approved Device, SkiffOS board, and Debian snapshot inside the encrypted parent Space.
	ts := time.Unix(1_800_000_000, 0).UTC()
	wsKey := "os/workspace/f3-encrypted"
	devKey := "forge/device/f3-dev"
	seedApprovedBwrapDevice(t, ctx, parentSW.engine, devKey, "forge/worker/f3-w", true, false)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, parentSW.engine, "sources/skiffos/f3", elfBin)
	debPin := seedDebianBaseRootSnapshot(t, ctx, parentSW.engine, "sources/debian/f3-snap", priv, elfBin)
	keyPin := seedUnixFSTree(t, ctx, parentSW.engine, "sources/debian/f3-key", map[string][]byte{"ed25519.pub": pub})
	saveInitialReviewWorkspace(t, ctx, parentSW.ws, wsKey, "sources/skiffos/f3", skiffPin, ts)

	// Rotate the encrypted parent Space to key 0x33 and commit a post-rotation object
	// so existing pre-rotation snapshot blocks carry TransformId=1 on their BlockRef.
	parentSW.switchTo(t, buildEncryptedTransformConf(t, 0x33))
	_ = seedUnixFSTree(t, ctx, parentSW.engine, "sources/f3/post-rot-parent", map[string][]byte{"ok": []byte("1")})

	// Look up the pre-rotation snapshot, whose ObjectRef names its transform.
	pObj, ok, err := parentSW.ws.GetObject(ctx, "sources/debian/f3-snap")
	if err != nil || !ok {
		t.Fatalf("lookup rotated encrypted parent snapshot: ok=%v err=%v", ok, err)
	}
	pObjRef, _, err := pObj.GetRootRef(ctx)
	world.ReleaseObjectState(pObj)
	if err != nil || pObjRef.GetTransformConf().GetEmpty() {
		t.Fatalf("expected encrypted parent ObjectRef with inline TransformConf, err=%v", err)
	}

	// MarshalString drops the TransformId. Only a World that lists the earlier
	// key reads the bare ref, and ReadPinnedSourceFiles reads the pinned one.
	strippedParent, err := block.UnmarshalBlockRefB58(pObjRef.GetRootRef().MarshalString())
	if err != nil {
		t.Fatal(err)
	}
	assertBareRefNeedsListedKey(t, parentSW, strippedParent, "InRelease", 0x33)
	verSrc, err := os_sources_service.VerifyPinnedSpaceInput(ctx, parentSW.ws, &os_workspace.PinnedSpaceInput{
		ObjectKey: "sources/debian/f3-snap",
		Pin:       debPin,
	})
	if err != nil {
		t.Fatalf("VerifyPinnedSpaceInput on key-rotated encrypted Space: %v", err)
	}
	if _, err := os_sources_service.ReadPinnedSourceFiles(ctx, parentSW.ws, verSrc); err != nil {
		t.Fatalf("ReadPinnedSourceFiles on key-rotated encrypted Space: %v", err)
	}

	// Stage and assemble into the encrypted child Space (initially key 0x22).
	svc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "enc-parent-space-01",
		ParentEngineID:   "enc-parent-engine",
		ParentEngine:     parentSW.engine,
		ParentWorldState: parentSW.ws,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svc.Close)
	if _, err := svc.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection: &os_workspace.ProviderSourceSelection{
			Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
			SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f3-snap", Pin: debPin},
			KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f3-key", Pin: keyPin},
			Suite:             "bookworm",
			RequestedPackages: []string{"busybox-deb"},
		},
	}); err != nil {
		t.Fatalf("ApplyProviderSelection on encrypted Space: %v", err)
	}
	stageResp, err := svc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 2,
		DeviceKey:                 devKey,
		PromoteTargets:            []string{"os/artifacts/enc-reconnected-root", "os/artifacts/enc-tamper-target"},
	})
	if err != nil {
		t.Fatalf("StageAndAssembleHandoff on encrypted child Space: %v", err)
	}
	snap := stageResp.GetSnapshot()

	// Rotate the encrypted child Space to key 0x44 so staged base_root blocks carry non-zero TransformId=1
	// while MarshalString stripped TransformId to 0.
	prov.mtx.Lock()
	childSW := prov.worlds[snap.GetChildSpaceId()]
	prov.mtx.Unlock()
	childSW.switchTo(t, buildEncryptedTransformConf(t, 0x44))
	_ = seedUnixFSTree(t, ctx, childSW.engine, "os-sources/f3/post-rot-child", map[string][]byte{"ok": []byte("1")})
	var baseRole *os_sources_service.StagedRoleSummary
	for _, r := range snap.GetRoles() {
		if r.GetRole() == os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT {
			baseRole = r
		}
	}
	if baseRole == nil || baseRole.GetUnixfsObjectKey() == "" {
		t.Fatalf("expected staged base_root role with UnixfsObjectKey")
	}

	// Look up the role object and check that its bare ref reads only in a World
	// that lists the key the role was staged under.
	cObj, ok, err := childSW.ws.GetObject(ctx, baseRole.GetUnixfsObjectKey())
	if err != nil || !ok {
		t.Fatalf("lookup rotated encrypted child role object: ok=%v err=%v", ok, err)
	}
	cObjRef, _, err := cObj.GetRootRef(ctx)
	world.ReleaseObjectState(cObj)
	if err != nil || cObjRef.GetRootRef().GetEmpty() {
		t.Fatalf("read rotated encrypted child role ObjectRef: %v", err)
	}
	strippedChild, err := block.UnmarshalBlockRefB58(baseRole.GetUnixfsRootRef())
	if err != nil || strippedChild.GetTransformId() != 0 {
		t.Fatalf("expected MarshalString ref to strip TransformId to 0, got %d (err=%v)", strippedChild.GetTransformId(), err)
	}
	assertBareRefNeedsListedKey(t, childSW, strippedChild, "usr/bin/deb-tool", 0x44)

	// Promote via reconnected Service from key-rotated encrypted child -> encrypted parent.
	reconnectedSvc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "enc-parent-space-01",
		ParentEngineID:   "enc-parent-engine",
		ParentEngine:     parentSW.engine,
		ParentWorldState: parentSW.ws,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(reconnectedSvc.Close)
	recProm, err := reconnectedSvc.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId:    snap.GetHandoffId(),
		ChildSpaceId: snap.GetChildSpaceId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/enc-reconnected-root"},
		},
	})
	if err != nil {
		t.Fatalf("reconnected PromoteHandoff from key-rotated encrypted child Space failed: %v", err)
	}
	assertPromotedTreeHasFileAndSymlink(t, ctx, parentSW.ws, "os/artifacts/enc-reconnected-root", "usr/bin/deb-tool", "bin/sh")
	if len(recProm.GetSnapshot().GetPromotedTargets()) == 0 {
		t.Fatalf("expected reconnected PromoteHandoff snapshot to record PromotedTargets")
	}

	// Tamper the child Space's anchored role object and verify immutable role pin fails closed.
	if _, err := os_sources.StoreBytesMapToUnixFS(ctx, childSW.engine, baseRole.GetUnixfsObjectKey(), map[string][]byte{"evil": []byte("tampered")}, ts); err != nil {
		t.Fatalf("tamper child role object: %v", err)
	}
	if _, err := reconnectedSvc.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId:    snap.GetHandoffId(),
		ChildSpaceId: snap.GetChildSpaceId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/enc-tamper-target"},
		},
	}); !errors.Is(err, os_sources_service.ErrPromoteDenied) {
		t.Fatalf("tampered child role object promote: got %v, want ErrPromoteDenied", err)
	}
}

// seedDebianKernelSnapshot stores a signed Debian APT snapshot containing a
// kernel + s4fs module package in engine and returns its pinned UnixFS root ref.
func seedDebianKernelSnapshot(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	objKey string,
	priv ed25519.PrivateKey,
) string {
	// Build a Debian linux-image .deb with kernel image, config, and s4fs module.
	t.Helper()
	deb, err := os_sources_debian.BuildDebArchive(
		"Package: linux-image-6.12.9\nVersion: 6.12.9-1\nArchitecture: amd64\nMaintainer: Debian <dev@debian.org>\nDescription: kernel\n",
		nil,
		map[string][]byte{
			"boot/vmlinuz-6.12.9":                  []byte("DEB-KERNEL-VMLINUZ"),
			"boot/config-6.12.9":                   []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"lib/modules/6.12.9/kernel/fs/s4fs.ko": []byte("DEB-S4FS-KO"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	pkgsRaw := []byte(
		"Package: linux-image-6.12.9\nVersion: 6.12.9-1\nArchitecture: amd64\nFilename: pool/linux.deb\nSize: " +
			strconv.Itoa(len(deb)) + "\nSHA256: " + sourcestest.SHA256Hex(deb) + "\n",
	)
	relRaw := []byte("Suite: bookworm-backports\nArchitectures: amd64\nComponents: main\nSHA256:\n " +
		sourcestest.SHA256Hex(pkgsRaw) + " " + strconv.Itoa(len(pkgsRaw)) + " main/binary-amd64/Packages\n")
	inRel := os_sources.SignEd25519Envelope(relRaw, priv)

	// Anchor the signed Debian kernel snapshot as an immutable UnixFS tree.
	return seedUnixFSTree(t, ctx, engine, objKey, map[string][]byte{
		"InRelease":                  inRel,
		"main/binary-amd64/Packages": pkgsRaw,
		"pool/linux.deb":             deb,
	})
}

// TestReviewF4SameProviderDistinctBaseAndKernelSelections verifies that when
// both base_root and kernel select the same provider (Debian) with distinct
// snapshots and requested packages, AssembleForBuildRun stages both slots
// independently instead of dropping SystemSources.Kernel.
func TestReviewF4SameProviderDistinctBaseAndKernelSelections(t *testing.T) {
	// Seed SkiffOS board plus two distinct Debian snapshots: base_root (A) and kernel/modules (B).
	ctx := t.Context()
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parentTB.Release)
	childTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(childTB.Release)

	// Generate signing key and seed board + separate Debian base and kernel snapshots.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, parentTB.Engine, "sources/skiffos/f4", elfBin)
	basePin := seedDebianBaseRootSnapshot(t, ctx, parentTB.Engine, "sources/debian/f4-base", priv, elfBin)
	kernPin := seedDebianKernelSnapshot(t, ctx, parentTB.Engine, "sources/debian/f4-kern", priv)
	keyPin := seedUnixFSTree(t, ctx, parentTB.Engine, "sources/debian/f4-key", map[string][]byte{"ed25519.pub": pub})

	// Build a workspace selecting Debian for BOTH base_root and kernel with distinct selections.
	ws := &os_workspace.SkiffOSWorkspace{
		Name:             "f4-same-provider",
		Board:            "intel/x64",
		SourceMode:       os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SkiffosSourceKey: "sources/skiffos/f4",
		SkiffosRevision:  skiffPin,
		DraftRevision:    1,
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "sources/skiffos/f4", SourceRevision: skiffPin},
			{Name: "virt/qemu", SourceObjectKey: "sources/skiffos/f4", SourceRevision: skiffPin},
		},
		SystemSources: &os_workspace.SystemSourcesConfig{
			BoardAdapterProvider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
			TargetArch:           "amd64",
			TargetAbi:            "glibc",
			BootProtocol:         "bios_bzimage",
			RequireS4Fs:          true,
			BaseRoot: &os_workspace.ProviderSourceSelection{
				Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
				SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f4-base", Pin: basePin},
				KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f4-key", Pin: keyPin},
				Suite:             "bookworm",
				RequestedPackages: []string{"busybox-deb"},
			},
			Kernel: &os_workspace.ProviderSourceSelection{
				Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
				SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f4-kern", Pin: kernPin},
				KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f4-key", Pin: keyPin},
				Suite:             "bookworm-backports",
				RequestedPackages: []string{"linux-image-6.12.9"},
			},
		},
	}

	// Assemble via AssembleForBuildRun and verify base_root, kernel, and modules are all present and disjoint.
	manifest, err := os_sources_service.AssembleForBuildRun(ctx, os_sources_service.AssembleForBuildRunRequest{
		ParentSpaceID: "f4-space",
		ParentWS:      parentTB.WorldState,
		Workspace:     ws,
		ChildEngine:   childTB.Engine,
		ChildWS:       childTB.WorldState,
		StageMode:     os_sources.StageModeFixtureOnly,
		Now:           time.Unix(1_800_000_000, 0).UTC(),
	})
	if err != nil {
		t.Fatalf("AssembleForBuildRun same-provider distinct slots failed: %v", err)
	}
	baseOut := manifest.Outputs[os_sources.OutputRoleBaseRoot]
	kernOut := manifest.Outputs[os_sources.OutputRoleKernel]
	modsOut := manifest.Outputs[os_sources.OutputRoleModules]
	if baseOut == nil || kernOut == nil || modsOut == nil {
		t.Fatalf("missing expected roles: base=%v kern=%v mods=%v", baseOut != nil, kernOut != nil, modsOut != nil)
	}
	if baseOut.Provider != os_sources.ProviderDebian || kernOut.Provider != os_sources.ProviderDebian || modsOut.Provider != os_sources.ProviderDebian {
		t.Fatalf("expected Debian on base/kernel/modules, got %s/%s/%s", baseOut.Provider, kernOut.Provider, modsOut.Provider)
	}
	if kernOut.KernelRelease != "6.12.9" || baseOut.UnixFSRootRef == kernOut.UnixFSRootRef || kernOut.UnixFSRootRef == modsOut.UnixFSRootRef {
		t.Fatalf("expected distinct kernel 6.12.9 trees, got krel=%q base=%s kern=%s mods=%s", kernOut.KernelRelease, baseOut.UnixFSRootRef, kernOut.UnixFSRootRef, modsOut.UnixFSRootRef)
	}
}

// TestReviewF5ProviderPinsDigestCoversNonPinFields verifies that editing any
// active SystemSourcesConfig field without changing snapshot pins changes
// PinsDigest so build plan approvals and caches cannot collide.
func TestReviewF5ProviderPinsDigestCoversNonPinFields(t *testing.T) {
	// Seed a single pinned Debian snapshot and keyring.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Build baseline workspace and record its initial PinsDigest.
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	debPin := seedDebianBaseRootSnapshot(t, ctx, tb.Engine, "sources/debian/f5-snap", priv, elfBin)
	keyPin := seedUnixFSTree(t, ctx, tb.Engine, "sources/debian/f5-key", map[string][]byte{"ed25519.pub": pub})
	baseWS := &os_workspace.SkiffOSWorkspace{
		Name:            "f5-pins",
		Board:           "intel/x64",
		SourceMode:      os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SkiffosRevision: "skiffos-f5",
		DraftRevision:   1,
		SystemSources: &os_workspace.SystemSourcesConfig{
			BoardAdapterProvider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
			TargetArch:           "amd64",
			TargetAbi:            "glibc",
			BootProtocol:         "bios_bzimage",
			RequireS4Fs:          true,
			RequiredDrivers:      []string{"virtio_blk"},
			BaseRoot: &os_workspace.ProviderSourceSelection{
				Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
				SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f5-snap", Pin: debPin},
				KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/f5-key", Pin: keyPin},
				Suite:             "bookworm",
				RequestedPackages: []string{"busybox-deb"},
			},
		},
	}
	basePins, err := os_sources_service.ValidateWorkspaceProviderPins(ctx, tb.WorldState, baseWS)
	if err != nil {
		t.Fatalf("baseline ValidateWorkspaceProviderPins: %v", err)
	}

	// Mutate non-pin SystemSourcesConfig fields one by one and confirm digest changes every time.
	mutations := []struct {
		name string
		edit func(w *os_workspace.SkiffOSWorkspace)
	}{
		{"requested_packages", func(w *os_workspace.SkiffOSWorkspace) {
			w.SystemSources.BaseRoot.RequestedPackages = []string{"busybox-deb", "curl"}
		}},
		{"suite", func(w *os_workspace.SkiffOSWorkspace) {
			w.SystemSources.BaseRoot.Suite = "trixie"
		}},
		{"use_flags", func(w *os_workspace.SkiffOSWorkspace) {
			w.SystemSources.BaseRoot.UseFlags = []string{"-systemd", "static"}
		}},
		{"kernel_config_mode", func(w *os_workspace.SkiffOSWorkspace) {
			w.SystemSources.Kernel = &os_workspace.ProviderSourceSelection{
				Provider:         os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
				KernelConfigMode: os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_SOURCE_KCONFIG,
			}
		}},
		{"require_s4fs", func(w *os_workspace.SkiffOSWorkspace) {
			w.SystemSources.RequireS4Fs = false
		}},
		{"required_drivers", func(w *os_workspace.SkiffOSWorkspace) {
			w.SystemSources.RequiredDrivers = []string{"virtio_blk", "nvme"}
		}},
		{"target_arch", func(w *os_workspace.SkiffOSWorkspace) {
			w.SystemSources.TargetArch = "arm64"
		}},
	}
	for _, tc := range mutations {
		cand := baseWS.CloneVT()
		tc.edit(cand)
		got, verr := os_sources_service.ValidateWorkspaceProviderPins(ctx, tb.WorldState, cand)
		if verr != nil {
			t.Fatalf("mutation %s ValidateWorkspaceProviderPins: %v", tc.name, verr)
		}
		if got.PinsDigest == basePins.PinsDigest {
			t.Fatalf("mutation %s did not change PinsDigest (%s)", tc.name, got.PinsDigest)
		}
	}
}

// TestReviewF6StaleRevisionApplyWrapsWorkspaceStale verifies ApplyProviderSelection
// returns an error matching both ErrWorkspaceStale and ErrRevisionConflict so
// Go callers and React's stale-revision classifier agree.
func TestReviewF6StaleRevisionApplyWrapsWorkspaceStale(t *testing.T) {
	// Seed a workspace at revision 1 on an in-memory testbed.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	attachWorkspaceOps(t, ctx, tb)
	ts := time.Unix(1_800_000_000, 0).UTC()
	wsKey := "os/workspace/f6-stale"

	// Save baseline workspace and construct the service.
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, tb.Engine, "sources/skiffos/f6", elfBin)
	saveInitialReviewWorkspace(t, ctx, tb.WorldState, wsKey, "sources/skiffos/f6", skiffPin, ts)
	svc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "f6-space",
		ParentEngineID:   tb.EngineID,
		ParentEngine:     tb.Engine,
		ParentWorldState: tb.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svc.Close)

	// Attempt ApplyProviderSelection with stale revision 99 and verify wrapped errors.
	_, err = svc.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 99,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection: &os_workspace.ProviderSourceSelection{
			Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
		},
	})
	if !errors.Is(err, os_sources_service.ErrWorkspaceStale) || !errors.Is(err, os_workspace.ErrRevisionConflict) {
		t.Fatalf("stale ApplyProviderSelection: got %v, want both ErrWorkspaceStale and ErrRevisionConflict", err)
	}
	if !strings.Contains(err.Error(), "workspace revision is stale") {
		t.Fatalf("stale ApplyProviderSelection error missing canonical stale phrase: %q", err.Error())
	}
}

// TestReviewF7ImmutableReadsDirtyWorktreeAndDirectorySHA verifies:
// 1. ReadPinnedSourceFiles reads immutable UnixFS BlockRefs immune to TOCTOU object mutation.
// 2. Directory expected_sha256 pins fail closed with ErrInvalidPin.
// 3. Git Worktree commit-SHA pins pass when clean and fail closed when dirty.
func TestReviewF7ImmutableReadsDirtyWorktreeAndDirectorySHA(t *testing.T) {
	// 1. UnixFS TOCTOU immunity: overwrite mutable ObjectKey after VerifyPinnedSpaceInput.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ts := time.Unix(1_800_000_000, 0).UTC()
	v1Pin := seedUnixFSTree(t, ctx, tb.Engine, "sources/f7/mutable", map[string][]byte{"file.txt": []byte("v1-immutable")})
	verified, err := os_sources_service.VerifyPinnedSpaceInput(ctx, tb.WorldState, &os_workspace.PinnedSpaceInput{
		ObjectKey: "sources/f7/mutable",
		Pin:       v1Pin,
	})
	if err != nil {
		t.Fatalf("VerifyPinnedSpaceInput v1: %v", err)
	}
	if _, err := os_sources.StoreBytesMapToUnixFS(ctx, tb.Engine, "sources/f7/mutable", map[string][]byte{"file.txt": []byte("v2-mutated")}, ts); err != nil {
		t.Fatal(err)
	}
	files, err := os_sources_service.ReadPinnedSourceFiles(ctx, tb.WorldState, verified)
	if err != nil {
		t.Fatalf("ReadPinnedSourceFiles after mutation: %v", err)
	}
	if !bytes.Equal(files["file.txt"], []byte("v1-immutable")) {
		t.Fatalf("TOCTOU leak: got %q, want %q", string(files["file.txt"]), "v1-immutable")
	}

	// 2. Non-empty expected_sha256 targeting a directory must fail closed.
	dirPin := seedUnixFSTree(t, ctx, tb.Engine, "sources/f7/dir", map[string][]byte{"a.txt": []byte("a")})
	dirVerified, err := os_sources_service.VerifyPinnedSpaceInput(ctx, tb.WorldState, &os_workspace.PinnedSpaceInput{
		ObjectKey:      "sources/f7/dir",
		Pin:            dirPin,
		ExpectedSha256: strings.Repeat("a", 64),
	})
	if err == nil {
		_, err = os_sources_service.ReadPinnedSourceFiles(ctx, tb.WorldState, dirVerified)
	}
	if !errors.Is(err, os_sources.ErrInvalidPin) {
		t.Fatalf("directory expected_sha256: got %v, want ErrInvalidPin", err)
	}

	// 3. Space Git Worktree: clean commit pin succeeds, dirty worktree fails closed.
	commitSHA := seedGitRepoWithWorktree(t, ctx, tb, "sources/f7/repo", "sources/f7/wt", "sources/f7/workdir", ts)
	cleanWT, err := os_sources_service.VerifyPinnedSpaceInput(ctx, tb.WorldState, &os_workspace.PinnedSpaceInput{
		ObjectKey: "sources/f7/wt",
		Pin:       commitSHA,
	})
	if err != nil {
		t.Fatalf("clean Git Worktree commit pin failed: %v", err)
	}
	wtFiles, err := os_sources_service.ReadPinnedSourceFiles(ctx, tb.WorldState, cleanWT)
	if err != nil || string(wtFiles["README.md"]) != "clean-content\n" {
		t.Fatalf("clean Git Worktree readback mismatch: err=%v files=%+v", err, wtFiles)
	}
	if _, err := os_sources.StoreBytesMapToUnixFS(ctx, tb.Engine, "sources/f7/workdir", map[string][]byte{"README.md": []byte("dirty-edit\n")}, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := os_sources_service.VerifyPinnedSpaceInput(ctx, tb.WorldState, &os_workspace.PinnedSpaceInput{
		ObjectKey: "sources/f7/wt",
		Pin:       commitSHA,
	}); !errors.Is(err, os_sources_service.ErrSourcePinMismatch) {
		t.Fatalf("dirty Git Worktree commit pin: got %v, want ErrSourcePinMismatch", err)
	}
}

// seedGitRepoWithWorktree creates a Space Git Repo with one commit and checks
// it out into a linked Space Git Worktree + UnixFS workdir, returning the HEAD SHA.
func seedGitRepoWithWorktree(
	t *testing.T,
	ctx context.Context,
	tb *forge_testbed.Testbed,
	repoKey string,
	wtKey string,
	workdirKey string,
	ts time.Time,
) string {
	// Initialize a Space Git Repo and check out a linked Worktree in one World tx.
	t.Helper()
	var commitSHA string
	err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create the Git Repo object and register its GitRepoTypeID.
		repoRef, rerr := git_world.ValidateOrCreateRepo(ctx, ws.AccessWorldState, nil)
		if rerr != nil {
			return rerr
		}
		createdRepo, cerr := ws.CreateObject(ctx, repoKey, repoRef)
		world.ReleaseObjectState(createdRepo)
		if cerr != nil {
			return cerr
		}
		if terr := world_types.SetObjectType(ctx, ws, repoKey, git_world.GitRepoTypeID); terr != nil {
			return terr
		}

		// Attach a checked-out Worktree + UnixFS workdir and create the initial commit.
		wdRef := &unixfs_world.UnixfsRef{ObjectKey: workdirKey}
		if err := git_world.CreateWorldObjectWorktree(ctx, nil, ws, wtKey, repoKey, wdRef, true, nil, tb.Volume.GetPeerID(), ts); err != nil {
			return err
		}
		return git_world.AccessWorldObjectRepoWithWorktree(ctx, nil, ws, repoKey, wtKey, ts, true, tb.Volume.GetPeerID(), func(repo *git.Repository, workDir billy.Filesystem) error {
			// Write README.md to the workdir.
			f, ferr := workDir.Create("README.md")
			if ferr != nil {
				return ferr
			}
			if _, werr := f.Write([]byte("clean-content\n")); werr != nil {
				_ = f.Close()
				return werr
			}
			if cerr := f.Close(); cerr != nil {
				return cerr
			}

			// Add README.md to the Git index and commit it as HEAD.
			wt, werr := repo.Worktree()
			if werr != nil {
				return werr
			}
			if _, aerr := wt.Add("README.md"); aerr != nil {
				return aerr
			}
			h, cerr := wt.Commit("initial", &git.CommitOptions{
				Author: &object.Signature{Name: "Test", Email: "test@example.com", When: ts},
			})
			if cerr != nil {
				return cerr
			}
			if coErr := wt.Checkout(&git.CheckoutOptions{Hash: h, Force: true}); coErr != nil {
				return coErr
			}
			commitSHA = h.String()
			return nil
		})
	})
	if err != nil {
		t.Fatalf("seedGitRepoWithWorktree: %v", err)
	}
	return commitSHA
}

// TestReviewF9FailClosedNilAuthorizerPreCreateValidationAndWatcherUnblock verifies:
//  1. Nil Authorizer fails closed on both read and write RPCs.
//  2. Missing ToolRoot in StageModeSandbox fails BEFORE CreateSourceSpace (no leaked Space).
//  3. A failed StageAndAssembleHandoff releases the child Space promptly and publishes
//     a terminal failure snapshot so WatchHandoff unblocks cleanly.
func TestReviewF9FailClosedNilAuthorizerPreCreateValidationAndWatcherUnblock(t *testing.T) {
	// 1. Fail closed when Service has nil Authorizer.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	attachWorkspaceOps(t, ctx, tb)
	ts := time.Unix(1_800_000_000, 0).UTC()
	wsKey := "os/workspace/f9-test"
	devKey := "forge/device/f9-dev"

	// Seed approved Device and initial workspace, then verify nil Authorizer fails closed.
	seedApprovedBwrapDevice(t, ctx, tb.Engine, devKey, "forge/worker/f9-w", true, false)
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, tb.Engine, "sources/skiffos/f9", elfBin)
	saveInitialReviewWorkspace(t, ctx, tb.WorldState, wsKey, "sources/skiffos/f9", skiffPin, ts)
	nilAuthSvc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "f9-space",
		ParentEngineID:   tb.EngineID,
		ParentEngine:     tb.Engine,
		ParentWorldState: tb.WorldState,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(nilAuthSvc.Close)
	if _, err := nilAuthSvc.InspectWorkspaceSources(ctx, &os_sources_service.InspectWorkspaceSourcesRequest{WorkspaceKey: wsKey}); !errors.Is(err, os_sources_service.ErrAccessDenied) {
		t.Fatalf("nil authorizer InspectWorkspaceSources: got %v, want ErrAccessDenied", err)
	}
	if _, err := nilAuthSvc.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection:                 &os_workspace.ProviderSourceSelection{Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS},
	}); !errors.Is(err, os_sources_service.ErrWriteDenied) {
		t.Fatalf("nil authorizer ApplyProviderSelection: got %v, want ErrWriteDenied", err)
	}

	// 2. Missing ToolRoot in StageModeSandbox must fail BEFORE CreateSourceSpace.
	prov := &encryptedSubSpaceProvisioner{t: t, initialConf: buildEncryptedTransformConf(t, 0x55)}
	noToolRootSvc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "f9-space",
		ParentEngineID:   tb.EngineID,
		ParentEngine:     tb.Engine,
		ParentWorldState: tb.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		StageMode:        os_sources.StageModeSandbox,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(noToolRootSvc.Close)
	if _, err := noToolRootSvc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		DeviceKey:                 devKey,
	}); !errors.Is(err, os_sources_service.ErrToolRootRequired) {
		t.Fatalf("missing ToolRoot StageAndAssembleHandoff: got %v, want ErrToolRootRequired", err)
	}
	if created, _ := prov.counts(); created != 0 {
		t.Fatalf("CreateSourceSpace must not run before ToolRoot check: created=%d", created)
	}

	// 3. Failed staging (Arch kernel missing s4fs) promptly releases child Space and unblocks WatchHandoff.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	noS4Pin := seedArchKernelSnapshot(t, ctx, tb.Engine, "sources/arch/f9-no-s4fs", priv, elfBin, false)
	keyPin := seedUnixFSTree(t, ctx, tb.Engine, "sources/arch/f9-key", map[string][]byte{"ed25519.pub": pub})
	failSvc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "f9-space",
		ParentEngineID:   tb.EngineID,
		ParentEngine:     tb.Engine,
		ParentWorldState: tb.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
		NewHandoffID:     func() string { return "f9-fail-handoff" },
	})
	t.Cleanup(failSvc.Close)

	// Switch kernel to Arch without s4fs and trigger StageAndAssembleHandoff.
	if _, err := failSvc.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_KERNEL,
		Selection: &os_workspace.ProviderSourceSelection{
			Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
			SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "sources/arch/f9-no-s4fs", Pin: noS4Pin},
			KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "sources/arch/f9-key", Pin: keyPin},
			RequestedPackages: []string{"linux-s4fs"},
		},
	}); err != nil {
		t.Fatalf("ApplyProviderSelection no-s4fs: %v", err)
	}
	if _, err := failSvc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 2,
		DeviceKey:                 devKey,
	}); !errors.Is(err, os_sources.ErrMissingS4FS) {
		t.Fatalf("no-s4fs StageAndAssembleHandoff: got %v, want ErrMissingS4FS", err)
	}
	created, released := prov.counts()
	if created != 1 || released != 1 {
		t.Fatalf("failed staging must release child Space promptly before Close: created=%d released=%d", created, released)
	}

	// WatchHandoff must immediately return the published terminal failure snapshot.
	client := dialOSSourcesTestClient(t, failSvc)
	watchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	strm, err := client.WatchHandoff(watchCtx, &os_sources_service.WatchHandoffRequest{HandoffId: "f9-fail-handoff"})
	if err != nil {
		t.Fatalf("WatchHandoff on failed handoff: %v", err)
	}
	gotSnap, err := strm.Recv()
	if err != nil || gotSnap.GetPhase() != os_sources_service.HandoffPhase_HANDOFF_PHASE_INCOMPATIBLE {
		t.Fatalf("expected terminal HANDOFF_PHASE_INCOMPATIBLE snapshot, got snap=%+v err=%v", gotSnap, err)
	}
}

// TestReviewB3DisposalReconnectPromoteParentIDGuardAndBoundedHandoffs verifies:
//  1. StageAndAssembleHandoff immediately disposes the live child Space/worker on
//     HANDOFF_PHASE_ASSEMBLED (before PromoteHandoff and before Service.Close).
//  2. PromoteHandoff falls back to read-only OpenSourceSpace when the cached
//     handoff's childSpace has been released, and releases the read-only mount.
//  3. Explicit mismatched child_space_id fails closed even when cached in memory.
//  4. SpacewaveSubSpaceProvisioner.OpenSourceSpace rejects parent blockStoreID
//     and parent resourceID with ErrAccessDenied, and openReconnectedRecord
//     rejects child_space_id == parentSpaceID.
//  5. Service bounds retained terminal handoffs to 64 while keeping evicted
//     handoffs accessible via child_space_id reconnect.
func TestReviewB3DisposalReconnectPromoteParentIDGuardAndBoundedHandoffs(t *testing.T) {
	// 1. Seed parent Space World, approved bwrap Device, and pinned Debian + SkiffOS inputs.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	attachWorkspaceOps(t, ctx, tb)
	ts := time.Unix(1_800_000_000, 0).UTC()
	parentSpaceID := "b3-parent-space-01"
	wsKey := "os/workspace/b3-test"
	devKey := "forge/device/b3-dev"

	// Seed workspace and switch base_root to Debian with pinned Ed25519 keyring.
	seedApprovedBwrapDevice(t, ctx, tb.Engine, devKey, "forge/worker/b3-w", true, false)
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, tb.Engine, "sources/skiffos/b3", elfBin)
	debPin := seedDebianBaseRootSnapshot(t, ctx, tb.Engine, "sources/debian/b3", priv, elfBin)
	keyPin := seedUnixFSTree(t, ctx, tb.Engine, "sources/debian/b3-key", map[string][]byte{"ed25519.pub": pub})
	saveInitialReviewWorkspace(t, ctx, tb.WorldState, wsKey, "sources/skiffos/b3", skiffPin, ts)

	// Boot Service with counting fakeSubSpaceProvisioner and deterministic handoff IDs.
	prov := &fakeSubSpaceProvisioner{}
	t.Cleanup(prov.Close)
	var seq int
	svc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    parentSpaceID,
		ParentEngineID:   tb.EngineID,
		ParentEngine:     tb.Engine,
		ParentWorldState: tb.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
		NewHandoffID: func() string {
			seq++
			return "b3-handoff-" + strconv.Itoa(seq)
		},
	})
	t.Cleanup(svc.Close)
	if _, err := svc.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection: &os_workspace.ProviderSourceSelection{
			Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
			SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/b3", Pin: debPin},
			KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "sources/debian/b3-key", Pin: keyPin},
			Suite:             "bookworm",
			Component:         "main",
			RequestedPackages: []string{"busybox-deb"},
		},
	}); err != nil {
		t.Fatalf("ApplyProviderSelection: %v", err)
	}

	// Stage handoff #1 and verify immediate child Space/worker disposal on ASSEMBLED.
	stageResp, err := svc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 2,
		DeviceKey:                 devKey,
		PromoteTargets:            []string{"os/artifacts/b3-base"},
	})
	if err != nil {
		t.Fatalf("StageAndAssembleHandoff: %v", err)
	}
	firstSnap := stageResp.GetSnapshot()
	created, released, opened, openReleased := prov.counts()
	if created != 1 || released != 1 || opened != 0 || openReleased != 0 {
		t.Fatalf("expected immediate disposal on ASSEMBLED: created=%d released=%d opened=%d openReleased=%d", created, released, opened, openReleased)
	}

	// 2. Promote handoff #1 (in memory with released childSpace) and verify read-only fallback + release.
	if _, err := svc.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId: firstSnap.GetHandoffId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/b3-base"},
		},
	}); err != nil {
		t.Fatalf("PromoteHandoff via read-only fallback: %v", err)
	}
	_, _, opened, openReleased = prov.counts()
	if opened != 1 || openReleased != 1 {
		t.Fatalf("expected one read-only mount opened and released on PromoteHandoff: opened=%d openReleased=%d", opened, openReleased)
	}
	assertPromotedTreeHasFileAndSymlink(t, ctx, tb.WorldState, "os/artifacts/b3-base", "usr/bin/deb-tool", "bin/sh")

	// 3. Explicit mismatched child_space_id must fail closed on Inspect, Watch, and Promote while cached.
	if _, err := svc.InspectHandoff(ctx, &os_sources_service.InspectHandoffRequest{
		HandoffId:    firstSnap.GetHandoffId(),
		ChildSpaceId: "wrong-child-space",
	}); !errors.Is(err, os_sources_service.ErrAccessDenied) {
		t.Fatalf("InspectHandoff mismatched child_space_id: got %v, want ErrAccessDenied", err)
	}
	if _, err := svc.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId:    firstSnap.GetHandoffId(),
		ChildSpaceId: "wrong-child-space",
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/b3-base"},
		},
	}); !errors.Is(err, os_sources_service.ErrAccessDenied) {
		t.Fatalf("PromoteHandoff mismatched child_space_id: got %v, want ErrAccessDenied", err)
	}
	client := dialOSSourcesTestClient(t, svc)
	watchStrm, err := client.WatchHandoff(ctx, &os_sources_service.WatchHandoffRequest{
		HandoffId:    firstSnap.GetHandoffId(),
		ChildSpaceId: "wrong-child-space",
	})
	if err == nil {
		if _, rerr := watchStrm.Recv(); rerr == nil || !strings.Contains(rerr.Error(), os_sources_service.ErrAccessDenied.Error()) {
			t.Fatalf("WatchHandoff mismatched child_space_id: got %v, want ErrAccessDenied", rerr)
		}
	}

	// 4. Reject parent Space IDs in both SpacewaveSubSpaceProvisioner.OpenSourceSpace and openReconnectedRecord.
	parentRef := sobject.NewSharedObjectRef("local", "acc-b3", parentSpaceID, parentSpaceID)
	realProv := os_sources_service.NewSpacewaveSubSpaceProvisioner(
		logrus.NewEntry(logrus.New()),
		tb.Bus,
		space.SpaceEngineId(parentRef),
		nil,
		nil,
	)
	guardCtx, cancelGuard := context.WithTimeout(ctx, 2*time.Second)
	defer cancelGuard()
	if _, _, err := realProv.OpenSourceSpace(guardCtx, parentSpaceID); !errors.Is(err, os_sources_service.ErrAccessDenied) {
		t.Fatalf("OpenSourceSpace parent Space ID: got %v, want ErrAccessDenied", err)
	}
	if _, err := svc.InspectHandoff(guardCtx, &os_sources_service.InspectHandoffRequest{
		HandoffId:    "unknown-handoff",
		ChildSpaceId: parentSpaceID,
	}); !errors.Is(err, os_sources_service.ErrAccessDenied) {
		t.Fatalf("openReconnectedRecord parent Space ID: got %v, want ErrAccessDenied", err)
	}

	// 5. Run 65 additional handoffs (66 total) and verify s.handoffs evicts handoff #1 while reconnect still works.
	var lastSnap *os_sources_service.HandoffSnapshot
	for range 65 {
		resp, serr := svc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
			WorkspaceKey:              wsKey,
			ExpectedWorkspaceRevision: 2,
			DeviceKey:                 devKey,
			PromoteTargets:            []string{"os/artifacts/b3-base"},
		})
		if serr != nil {
			t.Fatalf("StageAndAssembleHandoff loop #%d: %v", seq, serr)
		}
		lastSnap = resp.GetSnapshot()
	}
	created, released, _, _ = prov.counts()
	if created != 66 || released != 66 {
		t.Fatalf("all 66 handoffs must dispose child Spaces immediately: created=%d released=%d", created, released)
	}
	if _, err := svc.InspectHandoff(ctx, &os_sources_service.InspectHandoffRequest{
		HandoffId: firstSnap.GetHandoffId(),
	}); !errors.Is(err, os_sources_service.ErrHandoffNotFound) {
		t.Fatalf("expected evicted handoff #1 to require child_space_id reconnect, got %v", err)
	}
	if reconnected, err := svc.InspectHandoff(ctx, &os_sources_service.InspectHandoffRequest{
		HandoffId:    firstSnap.GetHandoffId(),
		ChildSpaceId: firstSnap.GetChildSpaceId(),
	}); err != nil || reconnected.GetSnapshot().GetManifestDigest() != firstSnap.GetManifestDigest() {
		t.Fatalf("expected evicted handoff #1 to reconnect via child_space_id: snap=%+v err=%v", reconnected, err)
	}
	if recent, err := svc.InspectHandoff(ctx, &os_sources_service.InspectHandoffRequest{
		HandoffId: lastSnap.GetHandoffId(),
	}); err != nil || recent.GetSnapshot().GetHandoffId() != lastSnap.GetHandoffId() {
		t.Fatalf("expected most recent handoff #66 retained in memory: snap=%+v err=%v", recent, err)
	}
}

// b5TestSpaceBody adapts a forge_testbed World engine into a SpaceSharedObjectBody
// for SpaceServiceRegistrar lifecycle teardown tests.
type b5TestSpaceBody struct {
	space.SpaceSharedObjectBody
	spaceID  string
	engineID string
	engine   world.Engine
}

// GetSharedObject returns nil because authorization in this fixture relies on sessionPeerID.
func (b *b5TestSpaceBody) GetSharedObject() sobject.SharedObject { return nil }

// GetSharedObjectRef returns a SharedObjectRef carrying b.spaceID.
func (b *b5TestSpaceBody) GetSharedObjectRef() *sobject.SharedObjectRef {
	return &sobject.SharedObjectRef{
		BlockStoreId:        "b5-block-store",
		ProviderResourceRef: &provider.ProviderResourceRef{Id: b.spaceID},
	}
}

// GetWorldEngine returns the fixture World engine.
func (b *b5TestSpaceBody) GetWorldEngine() world.Engine { return b.engine }

// GetWorldEngineID returns the fixture World engine ID.
func (b *b5TestSpaceBody) GetWorldEngineID() string { return b.engineID }

// TestB5SpaceResourceCloseReleasesMountedSourcesHandoff proves B5 for
// OSSourcesService: registering via NewSpaceServiceRegistrar wires svc.Close
// onto SpaceResource.OnClose so closing the SpaceResource releases any mounted
// child handoff Space.
func TestB5SpaceResourceCloseReleasesMountedSourcesHandoff(t *testing.T) {
	// Boot a parent Space World with a valid pinned SkiffOS workspace and approved Device.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	attachWorkspaceOps(t, ctx, tb)

	// Seed the approved Device, SkiffOS board snapshot, and initial workspace.
	ts := time.Unix(1_800_000_200, 0).UTC()
	wsKey := "os/workspace/b5-sources"
	devKey := "forge/device/b5-dev"
	seedApprovedBwrapDeviceWithPeer(t, ctx, tb.Engine, devKey, "forge/worker/b5-w", tb.Volume.GetPeerID().String(), true, false)
	elfBin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, tb.Engine, "sources/skiffos/b5", elfBin)
	saveInitialReviewWorkspace(t, ctx, tb.WorldState, wsKey, "sources/skiffos/b5", skiffPin, ts)

	// Register OSSourcesService through NewSpaceServiceRegistrar with a counting provisioner.
	prov := &encryptedSubSpaceProvisioner{t: t, initialConf: buildEncryptedTransformConf(t, 0x66)}
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_sources_service.NewSpaceServiceRegistrar(os_sources_service.SpaceRegistrarConfig{
			StageMode: os_sources.StageModeFixtureOnly,
			Now:       func() time.Time { return ts },
			ProvisionerFactory: func(_ *resource_space.SpaceResource) os_sources_service.SubSpaceProvisioner {
				return prov
			},
		}),
	)
	t.Cleanup(unreg)
	body := &b5TestSpaceBody{
		spaceID:  "b5-sources-space",
		engineID: tb.EngineID,
		engine:   tb.Engine,
	}
	res := resource_space.NewSpaceResourceWithSessionPeerID(
		tb.Logger,
		tb.Bus,
		body,
		tb.Volume.GetPeerID().String(),
	)
	t.Cleanup(res.Close)
	client := os_sources_service.NewSRPCOSSourcesServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))))

	// Stage and assemble a handoff to exercise terminal release before the Space closes.
	if _, err := client.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		DeviceKey:                 devKey,
	}); err != nil {
		t.Fatalf("StageAndAssembleHandoff: %v", err)
	}
	if created, _ := prov.counts(); created != 1 {
		t.Fatalf("expected 1 created child Space, got %d", created)
	}

	// Closing the SpaceResource must not release an already disposed child twice.
	res.Close()
	res.Close()
	if _, released := prov.counts(); released != 1 {
		t.Fatalf("after SpaceResource.Close: released=%d, want 1", released)
	}
}
