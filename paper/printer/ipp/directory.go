package paper_printer_ipp

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/s4wave/spacewave/net/discovery/dnssd"
	"github.com/s4wave/spacewave/paper"
	paper_lan "github.com/s4wave/spacewave/paper/lan"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
)

const (
	// serviceType is the DNS-SD type of IPP printers.
	serviceType = "_ipp._tcp"
	// queuesEvery is how often the CUPS queues are listed again, since a
	// person may add one at any time.
	//
	//gostyle:timer external
	queuesEvery = 15 * time.Second
)

// Directory finds the print queues of the Device's CUPS server and the
// printers on its local network. A printer that has both appears once, as its
// queue, which accepts more formats.
type Directory struct {
	// client sends the HTTP requests of the network's printers.
	client *http.Client
	// cupsClient sends the HTTP requests of the CUPS queues.
	cupsClient *http.Client
	// cups is the URL of the CUPS server.
	cups string
	// browse reports the services on the local network.
	browse func(ctx context.Context, serviceType string, emit func([]*dnssd.Service) error) error
}

// NewDirectory finds the local network's printers through client, and the
// queues of the CUPS server at the URL cups, such as DefaultCUPS, through
// cupsClient. A Device without CUPS finds only the network's printers.
func NewDirectory(client, cupsClient *http.Client, cups string) *Directory {
	return &Directory{client: client, cupsClient: cupsClient, cups: cups, browse: dnssd.Browse}
}

// Watch reports the printers each time a queue or network printer changes.
func (d *Directory) Watch(ctx context.Context, emit func([]paper_printer.Driver) error) error {
	// Browse the network in the background, handing over the newest answer.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	found := make(chan []*dnssd.Service)
	browsed := make(chan error, 1)
	go func() {
		browsed <- d.browse(ctx, serviceType, func(services []*dnssd.Service) error {
			select {
			case found <- services:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()

	// Report the merged list whenever either side changes it.
	ticker := time.NewTicker(queuesEvery) //gostyle:timer external
	defer ticker.Stop()
	queues := d.listQueues(ctx)
	var services []*dnssd.Service
	last := ""
	for {
		printers := d.merge(queues, services)
		if key := printersKey(printers); key != last {
			if err := emit(printers); err != nil {
				return err
			}
			last = key
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-browsed:
			return err
		case services = <-found:
		case <-ticker.C:
			queues = d.listQueues(ctx)
		}
	}
}

// listQueues reads the CUPS queues. It returns none when no CUPS server
// answers, which is normal on a small Device.
func (d *Directory) listQueues(ctx context.Context) []*Printer {
	// Ask the server for the name, address and device of every queue.
	ctx, cancel := context.WithTimeout(ctx, replyTime)
	defer cancel()
	request := newRequest(opCUPSGetPrinters)
	addRequested(request, []string{"printer-name", "printer-info", "device-uri"})
	reply, err := send(ctx, d.cupsClient, d.cups+"/", request, nil, 0)
	if err != nil {
		return nil
	}

	// Address each queue on this server, whatever host name it reports. The
	// first queue of a printer takes the printer's UUID and others their name.
	var queues []*Printer
	taken := make(map[string]struct{})
	for group := range reply.GroupsOf(TagPrinter) {
		name := group.String("printer-name")
		if name == "" {
			continue
		}
		uuid := deviceUUID(group.String("device-uri"))
		if _, ok := taken[uuid]; ok {
			uuid = ""
		}
		taken[uuid] = struct{}{}
		path := "/printers/" + url.PathEscape(name)
		queues = append(queues, &Printer{
			client: d.cupsClient,
			identity: &paper.Identity{
				Id: cmp.Or(uuid, "queue/"+name), Uuid: uuid, Name: cmp.Or(group.String("printer-info"), name),
			},
			endpoints: []string{d.cups + path},
			uri:       "ipp://localhost" + path,
		})
	}
	return queues
}

// merge lists the queues, then the network printers that no queue serves.
func (d *Directory) merge(queues []*Printer, services []*dnssd.Service) []paper_printer.Driver {
	// List every queue.
	printers := make([]paper_printer.Driver, 0, len(queues)+len(services))
	taken := make(map[string]struct{}, len(queues)+len(services))
	for _, queue := range queues {
		taken[queue.ID()] = struct{}{}
		printers = append(printers, queue)
	}

	// Add each other printer once.
	for _, service := range services {
		printer := d.newNetworkPrinter(service)
		if _, ok := taken[printer.ID()]; ok {
			continue
		}
		taken[printer.ID()] = struct{}{}
		printers = append(printers, printer)
	}
	return printers
}

// newNetworkPrinter returns the printer that announced a service.
func (d *Directory) newNetworkPrinter(service *dnssd.Service) *Printer {
	// Address the announced path on each of the printer's addresses.
	path := strings.TrimPrefix(service.TXT["rp"], "/")
	hostPorts := service.HostPorts()
	endpoints := make([]string, 0, len(hostPorts))
	for _, hostPort := range hostPorts {
		endpoints = append(endpoints, (&url.URL{Scheme: "http", Host: hostPort, Path: "/" + path}).String())
	}
	return &Printer{
		client:    d.client,
		identity:  paper_lan.ServiceIdentity(service),
		endpoints: endpoints,
		uri:       (&url.URL{Scheme: "ipp", Host: service.Host, Path: "/" + path}).String(),
	}
}

// deviceUUID returns the printer UUID in a queue's device URI, such as
// "dnssd://Front%20Office._ipp._tcp.local/?uuid=...", or "". It reads only the
// query, since url.Parse refuses a host with an escaped space.
func deviceUUID(deviceURI string) string {
	_, query, _ := strings.Cut(deviceURI, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}
	return paper_lan.NormalizeUUID(values.Get("uuid"))
}

// printersKey joins what identifies and addresses each printer, so an equal
// key means an equal list.
func printersKey(printers []paper_printer.Driver) string {
	var key strings.Builder
	for _, driver := range printers {
		printer := driver.(*Printer)
		for _, part := range append([]string{printer.ID(), printer.identity.GetName(), printer.uri}, printer.endpoints...) {
			key.WriteString(part)
			key.WriteByte(0)
		}
		key.WriteByte('\n')
	}
	return key.String()
}

// _ is a type assertion.
var _ paper_printer.Directory = (*Directory)(nil)
