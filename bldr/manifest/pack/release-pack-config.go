package bldr_manifest_pack

import (
	"io"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// ReleasePackConfig configures the production of a release-encoded pack.
type ReleasePackConfig struct {
	// WorldState receives the encoded blocks and the manifest bundle.
	WorldState world.WorldState
	// Sender is the world operation sender.
	Sender peer.ID
	// BundleKey is the object key of the manifest bundle.
	BundleKey string
	// Sources are the Manifests to pack.
	Sources []ReleaseSource
	// GitSHA is the source revision identity.
	GitSHA string
	// ProducerTarget is the workflow or bldr target name.
	ProducerTarget string
	// CacheSchema is the cache/artifact identity schema.
	CacheSchema string
	// Writer receives the kvfile pack bytes.
	Writer io.Writer
}
