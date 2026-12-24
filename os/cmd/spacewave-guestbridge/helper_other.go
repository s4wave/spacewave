//go:build !linux

package main

// runMountHelper reports false: only Linux has a mount helper.
func runMountHelper() bool {
	return false
}
