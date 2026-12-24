//go:build !linux

package main

// mountProc does nothing, because only Linux has PID namespaces.
func mountProc() error {
	return nil
}
