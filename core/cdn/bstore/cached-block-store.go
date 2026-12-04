package cdn_bstore

import (
	"context"
	"net/http"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/core/provider/spacewave/packfile/manifest"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/db/kvtx"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/peer"
)

// CachedBlockStoreOptions configure NewCachedBlockStore.
type CachedBlockStoreOptions struct {
	// CdnBaseURL is the public CDN origin (e.g. https://cdn.spacewave.app).
	CdnBaseURL string
	// RootPointerBaseURL optionally serves root.packedmsg from another origin.
	// Empty reads the pointer from CdnBaseURL.
	RootPointerBaseURL string
	// SpaceID is the CDN Space ULID.
	SpaceID string
	// CheckpointSigners are the peers trusted to sign the Space's
	// checkpoints. See Options.
	CheckpointSigners []peer.ID
	// CacheBlockStoreID is the bus block store used for writeback and
	// pack-index persistence. Empty disables the local cache.
	CacheBlockStoreID string
	// PointerTTL is the cache TTL for the decoded root pointer. See Options.
	PointerTTL time.Duration
	// RangeCacheMaxBytes bounds resident pack spans. See Options.
	RangeCacheMaxBytes int64
	// WritebackWindowBytes bounds co-block writeback buffering.
	WritebackWindowBytes int64
	// HttpClient overrides the default http.Client.
	HttpClient *http.Client
	// Grants reads a private Space with grants from this source. See Options.
	Grants GrantSource
	// Release is called when a looked-up cache dependency is disposed while
	// the assembled store is still live. Callers whose store sits under a
	// lifecycle owner pass their invalidation callback here. Callers that
	// own the store for their whole lifetime may leave Release nil. The bus
	// references are still freed by the returned release function.
	Release func()
}

// NewCachedBlockStore assembles a CdnBlockStore with its local cache wiring.
//
// With CacheBlockStoreID set it looks up the writeback block store and the
// durable pack-index object store on the bus, wires both into the CDN store,
// keeps the last fetched root pointer in the pack-index object store, and
// returns a release function that closes the store and frees the bus
// references. On assembly failure every acquired reference is freed before
// the error returns.
func NewCachedBlockStore(ctx context.Context, b bus.Bus, opts CachedBlockStoreOptions) (*CdnBlockStore, func(), error) {
	// Declare the cache and release slots for the bus lookups.
	var indexCache packfile_store.IndexCache
	var pointerStore kvtx.Store
	var cacheStore block_store.LookupBlockStoreValue
	var releaseCache, releaseIndex func()

	// Build a release helper that frees the cache and pack-index bus references.
	releaseRefs := func() {
		if releaseIndex != nil {
			releaseIndex()
		}
		if releaseCache != nil {
			releaseCache()
		}
	}

	// Look up the writeback block store and the durable pack-index object store on the bus.
	if cacheID := opts.CacheBlockStoreID; cacheID != "" {
		var err error
		var cacheRef directive.Reference
		cacheStore, _, cacheRef, err = block_store.ExLookupFirstBlockStore(ctx, b, cacheID, false, opts.Release)
		if err != nil {
			return nil, nil, err
		}
		releaseCache = cacheRef.Release
		objHandle, _, objRef, err := volume.ExBuildObjectStoreAPI(
			ctx,
			b,
			true,
			PackIndexObjectStoreID(opts.SpaceID),
			cacheID,
			opts.Release,
		)
		if err != nil {
			releaseRefs()
			return nil, nil, err
		}
		if objHandle != nil {
			releaseIndex = objRef.Release
			indexCache = manifest.NewIndexCache(objHandle.GetObjectStore())
			pointerStore = objHandle.GetObjectStore()
		}
	}

	// Assemble the CDN block store with the resolved index cache.
	store, err := NewCdnBlockStore(Options{
		CdnBaseURL:         opts.CdnBaseURL,
		RootPointerBaseURL: opts.RootPointerBaseURL,
		SpaceID:            opts.SpaceID,
		CheckpointSigners:  opts.CheckpointSigners,
		HttpClient:         opts.HttpClient,
		PointerTTL:         opts.PointerTTL,
		RangeCacheMaxBytes: opts.RangeCacheMaxBytes,
		IndexCache:         indexCache,
		PointerStore:       pointerStore,
		Grants:             opts.Grants,
	})
	if err != nil {
		releaseRefs()
		return nil, nil, err
	}

	// Attach the writeback store when the cache block store resolved.
	if cacheStore != nil {
		store.SetWriteback(ctx, cacheStore, opts.WritebackWindowBytes)
	}
	return store, func() {
		store.Close()
		releaseRefs()
	}, nil
}
