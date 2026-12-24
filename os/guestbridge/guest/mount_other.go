//go:build !linux

package guest

// newMounter returns nil: only a Linux guest can mount a UnixFS tree.
func newMounter() Mounter {
	return nil
}
