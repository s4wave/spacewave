package provider_transfer_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	storage_inmem "github.com/s4wave/spacewave/bldr/storage/inmem"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	spacewave_api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	provider_transfer "github.com/s4wave/spacewave/core/provider/transfer"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_engine "github.com/s4wave/spacewave/core/space/world/engine"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/object"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// orderTestSource lists list and replays an empty World. A cloud source
// does not leave its shared Spaces to their other members.
type orderTestSource struct {
	list  *sobject.SharedObjectList
	cloud bool
}

func (s *orderTestSource) GetSharedObjectList(context.Context) (*sobject.SharedObjectList, error) {
	return s.list, nil
}

func (s *orderTestSource) ReplaySharedObject(context.Context, *logrus.Entry, *sobject.SharedObjectRef) (*space_world.InnerState, func(), error) {
	return &space_world.InnerState{}, func() {}, nil
}

func (s *orderTestSource) GetBlockStore(context.Context, *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	return nil, func() {}, nil
}

func (s *orderTestSource) GetOrigin() *provider_transfer.TransferOrigin {
	return &provider_transfer.TransferOrigin{SourceProviderId: "order", SourceAccountId: "source"}
}

func (s *orderTestSource) LeavesSharedObjects() bool {
	return !s.cloud
}

// orderTestTarget records its calls and reads holds under every id. A write
// to an id in writeErr returns that error.
type orderTestTarget struct {
	calls    []string
	holds    provider_transfer.TargetHolds
	writeErr map[string]error
}

func (t *orderTestTarget) GetBlockStore(context.Context, *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	return nil, func() {}, nil
}

func (t *orderTestTarget) WaitSharedOperation(context.Context, string, *sobject.SOOperationPosition) (bool, error) {
	return false, nil
}

func (t *orderTestTarget) ReadSharedObject(context.Context, *logrus.Entry, string, *provider_transfer.TransferOrigin) (*provider_transfer.TargetSpace, error) {
	return &provider_transfer.TargetSpace{Holds: t.holds}, nil
}

func (t *orderTestTarget) AddSharedObject(_ context.Context, ref *sobject.SharedObjectRef, _ *sobject.SharedObjectMeta, _ *provider_transfer.TransferOrigin) (*provider_transfer.TargetSpace, error) {
	t.calls = append(t.calls, "add:"+ref.GetProviderResourceRef().GetId())
	return &provider_transfer.TargetSpace{Holds: provider_transfer.TargetHoldsArriving}, nil
}

func (t *orderTestTarget) WriteSharedObjectState(_ context.Context, _ *logrus.Entry, sharedObjectID string, _ crypto.PrivKey, _ []byte, _ *provider_transfer.TransferOrigin, _ *provider_transfer.TargetSpace) error {
	t.calls = append(t.calls, "write:"+sharedObjectID)
	return t.writeErr[sharedObjectID]
}

func TestTransferWatchStatePairsSnapshotAndWaitChannel(t *testing.T) {
	// Start an idle transfer.
	xfer := provider_transfer.NewTransfer(
		nil,
		provider_transfer.TransferMode_TransferMode_MERGE,
		nil,
		nil,
		nil,
		1,
		2,
		nil,
	)

	// Failing it closes the watch channel.
	state, ch := xfer.WatchState()
	if state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_IDLE {
		t.Fatalf("initial phase = %s, want IDLE", state.GetPhase())
	}
	if err := xfer.Fail(errors.New("stop")); err == nil {
		t.Fatal("expected failure error")
	}
	select {
	case <-ch:
	default:
		t.Fatal("watch channel did not close after state change")
	}

	// A new watch reports the failure.
	state, _ = xfer.WatchState()
	if state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_FAILED {
		t.Fatalf("final phase = %s, want FAILED", state.GetPhase())
	}
	if state.GetErrorMessage() != "stop" {
		t.Fatalf("error message = %q, want stop", state.GetErrorMessage())
	}
}

// setupLocalProvider starts a local provider on the testbed.
// Returns the provider and release functions.
func setupLocalProvider(ctx context.Context, t *testing.T, tb *testbed.Testbed, providerID string) (*provider_local.Provider, func()) {
	// Mark test helper failures at the caller.
	t.Helper()

	// Register the local provider factory and peer.
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	peerID := tb.Volume.GetPeerID()

	// Start the local provider controller with its configuration.
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: providerID,
		PeerId:     peerID.String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Resolve the running local provider.
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, providerID, false, nil)
	if err != nil {
		provCtrlRef.Release()
		t.Fatal(err)
	}

	// Retain the provider and controller release functions.
	localProv := prov.(*provider_local.Provider)
	release := func() {
		provRef.Release()
		provCtrlRef.Release()
	}
	return localProv, release
}

// createAccount creates a new account on the local provider.
// Returns the account, account ID, and release function.
func createAccount(ctx context.Context, t *testing.T, prov *provider_local.Provider) (*provider_local.ProviderAccount, string, func()) {
	// Mark test helper failures at the caller.
	t.Helper()

	// Create a local account and session.
	sessRef, err := prov.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}

	// Resolve the account and retain its release function.
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	accIface, accRel, err := prov.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Return the typed local account and its release function.
	acc := accIface.(*provider_local.ProviderAccount)
	return acc, accountID, accRel
}

// createTestSpace creates a shared object on the account for testing.
func createTestSpace(ctx context.Context, t *testing.T, acc *provider_local.ProviderAccount, soID string) *sobject.SharedObjectRef {
	// Mark test helper failures at the caller and create the shared object.
	t.Helper()
	meta := &sobject.SharedObjectMeta{BodyType: "space"}
	ref, err := acc.CreateSharedObject(ctx, soID, meta, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestLocalTransferSourceReadsSoList verifies that the local transfer source
// can read the shared object list from a provider account.
func TestLocalTransferSourceReadsSoList(t *testing.T) {
	// Start a testbed with a local provider.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()

	// Create an account on it.
	acc, _, accRel := createAccount(ctx, t, prov)
	defer accRel()

	// Create two shared objects.
	createTestSpace(ctx, t, acc, "space-a")
	createTestSpace(ctx, t, acc, "space-b")

	// Build the transfer source and read the SO list.
	src := provider_transfer.NewLocalTransferSource(acc, tb.Bus)
	soList, err := src.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Expect 3 SOs: one account-private settings SO plus the two spaces.
	// The settings SO remains in the raw list but transfer filters exclude it
	// by policy metadata rather than identifier matching.
	if len(soList.GetSharedObjects()) != 3 {
		t.Fatalf("expected 3 shared objects, got %d", len(soList.GetSharedObjects()))
	}

	// Verify the SO IDs are present.
	ids := make(map[string]bool)
	for _, entry := range soList.GetSharedObjects() {
		ids[entry.GetRef().GetProviderResourceRef().GetId()] = true
	}
	if !ids["space-a"] || !ids["space-b"] {
		t.Fatalf("expected space-a and space-b in list, got %v", ids)
	}
}

func TestTransferAddsTargetSharedObjectBeforeWritingState(t *testing.T) {
	// Transfer one Space to a target that records its calls.
	ctx := context.Background()
	ref := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                "space-a",
			ProviderId:        "spacewave",
			ProviderAccountId: "target-account",
		},
		BlockStoreId: "space-a",
	}
	src := &orderTestSource{
		list: &sobject.SharedObjectList{
			SharedObjects: []*sobject.SharedObjectListEntry{{
				Ref:  ref,
				Meta: &sobject.SharedObjectMeta{BodyType: "space"},
			}},
		},
	}
	tgt := &orderTestTarget{}
	xfer := provider_transfer.NewTransfer(
		logrus.NewEntry(logrus.StandardLogger()),
		provider_transfer.TransferMode_TransferMode_MERGE,
		src,
		tgt,
		nil,
		1,
		2,
		nil,
	)
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// The target adds the Space before writing its state.
	got := strings.Join(tgt.calls, ",")
	want := "add:space-a,write:space-a"
	if got != want {
		t.Fatalf("expected call order %q, got %q", want, got)
	}
}

// TestTransferContinuesPastClosedKeys checks that a Space whose write the
// target's session cannot open the keys for is left not moved with its own
// reason, and that the run goes on to move the next Space.
func TestTransferContinuesPastClosedKeys(t *testing.T) {
	// Transfer two Spaces to a target whose session cannot open space-a.
	ctx := context.Background()
	src := &orderTestSource{list: &sobject.SharedObjectList{}}
	for _, id := range []string{"space-a", "space-b"} {
		src.list.SharedObjects = append(src.list.SharedObjects, &sobject.SharedObjectListEntry{
			Ref: &sobject.SharedObjectRef{
				ProviderResourceRef: &provider.ProviderResourceRef{Id: id, ProviderId: "spacewave", ProviderAccountId: "target-account"},
				BlockStoreId:        id,
			},
			Meta: &sobject.SharedObjectMeta{BodyType: "space"},
		})
	}
	tgt := &orderTestTarget{writeErr: map[string]error{
		"space-a": fmt.Errorf("re-sync: %w", provider_transfer.ErrTargetKeysClosed),
	}}
	xfer := provider_transfer.NewTransfer(logrus.NewEntry(logrus.StandardLogger()), provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, nil, 1, 2, nil)
	if err := xfer.Execute(ctx); err != nil {
		t.Fatalf("Execute: %v; want the run to finish", err)
	}

	// space-a is not moved with its reason, and space-b is moved.
	state := xfer.GetState()
	spaces := state.GetSpaces()
	if state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED ||
		spaces[0].GetPhase() != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED ||
		!strings.Contains(spaces[0].GetNotMovedReason(), "cannot open the Space's keys") ||
		spaces[1].GetPhase() != provider_transfer.TransferPhase_TransferPhase_COMPLETE {
		t.Fatalf("run %s, spaces %v; want space-a not moved for its keys, space-b moved", state.GetPhase(), spaces)
	}
	if got := strings.Join(tgt.calls, ","); got != "add:space-a,write:space-a,add:space-b,write:space-b" {
		t.Fatalf("calls %q, want both Spaces written once", got)
	}
}

// storeTestSource replays a World whose root is ref, served from store.
type storeTestSource struct {
	orderTestSource
	store block.StoreOps
	ref   *block.BlockRef
}

func (s *storeTestSource) GetBlockStore(context.Context, *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	return s.store, func() {}, nil
}

func (s *storeTestSource) ReplaySharedObject(context.Context, *logrus.Entry, *sobject.SharedObjectRef) (*space_world.InnerState, func(), error) {
	return &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: s.ref}}}, func() {}, nil
}

// storeTestTarget writes blocks to store.
type storeTestTarget struct {
	orderTestTarget
	store block.StoreOps
}

func (t *storeTestTarget) GetBlockStore(context.Context, *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	return t.store, func() {}, nil
}

// TestTransferSharedSpaces checks each row of the shared Space table: a
// shared Space counts as moved only when the target already lists it as
// shared and the source leaves it to its other members, and the transfer
// never adds or writes one.
func TestTransferSharedSpaces(t *testing.T) {
	ref := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{Id: "space-a", ProviderId: "local", ProviderAccountId: "source-account"},
		BlockStoreId:        "space-a",
	}
	for _, tc := range []struct {
		name  string
		cloud bool
		holds provider_transfer.TargetHolds
		want  provider_transfer.TransferPhase
	}{
		{"target not a member", false, provider_transfer.TargetHoldsNothing, provider_transfer.TransferPhase_TransferPhase_NOT_MOVED},
		{"target a member, local source", false, provider_transfer.TargetHoldsShared, provider_transfer.TransferPhase_TransferPhase_COMPLETE},
		{"target a member, cloud source", true, provider_transfer.TargetHoldsShared, provider_transfer.TransferPhase_TransferPhase_NOT_MOVED},
		{"target holds its own Space", false, provider_transfer.TargetHoldsOther, provider_transfer.TransferPhase_TransferPhase_NOT_MOVED},
		{"target holds a moved Space", false, provider_transfer.TargetHoldsWritten, provider_transfer.TransferPhase_TransferPhase_NOT_MOVED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &orderTestSource{
				list: &sobject.SharedObjectList{SharedObjects: []*sobject.SharedObjectListEntry{{
					Ref:    ref,
					Meta:   &sobject.SharedObjectMeta{BodyType: "space"},
					Source: "shared",
				}}},
				cloud: tc.cloud,
			}
			tgt := &orderTestTarget{holds: tc.holds}
			xfer := provider_transfer.NewTransfer(logrus.NewEntry(logrus.StandardLogger()), provider_transfer.TransferMode_TransferMode_MIRROR, src, tgt, nil, 1, 2, nil)
			if err := xfer.Execute(t.Context()); err != nil {
				t.Fatal(err)
			}
			state := xfer.GetState()
			if state.GetPhase() != tc.want {
				t.Fatalf("phase = %s, want %s", state.GetPhase(), tc.want)
			}
			space := state.GetSpaces()[0]
			if space.GetPhase() != tc.want || (tc.want == provider_transfer.TransferPhase_TransferPhase_NOT_MOVED) != (space.GetNotMovedReason() != "") {
				t.Fatalf("space = %s %q, want %s with a reason only when not moved", space.GetPhase(), space.GetNotMovedReason(), tc.want)
			}
			if len(tgt.calls) != 0 {
				t.Fatalf("target calls %v, want none for a shared Space", tgt.calls)
			}
		})
	}
}

// TestTransferRejectsUnknownRefs checks that a block the source holds without
// its refs fails the transfer naming the block, instead of reaching the target
// as a leaf.
func TestTransferRejectsUnknownRefs(t *testing.T) {
	// Serve a block from a store that retains only its bytes.
	ctx := context.Background()
	newStore := func() block.StoreOps {
		return block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
	}
	source := newStore()
	ref, _, err := source.PutBlock(ctx, []byte("untracked"), nil)
	if err != nil {
		t.Fatal(err)
	}
	soRef := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{Id: "space-a", ProviderId: "spacewave"},
		BlockStoreId:        "space-a",
	}
	src := &storeTestSource{
		orderTestSource: orderTestSource{list: &sobject.SharedObjectList{
			SharedObjects: []*sobject.SharedObjectListEntry{{Ref: soRef, Meta: &sobject.SharedObjectMeta{BodyType: "space"}}},
		}},
		store: source,
		ref:   ref,
	}
	target := newStore()
	tgt := &storeTestTarget{store: target}

	// The transfer fails before writing the block.
	xfer := provider_transfer.NewTransfer(
		logrus.NewEntry(logrus.StandardLogger()),
		provider_transfer.TransferMode_TransferMode_MERGE,
		src,
		tgt,
		nil,
		1,
		2,
		nil,
	)
	err = xfer.Execute(ctx)
	if !errors.Is(err, block.ErrRefsUnknown) || !strings.Contains(err.Error(), ref.MarshalString()) {
		t.Fatalf("transfer = %v, want ErrRefsUnknown naming %s", err, ref.MarshalString())
	}
	found, err := target.GetBlockExists(ctx, ref)
	if err != nil || found {
		t.Fatalf("target = %v/%v, want absent", found, err)
	}
}

// TestLocalMergeBlockCopy verifies that the transfer copies blocks from the
// source account's block store to the target account's block store.
func TestLocalMergeBlockCopy(t *testing.T) {
	// Start a testbed with a local provider.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()

	// Create source and target accounts.
	srcAcc, srcAccountID, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()

	// Create an SO on the source.
	soRef := createTestSpace(ctx, t, srcAcc, "test-space")

	// Mount the source block store and write test blocks.
	srcBlockStoreRef := provider_local.NewBlockStoreRef(providerID, srcAccountID, soRef.GetBlockStoreId())
	srcBS, srcBSRel, err := srcAcc.MountBlockStore(ctx, srcBlockStoreRef, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Write three test blocks, each held by a root of the store, and replay a
	// World whose head is the first and which retains the other two.
	testData := [][]byte{
		[]byte("block-data-one"),
		[]byte("block-data-two"),
		[]byte("block-data-three"),
	}
	var blockRefs []string
	var entries []*block.PutBatchEntry
	var roots []block.NamedRoot
	world := &space_world.InnerState{}
	for i, data := range testData {
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			srcBSRel()
			t.Fatal(err)
		}
		entries = append(entries, &block.PutBatchEntry{Ref: ref, Data: data, RefsKnown: true})
		roots = append(roots, block.NamedRoot{Name: fmt.Sprintf("test/%d", i), Ref: ref})
		blockRefs = append(blockRefs, ref.MarshalString())
		if i == 0 {
			world.HeadRefPresence = &space_world.InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: ref}}
		} else {
			world.RetainedRoots = append(world.RetainedRoots, &space_world.RetainedRoot{Name: fmt.Sprintf("test/%d", i), RootRef: ref})
		}
	}
	if err := srcBS.SetRoots(ctx, entries, roots); err != nil {
		srcBSRel()
		t.Fatal(err)
	}
	srcBSRel()

	// Build source and target.
	le := logrus.NewEntry(logrus.StandardLogger())
	src := &worldTestSource{LocalTransferSource: provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus), world: world}
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)

	// Run the transfer.
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, nil)
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify the transfer completed.
	state := xfer.GetState()
	if state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_COMPLETE {
		t.Fatalf("expected COMPLETE phase, got %v", state.GetPhase())
	}
	if len(state.GetSpaces()) != 1 {
		t.Fatalf("expected 1 space, got %d", len(state.GetSpaces()))
	}
	if state.GetSpaces()[0].GetBlocksCopied() != uint64(len(testData)) {
		t.Fatalf("expected %d blocks copied, got %d", len(testData), state.GetSpaces()[0].GetBlocksCopied())
	}

	// Verify blocks exist on the target by reading them.
	tgtBlockStoreRef := provider_local.NewBlockStoreRef(providerID, tgtAccountID, soRef.GetBlockStoreId())
	tgtBS, tgtBSRel, err := tgtAcc.MountBlockStore(ctx, tgtBlockStoreRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tgtBSRel()

	// Each block reads back from the target with its data.
	for i, data := range testData {
		// Re-put the same data to get the same ref and check it exists.
		exists, err := tgtBS.GetBlockExists(ctx, mustParseBlockRef(t, blockRefs[i]))
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("block %d not found on target", i)
		}
		readData, found, err := tgtBS.GetBlock(ctx, mustParseBlockRef(t, blockRefs[i]))
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatalf("block %d not found on target (GetBlock)", i)
		}
		if string(readData) != string(data) {
			t.Fatalf("block %d data mismatch: got %q, want %q", i, readData, data)
		}
	}
}

// TestLocalMergeSoList verifies that after a merge transfer, the target SO list
// contains both the original target SOs and the merged source SOs.
func TestLocalMergeSoList(t *testing.T) {
	// Start a testbed with a local provider.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()

	// Create source and target accounts.
	srcAcc, _, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()

	// Create SOs on source.
	createTestSpace(ctx, t, srcAcc, "src-space-1")
	createTestSpace(ctx, t, srcAcc, "src-space-2")

	// Create an existing SO on target.
	createTestSpace(ctx, t, tgtAcc, "tgt-existing")

	// Run the transfer.
	le := logrus.NewEntry(logrus.StandardLogger())
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, nil)
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// Read target SO list.
	tgtSrc := provider_transfer.NewLocalTransferSource(tgtAcc, tb.Bus)
	tgtList, err := tgtSrc.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Expect 4 SOs: account-settings + tgt-existing + src-space-1 +
	// src-space-2.
	entries := tgtList.GetSharedObjects()
	if len(entries) != 4 {
		t.Fatalf("expected 4 SOs on target, got %d", len(entries))
	}

	// Both the merged and the existing Spaces are present.
	ids := make(map[string]bool)
	for _, entry := range entries {
		ids[entry.GetRef().GetProviderResourceRef().GetId()] = true
	}
	for _, expected := range []string{"tgt-existing", "src-space-1", "src-space-2"} {
		if !ids[expected] {
			t.Fatalf("expected %q in target SO list, got %v", expected, ids)
		}
	}
}

// TestLocalMergeLeavesSpaceCreatedOnTarget checks that a Merge into a target
// that created a Space under the same id moves the other Spaces, leaves that
// one not moved with a reason, keeps the target's Space, and deletes nothing
// from the source.
func TestLocalMergeLeavesSpaceCreatedOnTarget(t *testing.T) {
	// Start a source with three Spaces and a target that created one of them.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()
	srcAcc, srcAccountID, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()
	for _, id := range []string{"space-a", "space-b", "space-c"} {
		createTestSpace(ctx, t, srcAcc, id)
	}
	createTestSpace(ctx, t, tgtAcc, "space-a")
	tgtStore, tgtStoreRel, err := buildTestObjectStore(ctx, tb, tgtAcc, providerID, tgtAccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer tgtStoreRel()
	created := targetSpaceState(ctx, t, tgtStore, "space-a", nil)

	// Merge with a checkpoint on the source.
	srcObjStore, srcObjRel, err := buildTestObjectStore(ctx, tb, srcAcc, providerID, srcAccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer srcObjRel()
	cpStore := provider_transfer.NewObjectStoreCheckpoint(srcObjStore)
	le := logrus.NewEntry(logrus.StandardLogger())
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{Checkpoint: cpStore, Cleanup: src})
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// The run finished with space-a not moved and the others moved, and left
	// nothing to resume.
	state := xfer.GetState()
	if state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED {
		t.Fatalf("phase = %s, want NOT_MOVED", state.GetPhase())
	}
	for _, space := range state.GetSpaces() {
		want := provider_transfer.TransferPhase_TransferPhase_COMPLETE
		if space.GetSharedObjectId() == "space-a" {
			want = provider_transfer.TransferPhase_TransferPhase_NOT_MOVED
			if space.GetNotMovedReason() == "" {
				t.Fatal("space-a not moved without a reason")
			}
		}
		if space.GetPhase() != want {
			t.Fatalf("%s phase = %s, want %s", space.GetSharedObjectId(), space.GetPhase(), want)
		}
	}
	if loaded, err := cpStore.LoadCheckpoint(ctx); err != nil || loaded != nil {
		t.Fatalf("checkpoint after the run = %v, %v; want none", loaded, err)
	}

	// The target keeps its own space-a, and the source keeps every Space.
	if got := targetSpaceState(ctx, t, tgtStore, "space-a", nil); !bytes.Equal(got, created) {
		t.Fatal("the Merge replaced the Space the target created")
	}
	srcList, err := src.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool)
	for _, entry := range srcList.GetSharedObjects() {
		ids[entry.GetRef().GetProviderResourceRef().GetId()] = true
	}
	for _, id := range []string{"space-a", "space-b", "space-c"} {
		if !ids[id] {
			t.Fatalf("the Merge deleted %s from the source", id)
		}
	}
}

// errCleanupRefused is the error of failingCleanup.
var errCleanupRefused = errors.New("space delete refused")

// failingCleanup is a source that deletes no Space.
type failingCleanup struct{}

// DeleteSharedObject refuses the delete.
func (failingCleanup) DeleteSharedObject(context.Context, string) error {
	return errCleanupRefused
}

// TestLocalMergeCleanup verifies that Merge and Migrate keep the source when
// they cannot move all of it, and that a Merge that moves every Space deletes
// the source SOs. The account delete that follows is the session package's.
func TestLocalMergeCleanup(t *testing.T) {
	// Start a testbed with a local provider.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()

	// Create source and target accounts.
	srcAcc, _, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()

	// Create two SOs on source.
	createTestSpace(ctx, t, srcAcc, "merge-space")
	createTestSpace(ctx, t, srcAcc, "kept-space")

	// Build the source and target.
	le := logrus.NewEntry(logrus.StandardLogger())
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)
	expectSourceSOs := func(want int) {
		t.Helper()
		srcList, err := src.GetSharedObjectList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(srcList.GetSharedObjects()); got != want {
			t.Fatalf("expected %d SOs on source, got %d", want, got)
		}
	}

	// A Merge that leaves a Space out refuses before copying or deleting.
	partial := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{
		Cleanup:        src,
		FilterSpaceIDs: []string{"merge-space"},
	})
	if err := partial.Execute(ctx); err == nil {
		t.Fatal("expected a Merge that leaves a Space out to fail")
	}
	expectSourceSOs(3)

	// A Migrate whose identity copy fails keeps the source.
	migrate := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MIGRATE, src, tgt, ownerKey(ctx, t, srcAcc), 1, 2, &provider_transfer.TransferOptions{
		Cleanup: src,
		CopyIdentity: func(context.Context) error {
			return errors.New("identity copy failed")
		},
	})
	if err := migrate.Execute(ctx); err == nil {
		t.Fatal("expected Migrate to fail when the identity copy fails")
	}
	expectSourceSOs(3)

	// A Merge that cannot delete a Space fails and keeps the source account.
	refused := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{
		Cleanup: failingCleanup{},
		DeleteSource: func(context.Context) error {
			t.Fatal("deleted the source account after a Space delete failed")
			return nil
		},
	})
	if err := refused.Execute(ctx); !errors.Is(err, errCleanupRefused) {
		t.Fatalf("merge with a failing Space delete = %v, want %v", err, errCleanupRefused)
	}
	expectSourceSOs(3)

	// Run transfer WITH cleanup.
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{Cleanup: src})
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify the source SO list has only account-settings (infrastructure, not transferred/cleaned).
	srcList, err := src.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcList.GetSharedObjects()) != 1 {
		t.Fatalf("expected 1 SO on source after cleanup (account-settings), got %d", len(srcList.GetSharedObjects()))
	}

	// Verify target has the transferred SO + its own account-settings.
	tgtSrc := provider_transfer.NewLocalTransferSource(tgtAcc, tb.Bus)
	tgtList, err := tgtSrc.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tgtList.GetSharedObjects()) != 3 {
		t.Fatalf("expected 3 SOs on target (two Spaces + account-settings), got %d", len(tgtList.GetSharedObjects()))
	}
	ids := make(map[string]bool)
	for _, entry := range tgtList.GetSharedObjects() {
		ids[entry.GetRef().GetProviderResourceRef().GetId()] = true
	}
	if !ids["merge-space"] || !ids["kept-space"] {
		t.Fatalf("expected both Spaces on target, got %v", ids)
	}

	// A Merge whose target World changes after the move and before cleanup
	// keeps the source Space, as a mounted target writer may put an older
	// World back after the transfer's write.
	racedAcc, _, racedRel := createAccount(ctx, t, prov)
	defer racedRel()
	racedTgtAcc, racedTgtAccountID, racedTgtRel := createAccount(ctx, t, prov)
	defer racedTgtRel()
	createTestSpace(ctx, t, racedAcc, "raced-space")
	racedSrc := provider_transfer.NewLocalTransferSource(racedAcc, tb.Bus)
	racedTgt := &changingTarget{TransferTarget: provider_transfer.NewLocalTransferTarget(racedTgtAcc, providerID, racedTgtAccountID, tb.Bus)}
	racedTgt.change = func() {
		// Write a World object to the target's copy of the Space.
		list, err := provider_transfer.NewLocalTransferSource(racedTgtAcc, tb.Bus).GetSharedObjectList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range list.GetSharedObjects() {
			if entry.GetRef().GetProviderResourceRef().GetId() == "raced-space" {
				writeSourceObject(ctx, t, tb, racedTgtAcc, entry.GetRef(), "target edit")
				return
			}
		}
		t.Fatal("target does not list raced-space")
	}
	raced := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, racedSrc, racedTgt, ownerKey(ctx, t, racedTgtAcc), 1, 2, &provider_transfer.TransferOptions{Cleanup: racedSrc})
	if err := raced.Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if phase := raced.GetState().GetPhase(); phase != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED {
		t.Fatalf("merge after a target change = %s; want NOT_MOVED", phase)
	}
	if racedTgt.reads < 2 {
		t.Fatalf("target read %d times; want the move's read and the cleanup's", racedTgt.reads)
	}
	racedList, err := racedSrc.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(racedList.GetSharedObjects()); got != 2 {
		t.Fatalf("expected the source to keep raced-space and account-settings, got %d SOs", got)
	}
}

// changingTarget is a transfer target that runs change before its second
// ReadSharedObject, which for a one Space Merge is the cleanup's check.
type changingTarget struct {
	provider_transfer.TransferTarget
	change func()
	reads  int
}

// ReadSharedObject runs change before the second read, then reads the target.
func (c *changingTarget) ReadSharedObject(ctx context.Context, le *logrus.Entry, id string, origin *provider_transfer.TransferOrigin) (*provider_transfer.TargetSpace, error) {
	// Change the target just before the cleanup's read.
	c.reads++
	if c.reads == 2 {
		c.change()
	}
	return c.TransferTarget.ReadSharedObject(ctx, le, id, origin)
}

// buildTestObjectStore builds an object store for testing checkpoint persistence.
func buildTestObjectStore(
	ctx context.Context,
	tb *testbed.Testbed,
	acc *provider_local.ProviderAccount,
	providerID, accountID string,
) (object.ObjectStore, func(), error) {
	// Build an object-store handle for the test account.
	objStoreID := provider_local.SobjectObjectStoreID(providerID, accountID)
	volID := acc.GetVolume().GetID()
	handle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, tb.Bus, false, objStoreID, volID, nil)
	if err != nil {
		return nil, nil, err
	}
	return handle.GetObjectStore(), diRef.Release, nil
}

// ownerKey returns the private key of the account's volume peer, which owns
// the Spaces a transfer writes to the account.
func ownerKey(ctx context.Context, t *testing.T, acc *provider_local.ProviderAccount) crypto.PrivKey {
	// Read the private key of the volume peer.
	t.Helper()
	p, err := acc.GetVolume().GetPeer(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := p.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

// mustParseBlockRef parses a b58 block ref string.
func mustParseBlockRef(t *testing.T, s string) *block.BlockRef {
	t.Helper()
	ref, err := block.UnmarshalBlockRefB58(s)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// worldTestSource is a local source whose Spaces replay world. released, if
// set, runs when the transfer releases a replay, after the copy and before
// the hold, while the copy's stage alone holds the World on the target.
type worldTestSource struct {
	*provider_transfer.LocalTransferSource
	world    *space_world.InnerState
	released func()
}

func (s *worldTestSource) ReplaySharedObject(context.Context, *logrus.Entry, *sobject.SharedObjectRef) (*space_world.InnerState, func(), error) {
	release := func() {}
	if s.released != nil {
		release = s.released
	}
	return s.world.CloneVT(), release, nil
}

// collectVolume runs two full collections of the account's Volume, so a
// record journaled before the first is past a 1ns grace by the second.
func collectVolume(ctx context.Context, t *testing.T, acc *provider_local.ProviderAccount) {
	t.Helper()
	collector, ok := acc.GetVolume().(volume.Collector)
	if !ok {
		t.Fatal("account volume does not collect")
	}
	for range 2 {
		for {
			res, err := collector.Collect(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !res.More {
				break
			}
		}
	}
}

// putTestWorld stores a World of a root and a leaf holding payload in the
// block store of the Space soRef on acc, held by a root, and returns the root.
func putTestWorld(ctx context.Context, t *testing.T, acc *provider_local.ProviderAccount, providerID, accountID string, soRef *sobject.SharedObjectRef, payload []byte) (*block.BlockRef, *block.BlockRef) {
	t.Helper()
	bs, rel, err := acc.MountBlockStore(ctx, provider_local.NewBlockStoreRef(providerID, accountID, soRef.GetBlockStoreId()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Write the World under a stage, which holds it until the root does.
	staged, endStage, err := block.OpenStage(ctx, bs)
	if err != nil {
		t.Fatal(err)
	}
	defer endStage()
	leaf, _, err := staged.PutBlock(ctx, payload, &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	root, _, err := block.PutBlock(ctx, staged, &block_mock.Root{ExampleSubBlock: &block_mock.SubBlock{ExamplePtr: leaf}})
	if err != nil {
		t.Fatal(err)
	}
	if err := bs.SetRoots(ctx, nil, []block.NamedRoot{{Name: "test/world", Ref: root}}); err != nil {
		t.Fatal(err)
	}
	return root, leaf
}

// TestLocalTransferHoldsWorldPastGrace checks, on a target Volume that frees
// at once, that a transferred Space keeps its World through a collection
// between the copy and the hold, and through collections after the transfer
// while nobody mounts the Space.
func TestLocalTransferHoldsWorldPastGrace(t *testing.T) {
	// Start a testbed whose Volumes free unheld blocks at once.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	storeConf := &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: "1ns"}
	tb, err := testbed.Default(ctx, testbed.WithStorages(storage_inmem.NewInmemStorageWithStoreConfig("default", storeConf)))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()
	srcAcc, srcAccountID, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()

	// Store a World of a root and a leaf on the source, held by a root.
	soRef := createTestSpace(ctx, t, srcAcc, "held-space")
	payload := []byte("the transferred World's leaf")
	root, leaf := putTestWorld(ctx, t, srcAcc, providerID, srcAccountID, soRef, payload)

	// Transfer the Space, collecting the target after the copy.
	le := logrus.NewEntry(logrus.StandardLogger())
	src := &worldTestSource{
		LocalTransferSource: provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus),
		world:               &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: root}}},
		released:            func() { collectVolume(ctx, t, tgtAcc) },
	}
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MIRROR, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{FilterSpaceIDs: []string{"held-space"}})
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// Without mounting the Space, store a block beside its World under a
	// stage, release the stage so nothing holds it, and collect. The Volume
	// refuses a put nothing holds.
	tgtBS, tgtBSRel, err := tgtAcc.MountBlockStore(ctx, provider_local.NewBlockStoreRef(providerID, tgtAccountID, soRef.GetBlockStoreId()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tgtBSRel()
	staged, endStage, err := block.OpenStage(ctx, tgtBS)
	if err != nil {
		t.Fatal(err)
	}
	unheld, _, err := staged.PutBlock(ctx, []byte("unheld beside the transferred World"), &block.PutOpts{RefsKnown: true})
	endStage()
	if err != nil {
		t.Fatal(err)
	}
	collectVolume(ctx, t, tgtAcc)

	// The unheld block is freed, the World reads, and the import root holds it.
	// Existence asks only the stores the placement holds: a read of a block
	// the Volume lacks goes on to the peers, which report it unavailable
	// rather than missing until auto-start decides whether the account needs
	// P2P sync.
	if found, err := tgtBS.GetBlockExists(ctx, unheld); err != nil || found {
		t.Fatalf("collection kept a block nothing holds: found=%v err=%v", found, err)
	}
	if _, found, err := tgtBS.GetBlock(ctx, root); err != nil || !found {
		t.Fatalf("collection freed the transferred World's root: found=%v err=%v", found, err)
	}
	data, found, err := tgtBS.GetBlock(ctx, leaf)
	if err != nil || !found || !bytes.Equal(data, payload) {
		t.Fatalf("collection freed the transferred World's leaf: found=%v err=%v", found, err)
	}
	held, err := tgtBS.GetRoot(ctx, space_world.RootImport)
	if err != nil || held.GetEmpty() {
		t.Fatalf("import root after the transfer = %v, %v; want it to hold the World", held, err)
	}
}

// putObjectContent stores content for key on store as a two-block object, a
// root pointing at a leaf holding the content, and returns the root.
func putObjectContent(ctx context.Context, t *testing.T, store block.StoreOps, key string) *block.BlockRef {
	t.Helper()
	leaf, _, err := store.PutBlock(ctx, objectContent(key), &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	root, _, err := block.PutBlock(ctx, store, &block_mock.Root{ExampleSubBlock: &block_mock.SubBlock{ExamplePtr: leaf}})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// objectContent returns the content putObjectContent stores for key.
func objectContent(key string) []byte {
	return bytes.Repeat([]byte("content of "+key+"\n"), 512)
}

// readObjectContent reads the content of the object key in the World rooted
// at worldRef on store, following the object's root to its leaf.
func readObjectContent(ctx context.Context, t *testing.T, store block.StoreOps, worldRef *block.BlockRef, key string) []byte {
	// Open the World read-only on store.
	t.Helper()
	le := logrus.NewEntry(logrus.StandardLogger())
	cursor := bucket_lookup.NewCursor(ctx, nil, le, nil, store, nil, &bucket.ObjectRef{RootRef: worldRef}, nil, nil)
	defer cursor.Release()
	ws, err := world_block.BuildMockWorldState(ctx, le, false, cursor, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Discard()

	// Look up the object's root.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil || !found {
		t.Fatalf("object %q in World %s: found=%v err=%v", key, worldRef.MarshalString(), found, err)
	}
	ref, _, err := obj.GetRootRef(ctx)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}

	// Follow the root to its leaf.
	data, found, err := store.GetBlock(ctx, ref.GetRootRef())
	if err != nil || !found {
		t.Fatalf("root of %q: found=%v err=%v", key, found, err)
	}
	root := &block_mock.Root{}
	if err := root.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	data, found, err = store.GetBlock(ctx, root.GetExampleSubBlock().GetExamplePtr())
	if err != nil || !found {
		t.Fatalf("leaf of %q: found=%v err=%v", key, found, err)
	}
	return data
}

// TestLocalMergeCopiesWorldContent merges a Space holding a block World of
// several objects, each a root and a leaf, and an older World it retains,
// with cleanup, so the source Space is deleted. Every object of both Worlds
// reads its content through the target's World, including the object only
// the retained World holds, and a block no World reaches is not copied.
func TestLocalMergeCopiesWorldContent(t *testing.T) {
	// Start a testbed with a local provider and two accounts.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()
	srcAcc, srcAccountID, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()

	// Mount the source Space's block store.
	soRef := createTestSpace(ctx, t, srcAcc, "content-space")
	srcBS, srcBSRel, err := srcAcc.MountBlockStore(ctx, provider_local.NewBlockStoreRef(providerID, srcAccountID, soRef.GetBlockStoreId()), nil)
	if err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.StandardLogger())
	cursor := bucket_lookup.NewCursor(ctx, nil, le, nil, srcBS, nil, nil, nil, nil)
	ws, err := world_block.BuildMockWorldState(ctx, le, true, cursor, false)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(create []string, remove ...string) *block.BlockRef {
		t.Helper()
		for _, key := range create {
			obj, err := ws.CreateObject(ctx, key, &bucket.ObjectRef{RootRef: putObjectContent(ctx, t, srcBS, key)})
			world.ReleaseObjectState(obj)
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, key := range remove {
			if _, err := ws.DeleteObject(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
		if err := ws.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return ws.GetRootRef().CloneVT()
	}

	// Write the retained World holding a and b, then the head, which drops a
	// and adds c, and a stray block no World reaches. Roots of the store
	// hold both Worlds.
	retained := commit([]string{"a", "b"})
	head := commit([]string{"c"}, "a")
	ws.Discard()
	cursor.Release()
	stray, _, err := srcBS.PutBlock(ctx, []byte("stray block no World reaches"), &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srcBS.SetRoots(ctx, nil, []block.NamedRoot{{Name: "test/head", Ref: head}, {Name: "test/retained", Ref: retained}}); err != nil {
		t.Fatal(err)
	}
	srcBSRel()

	// Merge with cleanup.
	src := &worldTestSource{
		LocalTransferSource: provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus),
		world: &space_world.InnerState{
			HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: head}},
			RetainedRoots:   []*space_world.RetainedRoot{{Name: "test/retained", RootRef: retained}},
		},
	}
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{Cleanup: src})
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// The source lists only its account settings.
	srcList, err := src.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(srcList.GetSharedObjects()); n != 1 {
		t.Fatalf("source lists %d objects after cleanup, want its account settings", n)
	}

	// Every object of both Worlds reads its content on the target, and the
	// stray block is absent.
	tgtBS, tgtBSRel, err := tgtAcc.MountBlockStore(ctx, provider_local.NewBlockStoreRef(providerID, tgtAccountID, soRef.GetBlockStoreId()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tgtBSRel()
	for _, read := range []struct {
		world *block.BlockRef
		key   string
	}{{head, "b"}, {head, "c"}, {retained, "a"}, {retained, "b"}} {
		if got := readObjectContent(ctx, t, tgtBS, read.world, read.key); !bytes.Equal(got, objectContent(read.key)) {
			t.Fatalf("object %q reads %d bytes on the target, want its content", read.key, len(got))
		}
	}
	if found, err := tgtBS.GetBlockExists(ctx, stray); err != nil || found {
		t.Fatalf("stray block on the target: found=%v err=%v", found, err)
	}
}

// faultTarget is a local target whose next state write fails, before writing
// when failBefore is set, as a crash between the hold and the write does, or
// after writing when failAfter is set, as a crash before the checkpoint does.
type faultTarget struct {
	*provider_transfer.LocalTransferTarget
	failBefore, failAfter bool
}

func (f *faultTarget) WriteSharedObjectState(ctx context.Context, le *logrus.Entry, id string, owner crypto.PrivKey, stateData []byte, origin *provider_transfer.TransferOrigin, expect *provider_transfer.TargetSpace) error {
	if f.failBefore {
		f.failBefore = false
		return errors.New("crash before the state write")
	}
	if err := f.LocalTransferTarget.WriteSharedObjectState(ctx, le, id, owner, stateData, origin, expect); err != nil {
		return err
	}
	if f.failAfter {
		f.failAfter = false
		return errors.New("crash after the state write")
	}
	return nil
}

// targetSpaceState reads, or with set writes, the stored state of the Space
// id on the target, where every edit of the Space lands.
func targetSpaceState(ctx context.Context, t *testing.T, store object.ObjectStore, id string, set []byte) []byte {
	t.Helper()
	tx, err := store.NewTransaction(ctx, set != nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if set != nil {
		state := &sobject.SOState{}
		if err := state.UnmarshalVT(set); err != nil {
			t.Fatal(err)
		}
		if err := provider_local.ReplaceSOState(ctx, tx, id, state); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return set
	}
	data, found, err := provider_local.ReadSOStateData(ctx, tx, id)
	if err != nil || !found {
		t.Fatalf("read target state of %s: found=%v err=%v", id, found, err)
	}
	return bytes.Clone(data)
}

// editTargetSpace writes an object through the target's World engine and returns
// the resulting stored state after the mounted writer publishes the edit.
func editTargetSpace(ctx context.Context, t *testing.T, tb *testbed.Testbed, store object.ObjectStore, acc *provider_local.ProviderAccount, ref *sobject.SharedObjectRef) []byte {
	// Publish the edit through the mounted writer before reading its stored state.
	t.Helper()
	writeSourceObject(ctx, t, tb, acc, ref, "target-edit")
	return targetSpaceState(ctx, t, store, ref.GetProviderResourceRef().GetId(), nil)
}

// TestLocalTransferRetryKeepsWrittenState retries a run through both crash
// windows: between the hold and the state write the retry copies the Space
// again, and after the state write it finds the Space written at the source's
// head and skips it. An edit made on the target after that leaves the Space
// not moved on the next run, with the edit kept.
func TestLocalTransferRetryKeepsWrittenState(t *testing.T) {
	// Start a source with one Space and a target.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()
	srcAcc, _, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()
	soRef := createTestSpace(ctx, t, srcAcc, "space-a")
	writeSourceObject(ctx, t, tb, srcAcc, soRef, "source-object")
	tgtStore, tgtStoreRel, err := buildTestObjectStore(ctx, tb, tgtAcc, providerID, tgtAccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer tgtStoreRel()
	le := logrus.NewEntry(logrus.StandardLogger())
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	tgt := &faultTarget{LocalTransferTarget: provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)}
	run := func() (provider_transfer.TransferPhase, error) {
		xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MIRROR, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, nil)
		err := xfer.Execute(ctx)
		return xfer.GetState().GetPhase(), err
	}

	// The run stops before the state write. The retry copies the Space
	// again, writes it, and stops after the write.
	tgt.failBefore = true
	if _, err := run(); err == nil {
		t.Fatal("expected the run to stop before the state write")
	}
	tgt.failAfter = true
	if _, err := run(); err == nil {
		t.Fatal("expected the retry to stop after the state write")
	}
	written := targetSpaceState(ctx, t, tgtStore, "space-a", nil)

	// The next retry finds the Space written at the source's head and
	// finishes without writing it again.
	if phase, err := run(); err != nil || phase != provider_transfer.TransferPhase_TransferPhase_COMPLETE {
		t.Fatalf("retry after the write = %s, %v; want COMPLETE", phase, err)
	}
	if got := targetSpaceState(ctx, t, tgtStore, "space-a", nil); !bytes.Equal(got, written) {
		t.Fatal("the retry wrote a Space the target held at the source's head")
	}

	// Keep the copied target mounted across the edit, as an active reader does.
	targetRef := sobject.NewSharedObjectRef(providerID, tgtAccountID, "space-a", soRef.GetBlockStoreId())
	copied, releaseCopied, err := tgtAcc.MountSharedObject(ctx, targetRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseCopied()
	if _, err := copied.GetSharedObjectState(ctx); err != nil {
		t.Fatal(err)
	}

	// Keep the existing mount while its writer publishes the target edit.
	edited := editTargetSpace(ctx, t, tb, tgtStore, tgtAcc, targetRef)
	if phase, err := run(); err != nil || phase != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED {
		t.Fatalf("run after the edit = %s, %v; want NOT_MOVED", phase, err)
	}
	if got := targetSpaceState(ctx, t, tgtStore, "space-a", nil); !bytes.Equal(got, edited) {
		t.Fatal("the run replaced the edit made on the target")
	}
}

// TestLocalMergeKeepsEditOfMovedSpace runs a Merge that writes a Space and
// stops, after which the Space is edited on the target: a new Merge from the
// same source leaves the Space not moved, keeps the edit, and deletes nothing
// from the source.
func TestLocalMergeKeepsEditOfMovedSpace(t *testing.T) {
	// Start a source with one Space and a target.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()
	srcAcc, _, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()
	soRef := createTestSpace(ctx, t, srcAcc, "space-a")
	writeSourceObject(ctx, t, tb, srcAcc, soRef, "source-object")
	tgtStore, tgtStoreRel, err := buildTestObjectStore(ctx, tb, tgtAcc, providerID, tgtAccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer tgtStoreRel()
	le := logrus.NewEntry(logrus.StandardLogger())
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	tgt := &faultTarget{LocalTransferTarget: provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)}
	run := func() (provider_transfer.TransferPhase, error) {
		xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{Cleanup: src})
		err := xfer.Execute(ctx)
		return xfer.GetState().GetPhase(), err
	}

	// Stop after writing the Space and keep its copied snapshot mounted.
	tgt.failAfter = true
	if _, err := run(); err == nil {
		t.Fatal("expected the run to stop after the state write")
	}
	targetRef := sobject.NewSharedObjectRef(providerID, tgtAccountID, "space-a", soRef.GetBlockStoreId())
	copied, releaseCopied, err := tgtAcc.MountSharedObject(ctx, targetRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseCopied()
	if _, err := copied.GetSharedObjectState(ctx); err != nil {
		t.Fatal(err)
	}

	// Keep the existing mount while its writer publishes the target edit.
	edited := editTargetSpace(ctx, t, tb, tgtStore, tgtAcc, targetRef)

	// A new run leaves the Space not moved and keeps the edit and the source.
	if phase, err := run(); err != nil || phase != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED {
		t.Fatalf("run after the edit = %s, %v; want NOT_MOVED", phase, err)
	}
	if got := targetSpaceState(ctx, t, tgtStore, "space-a", nil); !bytes.Equal(got, edited) {
		t.Fatal("the new run replaced the state the target held")
	}
	srcList, err := src.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range srcList.GetSharedObjects() {
		found = found || entry.GetRef().GetProviderResourceRef().GetId() == "space-a"
	}
	if !found {
		t.Fatal("the run deleted the source Space")
	}
}

// TestLocalMirrorKeepsTargetInvite checks that a Mirror leaves a Space not
// moved, and its target state unchanged, once the target added an invite.
func TestLocalMirrorKeepsTargetInvite(t *testing.T) {
	testLocalMirrorKeepsMembership(t, func(ctx context.Context, t *testing.T, _ *provider_local.ProviderAccount, store object.ObjectStore) {
		// Add an invite to the stored state, leaving its World alone.
		state := &sobject.SOState{}
		if err := state.UnmarshalVT(targetSpaceState(ctx, t, store, "space-a", nil)); err != nil {
			t.Fatal(err)
		}
		state.Invites = append(state.Invites, &sobject.SOInvite{InviteId: "invite-1", Role: sobject.SOParticipantRole_SOParticipantRole_WRITER})
		data, err := state.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		targetSpaceState(ctx, t, store, "space-a", data)
	})
}

// TestLocalMirrorKeepsTargetGrant checks that a Mirror leaves a Space not
// moved, and its target state unchanged, once the target grants a second
// device access. That grant is the config change account member enrollment
// makes and advances the config chain.
func TestLocalMirrorKeepsTargetGrant(t *testing.T) {
	testLocalMirrorKeepsMembership(t, func(ctx context.Context, t *testing.T, acc *provider_local.ProviderAccount, store object.ObjectStore) {
		// Find the target's Space and mount it.
		list, err := provider_transfer.NewLocalTransferSource(acc, nil).GetSharedObjectList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ref *sobject.SharedObjectRef
		for _, entry := range list.GetSharedObjects() {
			if entry.GetRef().GetProviderResourceRef().GetId() == "space-a" {
				ref = entry.GetRef()
			}
		}
		if ref == nil {
			t.Fatal("the target does not list space-a")
		}
		so, release, err := acc.MountSharedObject(ctx, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer release()

		// Grant a second device as an owner, as enrollment does, and wait
		// until the grant is stored.
		device, err := peer.NewPeer(nil)
		if err != nil {
			t.Fatal(err)
		}
		host := so.(sobject.InviteHost)
		_, outcome, _, err := sobject.AddSOParticipant(ctx, host.GetSOHost(), so.GetSharedObjectID(), host.GetPrivKey(), so.GetPeerID().String(), device.GetPeerID().String(), device.GetPubKey(), sobject.SOParticipantRole_SOParticipantRole_OWNER, "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if outcome != sobject.SOParticipantAddOutcome_SOParticipantAddOutcome_ADDED {
			t.Fatalf("grant outcome = %s; want ADDED", outcome)
		}
		if err := host.GetSOHost().WaitDurable(ctx); err != nil {
			t.Fatal(err)
		}

		// The grant advanced the stored config chain.
		state := &sobject.SOState{}
		if err := state.UnmarshalVT(targetSpaceState(ctx, t, store, "space-a", nil)); err != nil {
			t.Fatal(err)
		}
		if state.GetConfig().GetConfigChainSeqno() == 0 {
			t.Fatal("the grant left the config chain at seqno 0")
		}
	})
}

// testLocalMirrorKeepsMembership mirrors a Space twice, checking that the
// second run takes the newer World, applies change to the target's Space,
// then mirrors a newer source World and checks that the run ends not moved
// with the target's state byte for byte unchanged, rather than restarting the
// Space at a new genesis.
func testLocalMirrorKeepsMembership(t *testing.T, change func(ctx context.Context, t *testing.T, acc *provider_local.ProviderAccount, store object.ObjectStore)) {
	// Start a source with one Space and a target.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()
	srcAcc, _, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	defer tgtRel()
	soRef := createTestSpace(ctx, t, srcAcc, "space-a")
	tgtStore, tgtStoreRel, err := buildTestObjectStore(ctx, tb, tgtAcc, providerID, tgtAccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer tgtStoreRel()
	le := logrus.NewEntry(logrus.StandardLogger())
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus)
	mirror := func(leaf string) provider_transfer.TransferPhase {
		t.Helper()
		writeSourceObject(ctx, t, tb, srcAcc, soRef, leaf)
		xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MIRROR, src, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, nil)
		if err := xfer.Execute(ctx); err != nil {
			t.Fatal(err)
		}
		return xfer.GetState().GetPhase()
	}

	// The first Mirror writes the Space. The second takes the newer World.
	if phase := mirror("first leaf"); phase != provider_transfer.TransferPhase_TransferPhase_COMPLETE {
		t.Fatalf("first mirror = %s; want COMPLETE", phase)
	}
	first := targetSpaceState(ctx, t, tgtStore, "space-a", nil)
	if phase := mirror("second leaf"); phase != provider_transfer.TransferPhase_TransferPhase_COMPLETE {
		t.Fatalf("second mirror = %s; want COMPLETE", phase)
	}
	if bytes.Equal(targetSpaceState(ctx, t, tgtStore, "space-a", nil), first) {
		t.Fatal("the second mirror left the older World on the target")
	}

	// The target changes the Space's membership, leaving its World alone.
	change(ctx, t, tgtAcc, tgtStore)
	changed := targetSpaceState(ctx, t, tgtStore, "space-a", nil)

	// The next Mirror leaves the Space not moved and keeps the change.
	if phase := mirror("third leaf"); phase != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED {
		t.Fatalf("mirror after the change = %s; want NOT_MOVED", phase)
	}
	if !bytes.Equal(targetSpaceState(ctx, t, tgtStore, "space-a", nil), changed) {
		t.Fatal("the mirror replaced a Space whose membership changed on the target")
	}
}

// writeSourceObject creates the World object key in the Space soRef through
// the Space's own World engine, then retires the engine and waits until the
// Space's operation order holds the write, so a transfer that replays the
// Space reads the new World and nothing else writes it meanwhile.
func writeSourceObject(ctx context.Context, t *testing.T, tb *testbed.Testbed, acc *provider_local.ProviderAccount, soRef *sobject.SharedObjectRef, key string) {
	// Count the Space's operations before the write.
	t.Helper()
	so, relSO, err := acc.MountSharedObject(ctx, soRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSO()
	n := sourceOpCount(ctx, t, so)

	// Start the Space's World engine and create the object.
	engineID := space.SpaceEngineId(soRef)
	busEngine, engRef, err := world.StartEngine(ctx, tb.Bus, space_world.NewConfig(engineID, soRef), space_world_engine.NewFactory(tb.Bus))
	if err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, busEngine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		engRef.Release()
		t.Fatal(err)
	}

	// Retire the engine, so the next start runs a new one.
	var served *space_world.Engine
	if err := world.AccessEngine(ctx, busEngine, func(_ context.Context, eng world.Engine) error {
		served = eng.(*space_world.Engine)
		return nil
	}); err != nil {
		engRef.Release()
		t.Fatal(err)
	}
	engRef.Release()
	if _, err := served.WaitSeqno(ctx, math.MaxUint64); !world.IsSuperseded(err) {
		t.Fatalf("waiting for the released engine to retire: %v", err)
	}

	// Wait for the write to reach the operation order.
	ctr, relState, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relState()
	if _, err := ctr.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		if snap == nil {
			return false, nil
		}
		set, err := snap.GetOperationSet(ctx)
		if err != nil {
			return false, err
		}
		return len(set.Order()) > n, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
}

// sourceOpCount returns the number of operations in so's order now.
func sourceOpCount(ctx context.Context, t *testing.T, so sobject.SharedObject) int {
	// Read the current order.
	t.Helper()
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set, err := snap.GetOperationSet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return len(set.Order())
}

// TestLocalTransferOriginVolumeRoundTrip checks that LocalTransferSource sets
// the storage volume ID on TransferOrigin and that LocalTransferTarget persists
// and compares it across devices sharing a provider and account ID.
func TestLocalTransferOriginVolumeRoundTrip(t *testing.T) {
	// Start a testbed with a local provider and two accounts: source and target.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	prov, relProv := setupLocalProvider(ctx, t, tb, "local")
	defer relProv()
	srcAcc, _, relSrc := createAccount(ctx, t, prov)
	defer relSrc()
	tgtAcc, tgtID, relTgt := createAccount(ctx, t, prov)
	defer relTgt()

	// Confirm LocalTransferSource populates SourceVolumeId from its volume.
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	originA := src.GetOrigin()
	if originA.GetSourceVolumeId() == "" || originA.GetSourceVolumeId() != srcAcc.GetVolume().GetID() {
		t.Fatalf("SourceVolumeId = %q; want %q", originA.GetSourceVolumeId(), srcAcc.GetVolume().GetID())
	}

	// Add and write a Space on the local target from device A.
	tgt := provider_transfer.NewLocalTransferTarget(tgtAcc, "local", tgtID, tb.Bus)
	owner, err := tgtAcc.GetVolume().GetPeer(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	ownerKey, err := owner.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	soID := "space-device-a"
	ref := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                soID,
			ProviderId:        "local",
			ProviderAccountId: tgtID,
		},
		BlockStoreId: soID,
	}
	meta := &sobject.SharedObjectMeta{BodyType: "space"}
	arriving, err := tgt.AddSharedObject(ctx, ref, meta, originA)
	if err != nil {
		t.Fatal(err)
	}
	writtenOriginA := originA.CloneVT()
	writtenOriginA.SourceHead = []byte("head-device-a")
	if err := tgt.WriteSharedObjectState(ctx, tb.Logger, soID, ownerKey, []byte("world-a"), writtenOriginA, arriving); err != nil {
		t.Fatal(err)
	}

	// The same device reads the Space back as TargetHoldsWritten at its head.
	gotA, err := tgt.ReadSharedObject(ctx, tb.Logger, soID, writtenOriginA)
	if err != nil {
		t.Fatal(err)
	}
	if gotA.Holds != provider_transfer.TargetHoldsWritten || !bytes.Equal(gotA.Head, writtenOriginA.GetSourceHead()) {
		t.Fatalf("same device read = (%v, %x); want (TargetHoldsWritten, %x)", gotA.Holds, gotA.Head, writtenOriginA.GetSourceHead())
	}

	// A second device restored from the same account has a different volume ID
	// and must see the Space as TargetHoldsOther.
	originB := writtenOriginA.CloneVT()
	originB.SourceVolumeId = originA.GetSourceVolumeId() + "-other-device"
	gotB, err := tgt.ReadSharedObject(ctx, tb.Logger, soID, originB)
	if err != nil {
		t.Fatal(err)
	}
	if gotB.Holds != provider_transfer.TargetHoldsOther {
		t.Fatalf("other device read = %v; want TargetHoldsOther", gotB.Holds)
	}

	// A legacy Space written with no volume ID is treated as TargetHoldsOther
	// by a client that carries a volume ID.
	legacyID := "space-legacy"
	legacyRef := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                legacyID,
			ProviderId:        "local",
			ProviderAccountId: tgtID,
		},
		BlockStoreId: legacyID,
	}
	legacyOrigin := &provider_transfer.TransferOrigin{
		SourceProviderId: originA.GetSourceProviderId(),
		SourceAccountId:  originA.GetSourceAccountId(),
		SourceHead:       []byte("head-legacy"),
	}
	legacyArriving, err := tgt.AddSharedObject(ctx, legacyRef, meta, legacyOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if err := tgt.WriteSharedObjectState(ctx, tb.Logger, legacyID, ownerKey, []byte("world-legacy"), legacyOrigin, legacyArriving); err != nil {
		t.Fatal(err)
	}
	gotLegacy, err := tgt.ReadSharedObject(ctx, tb.Logger, legacyID, writtenOriginA)
	if err != nil {
		t.Fatal(err)
	}
	if gotLegacy.Holds != provider_transfer.TargetHoldsOther {
		t.Fatalf("legacy origin read by new device = %v; want TargetHoldsOther", gotLegacy.Holds)
	}
}

// TestCloudTransferOriginVolumeRoundTrip checks that SpacewaveTransferTarget
// persists and compares TransferOrigin.SourceVolumeId across devices sharing a
// provider and account ID.
func TestCloudTransferOriginVolumeRoundTrip(t *testing.T) {
	// Generate keys for the cloud session and account recovery keypair.
	ctx := t.Context()
	sessPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	sessKey, err := sessPeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recoveryPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}

	// Serve the minimal cloud endpoints that store and return TransferOrigin.
	var (
		mtx         sync.Mutex
		listed      bool
		storedOrig  []byte
		writtenHead = []byte("written-head-1")
	)
	const soID = "space-cloud-device"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mtx.Lock()
		defer mtx.Unlock()
		var resp interface{ MarshalVT() ([]byte, error) }
		switch r.URL.Path {
		case "/api/account/state":
			resp = &spacewave_api.AccountStateResponse{
				AccountId:          "test-account",
				EntityId:           "alice",
				SubscriptionStatus: s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
				Keypairs:           []*session.EntityKeypair{{PeerId: recoveryPeer.GetPeerID().String()}},
			}
		case "/api/sobject/list":
			list := &sobject.SharedObjectList{}
			if listed {
				list.SharedObjects = []*sobject.SharedObjectListEntry{{
					Ref: &sobject.SharedObjectRef{
						ProviderResourceRef: &provider.ProviderResourceRef{Id: soID, ProviderAccountId: "test-account"},
						BlockStoreId:        soID,
					},
					Meta: &sobject.SharedObjectMeta{BodyType: "space"},
				}}
			}
			resp = list
		case "/api/sobject/" + soID + "/create-with-state":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			req := &spacewave_api.CreateWithStateRequest{}
			if err := req.UnmarshalVT(body); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listed = true
			storedOrig = slices.Clone(req.GetTransferOrigin())
			w.WriteHeader(http.StatusOK)
			return
		case "/api/sobject/" + soID + "/transfer-origin":
			resp = &spacewave_api.GetTransferOriginResponse{
				TransferOrigin: slices.Clone(storedOrig),
				WrittenHead:    slices.Clone(writtenHead),
				Unchanged:      true,
			}
		default:
			t.Errorf("unexpected cloud request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data, err := resp.MarshalVT()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	// Construct the cloud target against the fake server.
	le := logrus.New().WithField("test", t.Name())
	acc, err := provider_spacewave.NewSessionAccount(le, srv.URL, "test-account", sessKey)
	if err != nil {
		t.Fatal(err)
	}
	tgt := provider_transfer.NewSpacewaveTransferTarget(acc, "spacewave", "test-account", nil)

	// Write the Space with device A's origin and confirm the cloud stored the
	// volume ID in TransferOrigin.
	originA := &provider_transfer.TransferOrigin{
		SourceProviderId: "local",
		SourceAccountId:  "acct-shared",
		SourceVolumeId:   "vol-device-a",
		SourceHead:       []byte("head-device-a"),
	}
	ref := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{Id: soID, ProviderId: "spacewave", ProviderAccountId: "test-account"},
		BlockStoreId:        soID,
	}
	meta := &sobject.SharedObjectMeta{BodyType: "space"}
	arriving, err := tgt.AddSharedObject(ctx, ref, meta, originA)
	if err != nil {
		t.Fatal(err)
	}
	if err := tgt.WriteSharedObjectState(ctx, le, soID, sessKey, []byte("world-a"), originA, arriving); err != nil {
		t.Fatal(err)
	}
	mtx.Lock()
	persisted := &provider_transfer.TransferOrigin{}
	unmarshalErr := persisted.UnmarshalVT(storedOrig)
	mtx.Unlock()
	if unmarshalErr != nil || !persisted.EqualVT(originA) {
		t.Fatalf("persisted cloud origin = (%v, %v); want %v", persisted, unmarshalErr, originA)
	}

	// Reading with device A's origin matches as TargetHoldsWritten.
	gotA, err := tgt.ReadSharedObject(ctx, le, soID, originA)
	if err != nil {
		t.Fatal(err)
	}
	if gotA.Holds != provider_transfer.TargetHoldsWritten || !bytes.Equal(gotA.Head, originA.GetSourceHead()) {
		t.Fatalf("same device cloud read = (%v, %x); want (TargetHoldsWritten, %x)", gotA.Holds, gotA.Head, originA.GetSourceHead())
	}

	// Reading with device B's origin (same provider and account, different
	// volume ID) returns TargetHoldsOther.
	originB := originA.CloneVT()
	originB.SourceVolumeId = "vol-device-b"
	gotB, err := tgt.ReadSharedObject(ctx, le, soID, originB)
	if err != nil {
		t.Fatal(err)
	}
	if gotB.Holds != provider_transfer.TargetHoldsOther {
		t.Fatalf("other device cloud read = %v; want TargetHoldsOther", gotB.Holds)
	}

	// Replacing the stored cloud origin with a legacy origin (no volume ID)
	// makes device A see TargetHoldsOther.
	legacyBytes, err := (&provider_transfer.TransferOrigin{
		SourceProviderId: originA.GetSourceProviderId(),
		SourceAccountId:  originA.GetSourceAccountId(),
		SourceHead:       originA.GetSourceHead(),
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	mtx.Lock()
	storedOrig = legacyBytes
	mtx.Unlock()
	gotLegacy, err := tgt.ReadSharedObject(ctx, le, soID, originA)
	if err != nil {
		t.Fatal(err)
	}
	if gotLegacy.Holds != provider_transfer.TargetHoldsOther {
		t.Fatalf("legacy cloud origin read by new device = %v; want TargetHoldsOther", gotLegacy.Holds)
	}
}

// sharedOpsSource lists every Space of a local source other than
// account-private ones as shared.
type sharedOpsSource struct {
	*provider_transfer.LocalTransferSource
}

func (s *sharedOpsSource) GetSharedObjectList(ctx context.Context) (*sobject.SharedObjectList, error) {
	list, err := s.LocalTransferSource.GetSharedObjectList(ctx)
	if err != nil {
		return nil, err
	}
	for _, entry := range list.GetSharedObjects() {
		if !entry.GetMeta().GetAccountPrivate() {
			entry.Source = "shared"
		}
	}
	return list, nil
}

// sharedOpsTarget reads every Space as shared with the target account and
// answers WaitSharedOperation with wait.
type sharedOpsTarget struct {
	*provider_transfer.LocalTransferTarget
	wait func(ctx context.Context, pos *sobject.SOOperationPosition) (bool, error)
}

func (t *sharedOpsTarget) ReadSharedObject(context.Context, *logrus.Entry, string, *provider_transfer.TransferOrigin) (*provider_transfer.TargetSpace, error) {
	return &provider_transfer.TargetSpace{Holds: provider_transfer.TargetHoldsShared}, nil
}

func (t *sharedOpsTarget) WaitSharedOperation(ctx context.Context, _ string, pos *sobject.SOOperationPosition) (bool, error) {
	return t.wait(ctx, pos)
}

// startSharedOpsMerge opens a source account holding the Space "space-s"
// with an operation the source wrote in it, and a Merge of it to a target
// account whose wait for that operation is wait. It returns the Merge, the
// source and the source's latest operation in the Space.
func startSharedOpsMerge(ctx context.Context, t *testing.T, wait func(context.Context, *sobject.SOOperationPosition) (bool, error)) (*provider_transfer.Transfer, *provider_transfer.LocalTransferSource, *sobject.SOOperationPosition, func(context.Context) error) {
	// Open a source and a target account.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	t.Cleanup(provRel)
	srcAcc, _, srcRel := createAccount(ctx, t, prov)
	t.Cleanup(srcRel)
	tgtAcc, tgtAccountID, tgtRel := createAccount(ctx, t, prov)
	t.Cleanup(tgtRel)

	// The source writes an operation in the Space.
	soRef := createTestSpace(ctx, t, srcAcc, "space-s")
	write := func(ctx context.Context) error {
		so, soRel, err := srcAcc.MountSharedObject(ctx, soRef, nil)
		if err != nil {
			return err
		}
		defer soRel()
		_, _, err = so.QueueOperation(ctx, []byte("written on the source"))
		return err
	}
	if err := write(ctx); err != nil {
		t.Fatal(err)
	}
	src := provider_transfer.NewLocalTransferSource(srcAcc, tb.Bus)
	pos, err := src.SharedHead(ctx, "space-s")
	if err != nil || pos == nil {
		t.Fatalf("source head = %v, %v; want the written operation", pos, err)
	}

	// Merge it as a Space shared with the target.
	tgt := &sharedOpsTarget{provider_transfer.NewLocalTransferTarget(tgtAcc, providerID, tgtAccountID, tb.Bus), wait}
	le := logrus.NewEntry(logrus.StandardLogger())
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MERGE, &sharedOpsSource{src}, tgt, ownerKey(ctx, t, tgtAcc), 1, 2, &provider_transfer.TransferOptions{Cleanup: src})
	return xfer, src, pos, write
}

// TestLocalMergeKeepsSharedSpaceWithUnsentOps checks that a Merge keeps a
// shared Space, and the operation in it, on the source while the target's
// copy lacks an operation the source wrote: the source's copy may hold the
// only one.
func TestLocalMergeKeepsSharedSpaceWithUnsentOps(t *testing.T) {
	// The target never receives the operation.
	ctx := context.Background()
	defer provider_transfer.SetSendTimeout(200 * time.Millisecond)()
	xfer, src, pos, _ := startSharedOpsMerge(ctx, t, func(ctx context.Context, _ *sobject.SOOperationPosition) (bool, error) {
		<-ctx.Done()
		return true, ctx.Err()
	})
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// The run keeps the Space, saying why.
	state := xfer.GetState()
	spaces := state.GetSpaces()
	if state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED || len(spaces) != 1 || !strings.Contains(spaces[0].GetNotMovedReason(), "has not received") {
		t.Fatalf("transfer = %s %v; want the Space not moved, its changes not received", state.GetPhase(), spaces)
	}

	// The source still stores the operation.
	kept, err := src.SharedHead(ctx, "space-s")
	if err != nil || kept.GetNonce() != pos.GetNonce() {
		t.Fatalf("source head after the Merge = %v, %v; want nonce %d", kept, err, pos.GetNonce())
	}
}

// TestLocalMergeDeletesSharedSpaceOnceSent checks that a Merge deletes the
// source's copy of a shared Space once the target's copy holds the source's
// latest operation in it.
func TestLocalMergeDeletesSharedSpaceOnceSent(t *testing.T) {
	// The target holds the operation it is asked about.
	ctx := context.Background()
	var asked *sobject.SOOperationPosition
	xfer, src, pos, _ := startSharedOpsMerge(ctx, t, func(_ context.Context, pos *sobject.SOOperationPosition) (bool, error) {
		asked = pos
		return true, nil
	})
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// The run asked for the source's latest operation and deleted the Space.
	if state := xfer.GetState(); state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_COMPLETE {
		t.Fatalf("transfer = %s %v; want complete", state.GetPhase(), state.GetSpaces())
	}
	if !asked.EqualVT(pos) {
		t.Fatalf("asked the target for %v; want the source head %v", asked, pos)
	}
	list, err := src.GetSharedObjectList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range list.GetSharedObjects() {
		if entry.GetRef().GetProviderResourceRef().GetId() == "space-s" {
			t.Fatal("the source still lists the shared Space")
		}
	}
}

// TestLocalMergeWaitsForSharedWriteDuringCleanup checks that a Merge reads
// the source's latest operation again after the target's copy holds the one
// it waited for, and waits for an operation the source wrote meanwhile
// before it deletes the source's copy.
func TestLocalMergeWaitsForSharedWriteDuringCleanup(t *testing.T) {
	// The source writes again during the first wait.
	ctx := context.Background()
	var asked []*sobject.SOOperationPosition
	var write func(context.Context) error
	xfer, src, pos, w := startSharedOpsMerge(ctx, t, func(ctx context.Context, pos *sobject.SOOperationPosition) (bool, error) {
		asked = append(asked, pos)
		if len(asked) == 1 {
			return true, write(ctx)
		}
		return true, nil
	})
	write = w
	if err := xfer.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// The run waited for the later operation too, then deleted the Space.
	if state := xfer.GetState(); state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_COMPLETE {
		t.Fatalf("transfer = %s %v; want complete", state.GetPhase(), state.GetSpaces())
	}
	if len(asked) != 2 || !asked[0].EqualVT(pos) || asked[1].GetNonce() != pos.GetNonce()+1 {
		t.Fatalf("asked the target for %v; want nonce %d, then %d", asked, pos.GetNonce(), pos.GetNonce()+1)
	}
	if head, err := src.SharedHead(ctx, "space-s"); err != nil || head != nil {
		t.Fatalf("source head after the Merge = %v, %v; want the Space deleted", head, err)
	}
}

// TestWaitOperation checks that a copy of a Space counts as holding an
// operation only when it holds that exact operation: another hash at the
// same position, or a later position, does not count.
func TestWaitOperation(t *testing.T) {
	// Write an operation on an account's Space.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	prov, provRel := setupLocalProvider(ctx, t, tb, "local")
	defer provRel()
	acc, _, accRel := createAccount(ctx, t, prov)
	defer accRel()
	soRef := createTestSpace(ctx, t, acc, "space-w")
	so, soRel, err := acc.MountSharedObject(ctx, soRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = so.QueueOperation(ctx, []byte("held"))
	soRel()
	if err != nil {
		t.Fatal(err)
	}
	pos, err := provider_transfer.NewLocalTransferSource(acc, tb.Bus).SharedHead(ctx, "space-w")
	if err != nil || pos == nil {
		t.Fatalf("head = %v, %v", pos, err)
	}

	// The copy holds the operation.
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := provider_transfer.WaitOperation(wctx, acc, soRef, pos); err != nil {
		t.Fatal(err)
	}

	// Another hash at the position, and the next position, are not held.
	for _, missing := range []*sobject.SOOperationPosition{
		{PeerId: pos.GetPeerId(), Nonce: pos.GetNonce(), OpHash: []byte("another operation")},
		{PeerId: pos.GetPeerId(), Nonce: pos.GetNonce() + 1, OpHash: []byte("a later operation")},
	} {
		mctx, mcancel := context.WithTimeout(ctx, 200*time.Millisecond)
		err := provider_transfer.WaitOperation(mctx, acc, soRef, missing)
		mcancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("wait for %v = %v; want the deadline", missing, err)
		}
	}
}

// failingListSource is a TransferSource whose GetSharedObjectList fails so a
// test can observe the checkpoint written at the start of Execute.
type failingListSource struct {
	provider_transfer.TransferSource
}

// GetSharedObjectList fails so Execute stops right after saving its checkpoint.
func (s *failingListSource) GetSharedObjectList(context.Context) (*sobject.SharedObjectList, error) {
	return nil, errors.New("simulated interruption after checkpoint")
}

// TestTransferCheckpointRecordsSessionIdentities verifies that Execute writes
// the configured source and target session identities into TransferCheckpoint.
func TestTransferCheckpointRecordsSessionIdentities(t *testing.T) {
	// Set up a testbed and a local account to host the checkpoint object store.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	providerID := "local"
	prov, provRel := setupLocalProvider(ctx, t, tb, providerID)
	defer provRel()
	srcAcc, srcAccountID, srcRel := createAccount(ctx, t, prov)
	defer srcRel()
	srcObjStore, srcObjRel, err := buildTestObjectStore(ctx, tb, srcAcc, providerID, srcAccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer srcObjRel()

	// Execute a transfer that fails after saving its checkpoint.
	cpStore := provider_transfer.NewObjectStoreCheckpoint(srcObjStore)
	srcSess := &provider.ProviderResourceRef{
		Id:                "src-session-id",
		ProviderId:        "local",
		ProviderAccountId: srcAccountID,
	}
	tgtSess := &provider.ProviderResourceRef{
		Id:                "tgt-session-id",
		ProviderId:        "local",
		ProviderAccountId: "tgt-account-id",
	}
	le := logrus.NewEntry(logrus.StandardLogger())
	xfer := provider_transfer.NewTransfer(
		le,
		provider_transfer.TransferMode_TransferMode_MERGE,
		&failingListSource{},
		nil,
		nil,
		1,
		2,
		&provider_transfer.TransferOptions{
			Checkpoint:    cpStore,
			SourceSession: srcSess,
			TargetSession: tgtSess,
		},
	)
	if err := xfer.Execute(ctx); err == nil {
		t.Fatal("expected Execute to fail after saving checkpoint")
	}

	// Verify the stored checkpoint preserves both session identities.
	loaded, err := cpStore.LoadCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil {
		t.Fatal("expected checkpoint to be persisted")
	}
	if !loaded.GetSourceSession().EqualVT(srcSess) {
		t.Fatalf("checkpoint source_session = %v, want %v", loaded.GetSourceSession(), srcSess)
	}
	if !loaded.GetTargetSession().EqualVT(tgtSess) {
		t.Fatalf("checkpoint target_session = %v, want %v", loaded.GetTargetSession(), tgtSess)
	}
}
