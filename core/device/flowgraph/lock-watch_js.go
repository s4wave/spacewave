//go:build js

package device_flowgraph

import "context"

// watchDesktopLockFile is a no-op on browser/WASM targets without host filesystems.
func (r *Reconciler) watchDesktopLockFile(_ context.Context) error {
	return nil
}
