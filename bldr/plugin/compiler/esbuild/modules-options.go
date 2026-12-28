package esbuild

// ModulesOptions configures optional virtual source files and carried bare imports.
type ModulesOptions struct {
	// VirtualFiles overlays generated source files at clean relative paths.
	VirtualFiles map[string][]byte
	// Carried maps carried bare import specifiers to pre-bundled ESM bytes.
	Carried map[string][]byte
	// CarriedRevision records the SDK revision digest in InputManifest when non-empty.
	CarriedRevision string
	// ExtraProvenance records additional synthetic provenance entries (e.g. style compiler version/theme).
	ExtraProvenance map[string][]byte
}
