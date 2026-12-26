//go:build !windows

package device_reclaim

import "os"

// syncDir makes the renames in dir durable on the drive.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
