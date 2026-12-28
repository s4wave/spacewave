//go:build !js

package bldr_plugin_compiler_go

// ViteDirectiveArgs contains the parsed arguments from a vite directive.
type ViteDirectiveArgs struct {
	// BundleID is the bundle identifier to use for vite.
	BundleID string
	// ViteConfigPaths are the vite config paths options.
	ViteConfigPaths []string
	// EntrypointPath is the entrypoint path for vite.
	EntrypointPath string
	// DisableProjectConfig indicates whether to disable automatic project config detection.
	DisableProjectConfig bool
}
