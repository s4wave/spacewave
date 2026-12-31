//go:build js

package pipesock

import "net"

// ListenExclusiveUnix is ListenProtectedUnix, which fails without Unix sockets.
func ListenExclusiveUnix(path string) (net.Listener, error) {
	return ListenProtectedUnix(path)
}
