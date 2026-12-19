package os_sources

// LicenseRecord records the license declaration for one resolved package.
type LicenseRecord struct {
	// Package is the package identifier.
	Package string
	// Version is the resolved package version.
	Version string
	// Expression is the SPDX or distribution license expression.
	Expression string
	// LicenseFiles lists staged copyright or license file paths inside the root.
	LicenseFiles []string
}
