package dex_solicit

// PathClassTransfer counts the payload bytes that crossed one link path
// class, so a surface can show how much traffic stayed local.
type PathClassTransfer struct {
	// UploadedBytes counts block payload bytes sent over the class.
	UploadedBytes uint64
	// DownloadedBytes counts block payload bytes received over the class.
	DownloadedBytes uint64
}
