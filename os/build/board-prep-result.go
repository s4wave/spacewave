package os_build

// BoardPrepResult reports the staged regular-file input directories,
// deterministic SHA-256 digests, captured overlay symlinks, and download stats.
type BoardPrepResult struct {
	// CfgDir holds buildroot.config (and optional linux.config) for /tmp/in/cfg.
	CfgDir string
	// SkiffOSDir holds rewritten SkiffOS configs, patches, fragments, overlays,
	// and hooks for /tmp/in/skiffos.
	SkiffOSDir string
	// DownloadsDir holds the detached offline tarball cache for /tmp/in/dl.
	DownloadsDir string
	// BuildrootConfigDigest is the SHA-256 hex digest of cfg/buildroot.config.
	BuildrootConfigDigest string
	// SkiffOSDigest is the deterministic SHA-256 hex digest of SkiffOSDir.
	SkiffOSDigest string
	// DownloadsDigest is the deterministic SHA-256 hex digest of DownloadsDir.
	DownloadsDigest string
	// OverlaySymlinks lists every root_overlay symlink restored by pre_build.sh.
	OverlaySymlinks []OverlaySymlink
	// DownloadCount is the number of staged offline download files.
	DownloadCount int
	// DownloadBytes is the total byte size of staged offline download files.
	DownloadBytes int64
}
