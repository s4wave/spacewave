//go:build !js

package wasm

import (
	"time"

	"github.com/s4wave/spacewave/net/peer"
)

// PeerWaitTiming records one wait for a browser peer mount observation.
type PeerWaitTiming struct {
	// StartedAt records when the peer wait started.
	StartedAt time.Time
	// CompletedAt records when the peer wait ended.
	CompletedAt time.Time
	// PeerID identifies the awaited browser peer.
	PeerID peer.ID
	// ObservationSequence holds the observed peer sequence number.
	ObservationSequence uint64
	// ObservationAge holds the age of the peer observation when accepted.
	ObservationAge time.Duration
	// Err records the wait error message, if any.
	Err string
}
