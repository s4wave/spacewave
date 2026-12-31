package paper_scanner_escl

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/s4wave/spacewave/net/discovery/dnssd"
	paper_lan "github.com/s4wave/spacewave/paper/lan"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

// serviceType is the DNS-SD type of eSCL scanners.
const serviceType = "_uscan._tcp"

// Directory finds the eSCL scanners on the local network.
type Directory struct {
	// client sends the HTTP requests of every scanner.
	client *http.Client
}

// NewDirectory finds scanners and reaches them through client.
func NewDirectory(client *http.Client) *Directory {
	return &Directory{client: client}
}

// Watch reports the scanners each time one appears, moves or disappears.
func (d *Directory) Watch(ctx context.Context, emit func([]paper_scanner.Driver) error) error {
	return dnssd.Browse(ctx, serviceType, func(services []*dnssd.Service) error {
		scanners := make([]paper_scanner.Driver, 0, len(services))
		for _, service := range services {
			scanners = append(scanners, NewScanner(d.client, service))
		}
		return emit(scanners)
	})
}

// NewScanner returns the scanner that announced a service.
func NewScanner(client *http.Client, service *dnssd.Service) *Scanner {
	// Address the root the scanner names on each of its addresses.
	hostPorts := service.HostPorts()
	roots := make([]string, 0, len(hostPorts))
	for _, hostPort := range hostPorts {
		root := url.URL{Scheme: "http", Host: hostPort, Path: "/" + strings.Trim(service.TXT["rs"], "/")}
		roots = append(roots, strings.TrimSuffix(root.String(), "/"))
	}
	return &Scanner{
		client:   client,
		identity: paper_lan.ServiceIdentity(service),
		roots:    roots,
	}
}

// _ is a type assertion.
var _ paper_scanner.Directory = (*Directory)(nil)
