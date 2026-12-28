//go:build !js

package entrypoint_browser_bundle

// BuildManifest is the manifest.json structure written alongside index.html.
// The prerender build script reads this to discover asset URLs.
type BuildManifest struct {
	// Entrypoint is the URL of the entrypoint script.
	Entrypoint string `json:"entrypoint"`
	// EntrypointDecompressedSize is the byte size of Entrypoint after HTTP decompression.
	EntrypointDecompressedSize int64 `json:"entrypointDecompressedSize,omitempty"`
	// ServiceWorker is the URL of the service worker script.
	ServiceWorker string `json:"serviceWorker"`
	// SharedWorker is the URL of the shared worker script.
	SharedWorker string `json:"sharedWorker"`
	// Wasm is the URL of the runtime WebAssembly module, if any.
	Wasm string `json:"wasm,omitempty"`
	// OpfsWorker is the URL of the OPFS worker script, if any.
	OpfsWorker string `json:"opfsWorker,omitempty"`
	// RequiredStaticAssets lists the URLs the service worker precaches so the
	// app restarts offline.
	RequiredStaticAssets []string `json:"requiredStaticAssets,omitempty"`
	// CSS lists the stylesheet URLs the document loads.
	CSS []string `json:"css"`
	// AutoStart starts the app without waiting for a user action.
	AutoStart bool `json:"autoStart,omitempty"`
	// DefaultManifestBundle is the first-boot manifest bundle, if any.
	DefaultManifestBundle *DefaultManifestBundle `json:"defaultManifestBundle,omitempty"`
}
