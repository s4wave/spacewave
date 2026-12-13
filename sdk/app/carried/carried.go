// Package carried embeds the pre-bundled carried SDK modules (zod,
// spacewave/app, and spacewave/app/plugin) compiled into two-file Space apps
// without network fetches or disk writes.
package carried

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"maps"
)

//go:embed zod.mjs app.mjs plugin.mjs plugin-entrypoint.mjs
var bundleFS embed.FS

// carriedPaths maps each carried bare import specifier to its embedded file.
var carriedPaths = []struct {
	specifier string
	file      string
}{
	{specifier: "@aptre/bldr/plugin-entrypoint", file: "plugin-entrypoint.mjs"},
	{specifier: "spacewave/app", file: "app.mjs"},
	{specifier: "spacewave/app/plugin", file: "plugin.mjs"},
	{specifier: "zod", file: "zod.mjs"},
}

var (
	cachedModules  map[string][]byte
	cachedRevision string
)

func init() {
	// Load all embedded carried bundles once and hash them in deterministic order.
	cachedModules = make(map[string][]byte, len(carriedPaths))
	hash := sha256.New()
	for _, entry := range carriedPaths {
		data, err := bundleFS.ReadFile(entry.file)
		if err != nil {
			panic("missing carried sdk bundle " + entry.file + ": " + err.Error())
		}
		cachedModules[entry.specifier] = data
		_, _ = hash.Write([]byte(entry.specifier))
		_, _ = hash.Write([]byte{0})
		_, _ = hash.Write(data)
		_, _ = hash.Write([]byte{0})
	}
	cachedRevision = hex.EncodeToString(hash.Sum(nil))
}

// Modules returns a copy of the carried bare-import bundles keyed by specifier.
func Modules() map[string][]byte {
	return maps.Clone(cachedModules)
}

// Revision returns the SHA-256 hex digest of the carried SDK bundles.
func Revision() string {
	return cachedRevision
}
