package os_build_showinfo

// DownloadRequirement identifies one external source archive needed for a package.
type DownloadRequirement struct {
	// Package is the package name requiring this download.
	Package string
	// Source is the archive filename to download.
	Source string
	// URIs lists the configured download mirrors for Source.
	URIs []string
	// HasHashFile reports whether the package declares at least one Buildroot hash file.
	HasHashFile bool
}
