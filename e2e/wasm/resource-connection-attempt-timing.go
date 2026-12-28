//go:build !js

package wasm

import (
	"time"

	"github.com/s4wave/spacewave/net/peer"
)

// ResourceConnectionAttemptTiming records one Resource SDK connection attempt
// against a browser peer.
type ResourceConnectionAttemptTiming struct {
	// StartedAt records when the connection attempt began.
	StartedAt time.Time
	// CompletedAt records when the connection attempt ended.
	CompletedAt time.Time
	// PeerID identifies the target browser peer.
	PeerID peer.ID
	// Err records the attempt error message, if any.
	Err string
}
