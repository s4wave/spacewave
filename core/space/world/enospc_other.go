//go:build !unix

package space_world

func isNoSpaceError(error) bool {
	return false
}
