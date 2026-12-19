package os_build_showinfo

// ActualPackageExecution records what occurred for one package during a build run.
type ActualPackageExecution struct {
	// Name is the package identifier from show-info.
	Name string
	// ReuseKey is the reuse key observed by the executor for this package.
	ReuseKey string
	// Compiled reports whether the package actually ran its compile steps.
	Compiled bool
	// Cached reports whether the package output was satisfied from cache.
	Cached bool
	// Passes is the number of compile passes executed for this package.
	Passes int
	// OutputDigest is the resulting output tree digest produced or reused.
	OutputDigest string
}
