package cdn_bstore

import (
	"net/http"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/s4wave/spacewave/net/peer"
)

// DefaultPointerTTL is the fallback TTL for cached root pointers when the
// caller does not override it.
const DefaultPointerTTL = 30 * time.Second

// Options configure a CdnBlockStore.
type Options struct {
	// CdnBaseURL is the public CDN origin (e.g. https://cdn.spacewave.app).
	CdnBaseURL string
	// RootPointerBaseURL optionally serves root.packedmsg from another origin.
	// Empty reads the pointer from CdnBaseURL.
	RootPointerBaseURL string
	// SpaceID is the CDN Space ULID.
	SpaceID string
	// CheckpointSigners are the peers trusted to sign the Space's checkpoints.
	// When set, a root pointer is read only if one of them signed its
	// checkpoint and its height is not behind one already read (PointerTrust).
	// Empty reads every pointer unverified.
	CheckpointSigners []peer.ID
	// HttpClient overrides the default http.Client.
	HttpClient *http.Client
	// PointerTTL is the cache TTL for the decoded root pointer. Zero falls
	// back to DefaultPointerTTL. Negative disables the TTL (pointer is cached
	// until explicitly invalidated).
	PointerTTL time.Duration
	// RangeCacheMaxBytes bounds resident pack spans. Zero uses the default.
	// A negative value disables eviction.
	RangeCacheMaxBytes int64
	// IndexCache optionally persists raw packfile index tails across restarts.
	IndexCache packfile_store.IndexCache
	// PointerStore optionally persists the last fetched root pointer, so cached
	// blocks of its manifest stay readable while the CDN is unreachable. Under
	// a pointer trust it is trusted like the block cache beside it: its
	// pointer sets the checkpoint floor and is served when a fetch fails,
	// whoever signed it, so it must be writable only by this reader.
	PointerStore kvtx.Store
	// Grants reads a private Space: each pack read goes to the current
	// grant's pack base with its authorization, and a fresh grant is asked
	// for before the current one expires. CdnBaseURL then serves only the
	// root pointer, when RootPointerBaseURL is empty. Nil reads packs
	// anonymously from CdnBaseURL.
	Grants GrantSource
}

// PackIndexObjectStoreID returns the stable metadata ObjectStore ID for a CDN
// Space's durable packfile index cache.
func PackIndexObjectStoreID(spaceID string) string {
	return "cdn/" + spaceID + "/pack-index"
}

// PointerObjectStoreID returns the object store ID that keeps a supplied
// reader's last admitted root pointer for spaceID.
func PointerObjectStoreID(spaceID string) string {
	return "cdn/" + spaceID + "/pointer"
}
