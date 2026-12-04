package cdn_bstore

import (
	"net/http"
	"time"

	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/peer"
)

// SuppliedOptions configure a SuppliedBlockStore.
type SuppliedOptions struct {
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
	// HttpClient overrides the default http.Client for root pointer fetches.
	HttpClient *http.Client
	// PointerTTL is the age at which a read re-fetches the root pointer. Zero
	// falls back to DefaultPointerTTL. Negative disables the re-fetch.
	PointerTTL time.Duration
	// PointerStore optionally persists the last admitted root pointer, so the
	// checkpoint floor survives a restart and refuses a checkpoint older than
	// one this mount read before. Without it, the checkpoint floor lasts only
	// as long as the store. Its pointer sets the floor whoever signed it, so
	// it must be writable only by this reader.
	PointerStore kvtx.Store
	// Store serves every block read. Another owner holds the CDN transport,
	// pack readers, and durable writeback behind it.
	Store block_store.Store
}
