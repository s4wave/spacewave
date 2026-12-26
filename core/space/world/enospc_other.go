//go:build !unix && !js && !windows

package space_world

// isNoSpaceError returns false: this platform reports no full disk by an error
// number.
func isNoSpaceError(error) bool {
	return false
}
