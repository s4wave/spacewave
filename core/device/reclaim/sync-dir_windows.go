package device_reclaim

// syncDir does nothing: Windows cannot flush a directory handle, and NTFS
// journals its directory entries, so the rename is durable once it returns.
func syncDir(string) error {
	return nil
}
