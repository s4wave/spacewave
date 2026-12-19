package os_sources

// ShadowedAssignment records a lower-priority layer assignment overridden by a
// higher layer.
type ShadowedAssignment struct {
	// Layer names the overridden layer.
	Layer string
	// File is the layer-relative source file path.
	File string
	// Value is the shadowed value or digest.
	Value string
}
