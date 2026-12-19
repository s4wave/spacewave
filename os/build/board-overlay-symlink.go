package os_build

// OverlaySymlink records one symlink captured from a SkiffOS root_overlay tree
// so pre_build.sh can restore it into TARGET_DIR after UnixFS regular-file
// checkout.
type OverlaySymlink struct {
	// RelPath is the slash-separated path relative to the target rootfs (e.g.
	// "etc/systemd/system/ninfod.service").
	RelPath string
	// Target is the raw symlink target string (e.g. "/dev/null" or
	// "../skiff-init.service").
	Target string
}
