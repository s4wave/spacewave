package os_sources

// PackageVersionDiff records one package whose version differs between two
// compared providers.
type PackageVersionDiff struct {
	// Name is the package name.
	Name string
	// LeftVersion is the version in the baseline provider.
	LeftVersion string
	// RightVersion is the version in the candidate provider.
	RightVersion string
}
