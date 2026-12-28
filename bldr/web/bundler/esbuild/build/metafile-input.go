package bldr_web_bundler_esbuild_build

// EsbuildMetafileInput describes one input file in an esbuild metafile.
type EsbuildMetafileInput struct {
	// Bytes is the input file size in bytes.
	Bytes int `json:"bytes"`
}
