package os_build_showinfo

// CachedArtifact describes a reusable package output stored in the Forge cache.
type CachedArtifact struct {
	// ReuseKey is the package reuse key that produced this cached artifact.
	ReuseKey string
	// TaskKey is the Forge task identifier that produced this artifact.
	TaskKey string
	// OutputRootRef is the UnixFS root reference for the cached output tree.
	OutputRootRef string
	// OutputDigest is the content digest of the cached output tree.
	OutputDigest string
}
