package bldr_manifest_trust

// Root is a plugin ID paired with a manifest root, the b58 hash of the
// manifest's root block as it appears in a pinned asset path.
type Root struct {
	// PluginID is the plugin the manifest declares.
	PluginID string
	// ManifestRoot is the manifest root block hash.
	ManifestRoot string
}
