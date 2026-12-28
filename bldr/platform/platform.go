// Package bldr_platform describes the platforms a Manifest can be built for and
// the deployment targets that expand to them.
//
// A platform ID identifies what a host can run: desktop/GOOS/GOARCH for a
// native executable, web/js/wasm for a browser WebAssembly worker, js for a
// JavaScript module, and cloudflare-workers. A target selects where a build is
// deployed and expands to an ordered list of platform IDs, most preferred
// first: browser prefers web/js/wasm and then js, and desktop prefers the
// current desktop/GOOS/GOARCH and then js. The scheduler uses the same order to
// choose between Manifests of equal revision.
package bldr_platform

import (
	"strings"

	"github.com/pkg/errors"
)

// Platform is the common interface for platform types.
type Platform interface {
	// GetInputPlatformID returns the platform ID used when parsing.
	// If unknown, return the output of GetPlatformID instead.
	GetInputPlatformID() string
	// GetPlatformID converts the platform into a fully qualified platform ID.
	// There should be exactly one representation of the platform ID possible.
	GetPlatformID() string
	// GetBasePlatformID returns the base platform identifier w/o arch specifics.
	// Values: PlatformID_DESKTOP and PlatformID_JS.
	GetBasePlatformID() string
	// GetExecutableExt returns the extension used for executables. May be empty.
	GetExecutableExt() string
}

// ParsePlatform parses the given platform ID.
// Result can be either *NativePlatform or *WebPlatform.
// Returns nil, err if not recognized.
func ParsePlatform(id string) (Platform, error) {
	firstCmp, _, _ := strings.Cut(id, "/")
	switch firstCmp {
	case PlatformID_DESKTOP, PlatformID_WEB:
		return ParseNativePlatform(id)
	case PlatformID_JS:
		return ParseJsPlatform(id)
	case PlatformID_CLOUDFLARE:
		return ParseCloudflarePlatform(id)
	default:
		return nil, errors.Errorf("unknown platform id: %s", id)
	}
}

// OverrideKeys returns the platform IDs that can name a config override for p.
//
// The base platform ID comes before the full one, so applying the overrides in
// order lets the more specific override win.
func OverrideKeys(p Platform) []string {
	// A platform with no variants has the same base and full ID.
	baseID, fullID := p.GetBasePlatformID(), p.GetPlatformID()
	if baseID == fullID {
		return []string{fullID}
	}
	return []string{baseID, fullID}
}

// IsWebPlatform returns true if the platform targets a web browser environment.
// This includes web/js/wasm (WebAssembly in browser) and js (pure JavaScript).
func IsWebPlatform(p Platform) bool {
	if p == nil {
		return false
	}
	if np, ok := p.(*NativePlatform); ok {
		return np.IsWebPlatform()
	}
	if _, ok := p.(*JsPlatform); ok {
		return true
	}
	return false
}

// PreferenceRank orders runnable platforms: native desktop first, then
// JavaScript, then legacy browser platforms. Lower ranks are preferred.
func PreferenceRank(platformID string) int {
	if strings.HasPrefix(platformID, PlatformID_WEB+"/") {
		return 2
	}
	if platformID == PlatformID_JS {
		return 1
	}
	return 0
}
