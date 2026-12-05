//go:build !js

package releasewasm

import (
	"net/http"
	"os"
	"sync"
	"sync/atomic"
)

// Environment naming an older release served first on the same origin.
const (
	releaseUpgradeFromDistEnv      = "E2E_RELEASE_WASM_UPGRADE_FROM_DIST"
	releaseUpgradeFromPrerenderEnv = "E2E_RELEASE_WASM_UPGRADE_FROM_PRERENDER"
)

// releaseUpgradeSwap serves the older release until serveNew, then this
// checkout's release, and records the paths the newer release served.
type releaseUpgradeSwap struct {
	older, newer http.Handler
	useNew       atomic.Bool
	mu           sync.Mutex
	served       map[string]int
}

// newReleaseUpgradeSwap returns nil unless the older release is configured.
func newReleaseUpgradeSwap(newer http.Handler, baseURL string) *releaseUpgradeSwap {
	dist := os.Getenv(releaseUpgradeFromDistEnv)
	if dist == "" {
		return nil
	}
	return &releaseUpgradeSwap{
		older:  releaseHandler(dist, os.Getenv(releaseUpgradeFromPrerenderEnv), baseURL),
		newer:  newer,
		served: make(map[string]int),
	}
}

// ServeHTTP dispatches to the selected release.
func (s *releaseUpgradeSwap) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	// Serve the older release until the switch.
	if !s.useNew.Load() {
		s.older.ServeHTTP(rw, req)
		return
	}

	// Count the newer release's paths.
	s.mu.Lock()
	s.served[req.URL.Path]++
	s.mu.Unlock()

	// Serve the newer bytes even to a browser revalidating an older copy. The
	// file servers validate by modification time, and the newer release's
	// files can predate the older's, as when CI unpacks the older release
	// last, so a revalidated route or release descriptor would answer 304 and
	// the browser would keep the older release. A production host's
	// validators follow content, which a full response here stands in for.
	req.Header.Del("If-Modified-Since")
	req.Header.Del("If-None-Match")
	s.newer.ServeHTTP(rw, req)
}

// serveNew switches the origin to the newer release.
func (s *releaseUpgradeSwap) serveNew() { s.useNew.Store(true) }

// servedCount returns how many times the newer release served path.
func (s *releaseUpgradeSwap) servedCount(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.served[path]
}
