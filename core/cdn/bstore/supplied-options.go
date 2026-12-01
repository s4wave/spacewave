package cdn_bstore

import (
	"net/http"
	"time"

	block_store "github.com/s4wave/spacewave/db/block/store"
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
	// HttpClient overrides the default http.Client for root pointer fetches.
	HttpClient *http.Client
	// PointerTTL is the age at which a read re-fetches the root pointer. Zero
	// falls back to DefaultPointerTTL. Negative disables the re-fetch.
	PointerTTL time.Duration
	// Store serves every block read. Another owner holds the CDN transport,
	// pack readers, and durable writeback behind it.
	Store block_store.Store
}
