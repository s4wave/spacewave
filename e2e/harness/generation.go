//go:build !js

package harness

// Generation pairs a store-owned immutable publication token with its artifact.
type Generation[A any] struct {
	// Token identifies the immutable publication generation.
	Token string
	// Artifact holds the resolved artifact value.
	Artifact A
}
