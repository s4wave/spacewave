package os_build_showinfo

// DownloadSource describes one downloadable archive and its mirror URIs from show-info.
type DownloadSource struct {
	// Source is the archive filename downloaded by Buildroot.
	Source string
	// URIs lists the download URLs configured for Source.
	URIs []string
}
