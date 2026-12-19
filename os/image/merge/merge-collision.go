package os_image_merge

// MergeCollision records a path written by more than one package tree during
// ordered bottom-to-top composition.
type MergeCollision struct {
	// Path is the relative slash-separated file path that collided.
	Path string
	// OverriddenTree is the earlier package tree whose entry was shadowed.
	OverriddenTree string
	// WinningTree is the later package tree whose entry took precedence.
	WinningTree string
}
