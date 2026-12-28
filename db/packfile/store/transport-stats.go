package store

// TransportStats describes transport-specific fetch counters.
type TransportStats struct {
	// FullResponseFallbackCount counts responses that fell back to a full read.
	FullResponseFallbackCount uint64
	// FullResponseFallbackBytes counts bytes received in full-response fallbacks.
	FullResponseFallbackBytes int64
	// LastFullResponseFallback is the size in bytes of the latest full-response fallback.
	LastFullResponseFallback int64
}
