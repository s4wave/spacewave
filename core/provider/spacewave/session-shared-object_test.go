package provider_spacewave

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bus_inmem "github.com/aperturerobotics/controllerbus/bus/inmem"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// sessionLookupTestLower records source routing and cache fill completion.
type sessionLookupTestLower struct {
	// mtx guards blocks while background fills and reads overlap.
	mtx      sync.Mutex
	data     []byte
	blocks   map[string][]byte
	getCalls atomic.Int32
	putCalls atomic.Int32
	writable bool
	// refsKnown serves blocks as leaves from GetStoredBlock, as DEX does.
	refsKnown bool
	// noPeer reads as the DEX store does with no peer session: a foreground
	// read reports the block unavailable at once, and a block.WithWaitingRead
	// read waits until ctx ends.
	noPeer bool
	// getErr fails every read after recording it, as a broken source does.
	getErr    error
	beforeGet func()
	// putDone reports completion of an optional asynchronous cache fill.
	putDone chan struct{}
}

// GetRoot reports that no name is held: the fake holds no roots.
func (s *sessionLookupTestLower) GetRoot(context.Context, string) (*block.BlockRef, error) {
	return nil, nil
}

// ListRoots reports no roots.
func (s *sessionLookupTestLower) ListRoots(context.Context, string, func(block.NamedRoot) error) error {
	return nil
}

// SetRoots stores the entries and refuses a root that would hold a block:
// this store holds no roots.
func (s *sessionLookupTestLower) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	return block.SetRootsUnheld(ctx, s, entries, roots)
}

func (s *sessionLookupTestLower) GetHashType() hash.HashType {
	return hash.HashType_HashType_SHA256
}
func (s *sessionLookupTestLower) GetSupportedFeatures() block.StoreFeature { return 0 }
func (s *sessionLookupTestLower) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// PutBlock stores a forced reference and reports the cache fill after writing.
func (s *sessionLookupTestLower) PutBlock(_ context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	// Reject writes that the test source cannot store.
	if !s.writable {
		return nil, false, block_store.ErrReadOnly
	}
	ref := opts.GetForceBlockRef()
	if ref == nil {
		return nil, false, block_store.ErrReadOnly
	}

	// Publish the cached bytes before reporting completion to the test.
	s.mtx.Lock()
	if s.blocks == nil {
		s.blocks = make(map[string][]byte)
	}
	s.blocks[ref.MarshalString()] = append([]byte(nil), data...)
	s.putCalls.Add(1)
	s.mtx.Unlock()
	if s.putDone != nil {
		s.putDone <- struct{}{}
	}
	return ref, true, nil
}

func (s *sessionLookupTestLower) PutBlockBatch(context.Context, []*block.PutBatchEntry) ([]bool, error) {
	return nil, block_store.ErrReadOnly
}

func (s *sessionLookupTestLower) RmBlock(context.Context, *block.BlockRef) error {
	return block_store.ErrReadOnly
}
func (s *sessionLookupTestLower) Sync(context.Context) (bool, error) { return true, nil }

// GetBlock records a source read and returns any cached bytes.
func (s *sessionLookupTestLower) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Let demand tests hold the lower read while inspecting telemetry.
	if s.beforeGet != nil {
		s.beforeGet()
	}
	s.getCalls.Add(1)

	// Fail the read when the fake models a broken source.
	if s.getErr != nil {
		return nil, false, s.getErr
	}

	// Wait for a peer that never connects only under a waiting read.
	if s.noPeer {
		if !block.IsWaitingRead(ctx) {
			return nil, false, &block.UnavailableError{Ref: ref, Cause: errors.New("no peer session")}
		}
		<-ctx.Done()
		return nil, false, ctx.Err()
	}

	// Read the map while excluding a concurrent background cache fill.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	var data []byte
	if s.blocks != nil {
		data = s.blocks[ref.MarshalString()]
	} else {
		data = s.data
	}
	if len(data) == 0 {
		return nil, false, nil
	}
	return data, true, nil
}

// GetStoredBlock serves blocks as leaves when refsKnown is set, and otherwise
// without refs like a byte-only store.
func (s *sessionLookupTestLower) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	stored, err := block.GetBlockWithoutRefs(ctx, s, ref)
	if stored != nil {
		stored.RefsSource = block.AssertedIf(s.refsKnown)
	}
	return stored, err
}

func (s *sessionLookupTestLower) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	_, found, err := s.GetBlock(ctx, ref)
	return found, err
}

func (s *sessionLookupTestLower) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	out := make([]bool, len(refs))
	for i, ref := range refs {
		found, err := s.GetBlockExists(ctx, ref)
		if err != nil {
			return nil, err
		}
		out[i] = found
	}
	return out, nil
}

func (s *sessionLookupTestLower) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	data, found, err := s.GetBlock(ctx, ref)
	if err != nil || !found {
		return nil, err
	}
	return &block.BlockStat{Ref: ref, Size: int64(len(data))}, nil
}

var _ block.StoreOps = (*sessionLookupTestLower)(nil)

// newProductionSessionStore composes the production read layers over the test stores.
func newProductionSessionStore(
	account *ProviderAccount,
	id string,
	direct, cache, cloud *sessionLookupTestLower,
) (*sessionBlockStore, error) {
	// Track the source of reads through each test store.
	cacheOwner := &sourceTrackingStore{
		StoreOps:   cache,
		telemetry:  &account.syncTelemetry,
		bstoreID:   id,
		source:     SyncTelemetryBlockSourceDirect,
		upperCache: true,
	}
	directOwner := &sourceTrackingStore{
		StoreOps:       direct,
		telemetry:      &account.syncTelemetry,
		bstoreID:       id,
		source:         SyncTelemetryBlockSourceDirect,
		demandStarted:  func() { account.directDemandStarted(id) },
		demandFinished: func() { account.directDemandFinished(id) },
	}
	cloudOwner := &sourceTrackingStore{
		StoreOps:  cloud,
		telemetry: &account.syncTelemetry,
		bstoreID:  id,
		source:    SyncTelemetryBlockSourceCloud,
	}

	// Compose the account cache and Cloud fallback with the direct Session route.
	accountStore := &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore(id, cache)},
		cacheStore:      cacheOwner,
		peerFills:       cacheOwner,
		cloudStore:      cloudOwner,
	}
	store, err := accountStore.newSessionBlockStore(func() block.StoreOps {
		return directOwner
	})
	if err != nil {
		return nil, err
	}
	return store.(*sessionBlockStore), nil
}

func telemetryStore(t *testing.T, account *ProviderAccount, id string) SyncTelemetryBlockStoreSnapshot {
	t.Helper()
	for _, store := range account.GetSyncTelemetrySnapshot().BlockStores {
		if store.BlockStoreID == id {
			return store
		}
	}
	t.Fatalf("missing telemetry store %q", id)
	return SyncTelemetryBlockStoreSnapshot{}
}

// TestSessionDirectLookupRoutesPerChildAndFallsBackOnce checks each session's
// cache, direct and fallback routes, including asynchronous direct cache fills.
func TestSessionDirectLookupRoutesPerChildAndFallsBackOnce(t *testing.T) {
	// Run independently from the other provider routing fixtures.
	t.Parallel()

	// Build references shared by the two independent session pipelines.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	refCache, err := block.BuildBlockRef([]byte("cache"), nil)
	if err != nil {
		t.Fatal(err)
	}
	refDirect, err := block.BuildBlockRef([]byte("direct"), nil)
	if err != nil {
		t.Fatal(err)
	}
	refFallback, err := block.BuildBlockRef([]byte("fallback"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Give each session its own cache and direct source for the shared ref.
	direct1 := &sessionLookupTestLower{
		blocks:    map[string][]byte{refDirect.MarshalString(): []byte("session-one")},
		refsKnown: true,
	}
	direct2 := &sessionLookupTestLower{
		blocks:    map[string][]byte{refDirect.MarshalString(): []byte("session-two")},
		refsKnown: true,
	}

	// Keep each local cache and Cloud fallback separate from its direct source.
	cache1 := &sessionLookupTestLower{
		blocks:   map[string][]byte{refCache.MarshalString(): []byte("cached-one")},
		writable: true,
		putDone:  make(chan struct{}, 1),
	}
	cloud1 := &sessionLookupTestLower{
		blocks: map[string][]byte{refFallback.MarshalString(): []byte("cloud-one")},
	}
	cache2 := &sessionLookupTestLower{blocks: map[string][]byte{}, writable: true, putDone: make(chan struct{}, 1)}
	cloud2 := &sessionLookupTestLower{blocks: map[string][]byte{}}

	// Compose the production session stores with the routing test sources.
	account := &ProviderAccount{}
	store1, err := newProductionSessionStore(account, "session-one", direct1, cache1, cloud1)
	if err != nil {
		t.Fatal(err)
	}
	store2, err := newProductionSessionStore(account, "session-two", direct2, cache2, cloud2)
	if err != nil {
		t.Fatal(err)
	}

	// A local cache hit avoids both network sources.
	data, found, err := store1.GetBlock(ctx, refCache)
	if err != nil || !found || string(data) != "cached-one" {
		t.Fatalf("local cache read = %q/%v/%v", data, found, err)
	}
	if direct1.getCalls.Load() != 0 || cloud1.getCalls.Load() != 0 {
		t.Fatalf("local cache hit touched DEX/Cloud: %d/%d", direct1.getCalls.Load(), cloud1.getCalls.Load())
	}

	// Wait for the direct hit's background cache fill before reading it again.
	data, found, err = store1.GetBlock(ctx, refDirect)
	if err != nil || !found || string(data) != "session-one" {
		t.Fatalf("session one direct read = %q/%v/%v", data, found, err)
	}
	select {
	case <-cache1.putDone:
	case <-ctx.Done():
		t.Fatal("session one cache fill did not finish")
	}
	if direct1.getCalls.Load() != 1 || cloud1.getCalls.Load() != 0 || cache1.putCalls.Load() != 1 {
		t.Fatalf("direct hit calls = dex %d/cloud %d/cache puts %d, want 1/0/1", direct1.getCalls.Load(), cloud1.getCalls.Load(), cache1.putCalls.Load())
	}
	data, found, err = store1.GetBlock(ctx, refDirect)
	if err != nil || !found || string(data) != "session-one" {
		t.Fatalf("session one cached direct read = %q/%v/%v", data, found, err)
	}
	if direct1.getCalls.Load() != 1 || cloud1.getCalls.Load() != 0 {
		t.Fatalf("cached direct read touched DEX/Cloud: %d/%d", direct1.getCalls.Load(), cloud1.getCalls.Load())
	}

	// A direct miss falls back to Cloud exactly once.
	data, found, err = store1.GetBlock(ctx, refFallback)
	if err != nil || !found || string(data) != "cloud-one" {
		t.Fatalf("Cloud fallback read = %q/%v/%v", data, found, err)
	}
	if direct1.getCalls.Load() != 2 || cloud1.getCalls.Load() != 1 {
		t.Fatalf("fallback calls = dex %d/cloud %d, want 2/1", direct1.getCalls.Load(), cloud1.getCalls.Load())
	}

	// The second session fills and reads its own cache for the same reference.
	data, found, err = store2.GetBlock(ctx, refDirect)
	if err != nil || !found || string(data) != "session-two" {
		t.Fatalf("session two direct read = %q/%v/%v", data, found, err)
	}
	select {
	case <-cache2.putDone:
	case <-ctx.Done():
		t.Fatal("session two cache fill did not finish")
	}
	data, found, err = store2.GetBlock(ctx, refDirect)
	if err != nil || !found || string(data) != "session-two" {
		t.Fatalf("session two cached direct read = %q/%v/%v", data, found, err)
	}
	if direct2.getCalls.Load() != 1 || cloud2.getCalls.Load() != 0 {
		t.Fatalf("session two cache routing = dex %d/cloud %d, want 1/0", direct2.getCalls.Load(), cloud2.getCalls.Load())
	}

	// Attribute the cache, direct and Cloud hits to their owning sessions.
	one := telemetryStore(t, account, "session-one")
	if one.DirectHitCount != 1 || one.CloudHitCount != 1 || one.CacheHitCount != 2 {
		t.Fatalf("session one telemetry = %+v, want direct=1 cloud=1 cache=2", one)
	}
	two := telemetryStore(t, account, "session-two")
	if two.DirectHitCount != 1 || two.CloudHitCount != 0 || two.CacheHitCount != 1 {
		t.Fatalf("session two telemetry = %+v, want direct=1 cloud=0 cache=1", two)
	}
}

// TestSessionReadWithoutPeerAsksCloud checks that a cache miss with no peer
// session reads Cloud at once instead of waiting for a peer, and that a block
// Cloud lacks is reported unavailable rather than missing.
func TestSessionReadWithoutPeerAsksCloud(t *testing.T) {
	t.Parallel()

	// Hold one block in Cloud only, with no peer to ask.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	refCloud, err := block.BuildBlockRef([]byte("cloud"), nil)
	if err != nil {
		t.Fatal(err)
	}
	refAbsent, err := block.BuildBlockRef([]byte("absent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	direct := &sessionLookupTestLower{blocks: map[string][]byte{}, noPeer: true}
	cache := &sessionLookupTestLower{blocks: map[string][]byte{}, writable: true}
	cloud := &sessionLookupTestLower{
		blocks: map[string][]byte{refCloud.MarshalString(): []byte("cloud-only")},
	}
	store, err := newProductionSessionStore(&ProviderAccount{}, "no-peer", direct, cache, cloud)
	if err != nil {
		t.Fatal(err)
	}

	// The miss reaches Cloud without waiting for a peer.
	data, found, err := store.GetBlock(ctx, refCloud)
	if err != nil || !found || string(data) != "cloud-only" {
		t.Fatalf("no-peer read = %q/%v/%v, want the Cloud block", data, found, err)
	}
	if direct.getCalls.Load() != 1 || cloud.getCalls.Load() != 1 {
		t.Fatalf("no-peer read calls = dex %d/cloud %d, want 1/1", direct.getCalls.Load(), cloud.getCalls.Load())
	}

	// A block Cloud lacks is unavailable at once, naming the block.
	_, found, err = store.GetBlock(ctx, refAbsent)
	if found || !errors.Is(err, block.ErrUnavailable) || !block.UnavailableRef(err).EqualsRef(refAbsent) {
		t.Fatalf("no-peer read of an absent block = %v/%v, want unavailable %v", found, err, refAbsent)
	}

	// A waiting read of a block Cloud lacks waits for a peer until it ends.
	waitCtx, waitCancel := context.WithTimeout(block.WithWaitingRead(ctx), 50*time.Millisecond)
	_, found, err = store.GetBlock(waitCtx, refAbsent)
	waitCancel()
	if found || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting no-peer read of an absent block = %v/%v, want the read's deadline", found, err)
	}
	if ctx.Err() != nil {
		t.Fatal("no-peer reads waited for the test deadline")
	}
}

// TestSessionReadCombinesDEXAndCloud checks that neither source hides the
// other: Cloud serves a block DEX failed to, and a read neither serves reports
// a failure first, then unavailable, then not found.
func TestSessionReadCombinesDEXAndCloud(t *testing.T) {
	// Run independently from the other provider routing fixtures.
	t.Parallel()

	// Build the block both sources are asked for, and two distinct failures.
	data := []byte("combined")
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	dexFail := errors.New("dex exchange failed")
	cloudFail := errors.New("cloud read failed")

	// Describe each DEX answer and Cloud answer with the read's outcome.
	cases := []struct {
		name      string
		dexNoPeer bool
		dexErr    error
		cloudHas  bool
		cloudErr  error
		want      []error
		found     bool
	}{
		{name: "dex failed, cloud hit", dexErr: dexFail, cloudHas: true, found: true},
		{name: "dex unavailable, cloud hit", dexNoPeer: true, cloudHas: true, found: true},
		{name: "dex failed, cloud miss", dexErr: dexFail, want: []error{dexFail}},
		{name: "dex unavailable, cloud miss", dexNoPeer: true, want: []error{block.ErrUnavailable}},
		{name: "dex unavailable, cloud failed", dexNoPeer: true, cloudErr: cloudFail, want: []error{cloudFail}},
		{name: "dex failed, cloud failed", dexErr: dexFail, cloudErr: cloudFail, want: []error{dexFail, cloudFail}},
		{name: "dex miss, cloud not found", cloudErr: block.ErrNotFound, want: []error{block.ErrNotFound}},
		{name: "dex miss, cloud miss"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Compose the production Session read chain over the case's sources.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			direct := &sessionLookupTestLower{blocks: map[string][]byte{}, noPeer: tc.dexNoPeer, getErr: tc.dexErr}
			cache := &sessionLookupTestLower{blocks: map[string][]byte{}, writable: true}
			cloud := &sessionLookupTestLower{blocks: map[string][]byte{}, getErr: tc.cloudErr}
			if tc.cloudHas {
				cloud.blocks[ref.MarshalString()] = data
			}
			store, err := newProductionSessionStore(&ProviderAccount{}, "combine", direct, cache, cloud)
			if err != nil {
				t.Fatal(err)
			}

			// Read the block once and compare the outcome with the case.
			got, found, err := store.GetBlock(ctx, ref)
			if found != tc.found || (tc.found && string(got) != string(data)) {
				t.Fatalf("read = %q/%v/%v, want found %v", got, found, err, tc.found)
			}
			if len(tc.want) == 0 && err != nil {
				t.Fatalf("read error = %v, want none", err)
			}
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Fatalf("read error = %v, want %v", err, want)
				}
			}

			// Ask each source once: a failed or unavailable DEX read must not
			// repeat Cloud below the direct store.
			if direct.getCalls.Load() != 1 || cloud.getCalls.Load() != 1 {
				t.Fatalf("read calls = dex %d/cloud %d, want 1/1", direct.getCalls.Load(), cloud.getCalls.Load())
			}
		})
	}
}

func TestSessionDirectLookupTracksActiveDemand(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	account := &ProviderAccount{}
	owner := &account.transportComposition
	owner.init(account)
	state := newTransportCompositionSession()
	state.snapshot = TransportCompositionSnapshot{
		DirectP2PEnabled: true,
		P2PState:         TransportCompositionP2PStateIdle,
		ActivePeerCount:  1,
	}
	owner.mtx.Lock()
	owner.sessions["session"] = state
	owner.mtx.Unlock()

	data := []byte("active direct")
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	direct := &sessionLookupTestLower{
		blocks: map[string][]byte{ref.MarshalString(): data},
		beforeGet: func() {
			close(started)
			<-release
		},
	}
	cache := &sessionLookupTestLower{writable: true}
	cloud := &sessionLookupTestLower{}
	store, err := newProductionSessionStore(account, "session", direct, cache, cloud)
	if err != nil {
		t.Fatal(err)
	}

	resultCh := make(chan struct {
		data  []byte
		found bool
		err   error
	}, 1)
	go func() {
		got, found, getErr := store.GetBlock(ctx, ref)
		resultCh <- struct {
			data  []byte
			found bool
			err   error
		}{data: got, found: found, err: getErr}
	}()

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("direct lookup did not start")
	}
	snapshot, _ := account.GetTransportCompositionSnapshotWithWait("session")
	if snapshot.P2PState != TransportCompositionP2PStateActive {
		t.Fatalf("demand state while reading = %v, want active", snapshot.P2PState)
	}
	close(release)

	select {
	case result := <-resultCh:
		if result.err != nil || !result.found || string(result.data) != string(data) {
			t.Fatalf("direct lookup = %q/%v/%v", result.data, result.found, result.err)
		}
	case <-ctx.Done():
		t.Fatal("direct lookup did not finish")
	}
	snapshot, _ = account.GetTransportCompositionSnapshotWithWait("session")
	if snapshot.P2PState != TransportCompositionP2PStateIdle {
		t.Fatalf("demand state after reading = %v, want idle", snapshot.P2PState)
	}
}

// TestSessionFacadeMountDisabledThenEnablesDirectRoute checks that an existing facade sees a newly enabled route.
func TestSessionFacadeMountDisabledThenEnablesDirectRoute(t *testing.T) {
	// Mount the SharedObject facade before a direct route exists.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refDirect, err := block.BuildBlockRef([]byte("disabled-direct"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                "object",
			ProviderId:        "spacewave",
			ProviderAccountId: "account",
		},
		BlockStoreId: "store",
	}
	cache := &sessionLookupTestLower{blocks: map[string][]byte{}, writable: true}
	cloud := &sessionLookupTestLower{blocks: map[string][]byte{}}
	direct := &sessionLookupTestLower{
		blocks: map[string][]byte{refDirect.MarshalString(): []byte("enabled-direct")},
	}
	account := &ProviderAccount{
		accountID: "account",
		le:        logrus.NewEntry(logrus.New()),
		p2pSyncs:  make(map[string]*p2pSyncState),
	}
	cacheOwner := &sourceTrackingStore{
		StoreOps:   cache,
		telemetry:  &account.syncTelemetry,
		bstoreID:   "store",
		source:     SyncTelemetryBlockSourceDirect,
		upperCache: true,
	}
	cloudOwner := &sourceTrackingStore{
		StoreOps:  cloud,
		telemetry: &account.syncTelemetry,
		bstoreID:  "store",
		source:    SyncTelemetryBlockSourceCloud,
	}
	baseStore := &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("store", cache)},
		cacheStore:      cacheOwner,
		peerFills:       cacheOwner,
		cloudStore:      cloudOwner,
	}
	base := &SharedObject{blkStore: baseStore}
	facade, err := account.newSessionSharedObject("A", ref, base)
	if err != nil {
		t.Fatalf("mount while direct disabled: %v", err)
	}

	// Enable the direct route without rebuilding the facade.
	account.p2pSyncMtx.Lock()
	account.p2pSyncs["A"] = &p2pSyncState{
		stores: map[string]block.StoreOps{
			BlockStoreBucketID("account", "store"): direct,
		},
	}
	account.p2pSyncMtx.Unlock()

	// Read through the mounted facade and verify the direct store handled it.
	data, found, err := facade.GetBlockStore().GetBlock(ctx, refDirect)
	if err != nil || !found || string(data) != "enabled-direct" {
		t.Fatalf("enabled direct read on stable facade = %q/%v/%v", data, found, err)
	}
	if direct.getCalls.Load() != 1 {
		t.Fatalf("enabled direct requests = %d, want 1", direct.getCalls.Load())
	}
}

func TestSessionGetBusFallsBackWhenTransportMissing(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dc := directive_controller.NewController(ctx, logrus.NewEntry(logrus.New()))
	parent := bus_inmem.NewBus(dc)
	account := &ProviderAccount{
		p:                 &Provider{b: parent},
		sessionTransports: make(map[string]*sessionTransportState),
	}
	sess := &Session{tkr: &sessionTracker{a: account, id: "A"}}
	if got := sess.GetBus(); got != parent {
		t.Fatalf("Session GetBus without transport = %v, want parent %v", got, parent)
	}
	facade := &sessionSharedObject{account: account, sessionID: "A"}
	if got := facade.GetBus(); got != parent {
		t.Fatalf("facade GetBus without transport = %v, want parent %v", got, parent)
	}
}

var _ sobject.SharedObject = (*sessionSharedObject)(nil)
