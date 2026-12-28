//go:build !js

package entrypoint_browser_bundle

// RendererResult contains normalized renderer provenance and outputs.
type RendererResult struct {
	// InputFiles lists input files consumed by the renderer build.
	InputFiles []string
	// OutputFiles lists output files emitted by the renderer build.
	OutputFiles []string
	// CSSPaths lists emitted CSS bundle paths.
	CSSPaths []string
	// JSPath is the emitted JavaScript entrypoint path.
	JSPath string
}
