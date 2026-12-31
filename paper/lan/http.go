// Package paper_lan reaches printers and scanners on the local network.
package paper_lan

import "net/http"

// NewHTTPClient returns a client for equipment on the local network. It uses
// no proxy and follows no redirect, so a request reaches only the address the
// Directory found.
func NewHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
