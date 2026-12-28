//go:build !js

package entrypoint_browser_bundle

// DefaultManifestBundle describes the browser-discoverable manifest bundle
// transport for first-boot range reads.
type DefaultManifestBundle struct {
	// Metadata is the URL of the bundle's range-read metadata.
	Metadata string `json:"metadata"`
	// Pack is the URL of the bundle's packfile.
	Pack string `json:"pack"`
}
