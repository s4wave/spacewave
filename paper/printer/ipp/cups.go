package paper_printer_ipp

import (
	"context"
	"net"
	"net/http"

	paper_lan "github.com/s4wave/spacewave/paper/lan"
)

// DefaultCUPS is the URL of a computer's own CUPS server.
const DefaultCUPS = "http://localhost:631"

// cupsSockets contains where CUPS listens on macOS and on Linux. The system
// stops an idle CUPS server and starts it again only for a connection to its
// socket, so the TCP port refuses callers while the server sleeps.
var cupsSockets = []string{"/private/var/run/cupsd", "/run/cups/cups.sock"}

// NewCUPSClient returns a client for the computer's own CUPS server.
func NewCUPSClient() *http.Client {
	return newSocketClient(cupsSockets)
}

// newSocketClient returns a client that connects through the first of sockets
// that answers, or else to the address in the URL.
func newSocketClient(sockets []string) *http.Client {
	// Try each socket before the address.
	client := paper_lan.NewHTTPClient()
	transport := client.Transport.(*http.Transport)
	dialTCP := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var dialer net.Dialer
		for _, socket := range sockets {
			if conn, err := dialer.DialContext(ctx, "unix", socket); err == nil {
				return conn, nil
			}
		}
		return dialTCP(ctx, network, addr)
	}
	return client
}
