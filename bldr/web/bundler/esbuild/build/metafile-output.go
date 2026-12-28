package bldr_web_bundler_esbuild_build

// EsbuildMetaFileOutput describes one output file in an esbuild metafile.
type EsbuildMetaFileOutput struct {
	// Bytes is the output file size in bytes.
	Bytes int `json:"bytes"`
	// EntryPoint is the source entrypoint path for this output, if any.
	EntryPoint string `json:"entryPoint"`
	// CssBundle is the companion CSS bundle path, if any.
	CssBundle string `json:"cssBundle"`
}
