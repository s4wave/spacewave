//go:build !js && !wasip1

package main

import (
	"net"
	"testing"

	"github.com/aperturerobotics/cli"
)

// TestDaemonAPIListensOnLoopbackByDefault checks that the daemon API serves
// only this machine unless the operator names another address.
func TestDaemonAPIListensOnLoopbackByDefault(t *testing.T) {
	// Find the listen address among the daemon's flags.
	var addr string
	for _, flag := range (&daemonArgs{}).BuildFlags() {
		if f, ok := flag.(*cli.StringFlag); ok && f.Name == "api-listen" {
			addr = f.Value
		}
	}

	// Require a loopback host, since an empty host means every interface.
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("api-listen defaults to %q, want a loopback address", addr)
	}
}
