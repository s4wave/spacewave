package provider_spacewave

import (
	"context"
	stderrors "errors"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
)

// sessionSharedObject is a shallow per-Session facade over one account-owned
// SharedObject. Reads use the Session child bus. State and identity remain on
// the account-owned object.
type sessionSharedObject struct {
	*SharedObject
	account      *ProviderAccount
	sessionID    string
	sessionStore bstore.BlockStore
}

// GetBus returns the Session child bus that serves this facade's reads.
func (s *sessionSharedObject) GetBus() bus.Bus {
	return s.account.getSessionBusForSession(s.sessionID)
}

// GetBlockStore returns the Session read view over the account block store.
func (s *sessionSharedObject) GetBlockStore() bstore.BlockStore { return s.sessionStore }

// sessionSharedObjectMountController owns MountSharedObject only on one
// Session child bus. The transport bridge excludes this exact directive, so a
// child request cannot also resolve the account's generic parent value.
type sessionSharedObjectMountController struct {
	account   *ProviderAccount
	sessionID string
}

// GetControllerInfo returns the controller info scoped to the Session.
func (c *sessionSharedObjectMountController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		"spacewave/session-shared-object-mount/"+c.sessionID,
		controller.MustParseVersion("0.0.1"),
		"session-scoped shared object mount facade",
	)
}

// Execute holds the controller until ctx ends. The controller only resolves
// directives.
func (c *sessionSharedObjectMountController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// HandleDirective resolves MountSharedObject for this account's objects with
// the Session facade.
func (c *sessionSharedObjectMountController) HandleDirective(
	_ context.Context,
	inst directive.Instance,
) ([]directive.Resolver, error) {
	// Accept only MountSharedObject for this provider account.
	dir, ok := inst.GetDirective().(sobject.MountSharedObject)
	if !ok {
		return nil, nil
	}
	ref := dir.MountSharedObjectRef()
	if ref.GetProviderResourceRef().SizeVT() == 0 {
		return nil, nil
	}
	providerRef := ref.GetProviderResourceRef()
	if providerRef.GetProviderAccountId() != c.account.accountID ||
		providerRef.GetProviderId() != c.account.GetProviderID() {
		return nil, nil
	}
	return directive.R(directive.NewAccessResolver(func(
		ctx context.Context,
		released func(),
	) (sobject.MountSharedObjectValue, func(), error) {
		// Mount the account object and wrap it in the Session facade.
		baseValue, baseRelease, err := c.account.MountSharedObject(ctx, ref, released)
		if err != nil {
			return nil, nil, err
		}
		facade, err := c.account.newSessionSharedObject(c.sessionID, ref, baseValue)
		if err != nil {
			baseRelease()
			return nil, nil, err
		}
		return facade, baseRelease, nil
	}), nil)
}

// Close releases nothing: the controller holds no resources.
func (c *sessionSharedObjectMountController) Close() error { return nil }

// newSessionSharedObject composes the account object with its Session read view.
func (a *ProviderAccount) newSessionSharedObject(
	sessionID string,
	ref *sobject.SharedObjectRef,
	baseValue sobject.MountSharedObjectValue,
) (*sessionSharedObject, error) {
	// Require the account-owned object, then compose its Session read view.
	base, ok := baseValue.(*SharedObject)
	if !ok || base == nil {
		return nil, errors.Errorf("unexpected account shared object type %T", baseValue)
	}
	bucketID := BlockStoreBucketID(a.accountID, ref.GetBlockStoreId())
	direct := func() block.StoreOps {
		store := a.getSessionDEXStore(sessionID, bucketID)
		if store == nil {
			return nil
		}
		return &sourceTrackingStore{
			StoreOps:       store,
			telemetry:      &a.syncTelemetry,
			bstoreID:       ref.GetBlockStoreId(),
			source:         SyncTelemetryBlockSourceDirect,
			demandStarted:  func() { a.directDemandStarted(sessionID) },
			demandFinished: func() { a.directDemandFinished(sessionID) },
		}
	}
	facadeStore, err := base.newSessionBlockStore(direct)
	if err != nil {
		return nil, err
	}
	return &sessionSharedObject{
		SharedObject: base,
		account:      a,
		sessionID:    sessionID,
		sessionStore: facadeStore,
	}, nil
}

func (s *SharedObject) newSessionBlockStore(
	direct block_store.StoreSource,
) (bstore.BlockStore, error) {
	baseStore, ok := s.blkStore.(*BlockStore)
	if !ok || baseStore == nil {
		return nil, errors.Errorf("unexpected shared object block store type %T", s.blkStore)
	}
	return baseStore.newSessionBlockStore(direct)
}

func (b *BlockStore) newSessionBlockStore(
	direct block_store.StoreSource,
) (bstore.BlockStore, error) {
	// Refuse a handle without its read owners.
	if b == nil || b.cacheStore == nil || b.peerFills == nil || b.cloudStore == nil {
		return nil, errors.New("account block store read owners are unavailable")
	}

	// Read past the cache from the peers, then Cloud.
	remote := block_store.NewStoreReadThrough(func() block.StoreOps {
		dex := direct()
		if dex == nil {
			return nil
		}
		return &sessionDirectStore{StoreOps: dex, cloud: b.cloudStore}
	}, func() block.StoreOps {
		return b.cloudStore
	}, nil)

	// Fill the cache from either lane. A block a peer served joins the upload
	// queue with its fill, since the cloud may lack it.
	fill := func(ctx context.Context, primary block.StoreOps, ref *block.BlockRef, stored *block.StoredBlock) error {
		if stored.Peer {
			primary = b.peerFills
		}
		return block_store.CacheFill(ctx, primary, ref, stored)
	}
	readStore := block_store.NewStoreReadThrough(func() block.StoreOps {
		return b.cacheStore
	}, func() block.StoreOps {
		return remote
	}, fill)
	return &sessionBlockStore{
		BlockStore: b,
		readStore:  block_store.NewStore(b.GetID(), readStore),
	}, nil
}

// sessionDirectStore is a Session's DEX read view that asks Cloud for a block
// no peer served.
//
// Invariant: a foreground block read never waits for a peer to connect. With
// no peer session, or a member that holds the block offline or whose session
// closed, the solicit store reports a block.UnavailableError at once. A peer
// exchange that failed outright, or
// served bytes that failed verification, does not hide Cloud either. Each way
// the block is then read from Cloud, and the two answers combine as
// combineDirectMiss describes: a Cloud hit serves the read, and a Cloud miss
// returns the DEX error rather than a miss, because no peer answered for the
// block. With a peer session, peers are asked first and a miss they confirm
// falls through to Cloud as before. Only a block.WithWaitingRead read that
// neither served, with Cloud answering a miss, then asks the peers again and
// waits for a member that may hold the block to connect.
// A block a peer served is marked StoredBlock.Peer, so the Session's cache
// fill queues it for upload and the attest gate stays closed until the cloud
// holds it.
type sessionDirectStore struct {
	block.StoreOps
	cloud block.StoreOps
}

// BeginReadOperation scopes both the DEX view and its Cloud fallback.
func (s *sessionDirectStore) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	// Scope the DEX view, then its Cloud fallback.
	dex, releaseDex, err := s.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	cloud, releaseCloud, err := s.cloud.BeginReadOperation(ctx)
	if err != nil {
		releaseDex()
		return nil, nil, err
	}
	return &sessionDirectStore{StoreOps: dex, cloud: cloud}, func() {
		releaseCloud()
		releaseDex()
	}, nil
}

// GetBlock reads the block as GetStoredBlock does.
func (s *sessionDirectStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	stored, err := s.GetStoredBlock(ctx, ref)
	return stored.GetData(), stored != nil, err
}

// GetStoredBlock asks the peers without waiting for one, then Cloud when no
// peer served the block and none confirmed a miss, then, for a waiting read
// Cloud missed, the peers again waiting for a member to connect.
func (s *sessionDirectStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Ask the connected peers, marking a block one served. A confirmed miss
	// falls through to Cloud below this store, and an ended read stops.
	stored, err := s.StoreOps.GetStoredBlock(block.WithoutWaitingRead(ctx), ref)
	if stored != nil {
		return markPeerServed(stored), nil
	}
	if err == nil || ctx.Err() != nil {
		return nil, err
	}

	// Serve the block from Cloud, or report what kept both from serving it.
	stored, cloudErr := s.cloud.GetStoredBlock(ctx, ref)
	if stored != nil {
		return stored, nil
	}
	if ctx.Err() != nil {
		return nil, cloudErr
	}
	if cloudErr != nil || !block.IsWaitingRead(ctx) || !errors.Is(err, block.ErrUnavailable) {
		return nil, combineDirectMiss(err, cloudErr)
	}

	// Wait for a member that may hold the block Cloud lacks.
	stored, err = s.StoreOps.GetStoredBlock(ctx, ref)
	if stored != nil {
		return markPeerServed(stored), nil
	}
	return nil, err
}

// markPeerServed returns a copy of stored marked as served by a peer.
func markPeerServed(stored *block.StoredBlock) *block.StoredBlock {
	served := *stored
	served.Peer = true
	return &served
}

// combineDirectMiss returns the outcome of a read neither DEX nor Cloud served,
// given DEX's error dexErr and Cloud's answer cloudErr, which is nil for a
// miss. A failure comes first, so a caller never retries a broken source as a
// block not here yet, and two failures are joined. Otherwise DEX's unavailable
// answer stands, since a Cloud miss proves nothing about a peer that did not
// answer.
func combineDirectMiss(dexErr, cloudErr error) error {
	// Classify each source's answer.
	failed := func(err error) bool {
		return err != nil && !errors.Is(err, block.ErrUnavailable) && !errors.Is(err, block.ErrNotFound)
	}

	// Report failures first, then DEX's unavailable answer.
	switch {
	case failed(dexErr) && failed(cloudErr):
		return stderrors.Join(dexErr, cloudErr)
	case failed(cloudErr):
		return cloudErr
	}
	return dexErr
}

// GetStoredBlockBatch reads each block through GetStoredBlock, since each peer
// read decides alone whether Cloud serves it.
func (s *sessionDirectStore) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return block.GetStoredBlockEach(ctx, s, refs, fn)
}

// sessionBlockStore keeps writes and durability on the account-owned store
// while routing reads through the Session cache, child DEX, and Cloud stores.
type sessionBlockStore struct {
	*BlockStore
	readStore block_store.Store
}

// BeginReadOperation scopes the Session read pipeline.
func (s *sessionBlockStore) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	ops, release, err := s.readStore.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &sessionBlockStore{
		BlockStore: s.BlockStore,
		readStore:  block_store.NewStore(s.GetID(), ops),
	}, release, nil
}

// GetBlock reads through the Session cache, DEX and Cloud.
func (s *sessionBlockStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	return s.readStore.GetBlock(ctx, ref)
}

// GetStoredBlock forwards to the inner store.
func (s *sessionBlockStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return s.readStore.GetStoredBlock(ctx, ref)
}

// GetBlockExists checks the Session read pipeline.
func (s *sessionBlockStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	return s.readStore.GetBlockExists(ctx, ref)
}

// GetBlockExistsBatch checks the Session read pipeline for each ref.
func (s *sessionBlockStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return s.readStore.GetBlockExistsBatch(ctx, refs)
}

// StatBlock stats a block through the Session read pipeline.
func (s *sessionBlockStore) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	return s.readStore.StatBlock(ctx, ref)
}

// _ is a type assertion
var (
	_ controller.Controller = (*sessionSharedObjectMountController)(nil)
	_ block.StoreOps        = (*sessionDirectStore)(nil)
	_ block_store.Store     = (*sessionBlockStore)(nil)
)
