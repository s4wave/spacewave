//go:build !js

package harness

// ResolveOptions configures the shared artifact resolution policy.
type ResolveOptions struct {
	// LockDir names the directory holding the resolution lock file.
	LockDir string
	// LockName names the resolution lock file inside LockDir.
	LockName string
	// RequireFresh forces a rebuild instead of reusing a cached generation.
	RequireFresh bool
}
