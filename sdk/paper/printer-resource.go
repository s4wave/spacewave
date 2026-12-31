package s4wave_paper

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

// PrinterResource uses the printer of one Printer object.
type PrinterResource struct {
	// printer is the Printer record the resource was opened with.
	printer *Printer
	// machine follows the paths to the printer.
	machine *machine[*paper_printer.Printer]
	// mux dispatches the resource methods.
	mux srpc.Mux
}

// NewPrinterResource serves the Printer at key to a viewer's Session.
func NewPrinterResource(b bus.Bus, ws world.WorldState, sessionPeer peer.ID, key string, printer *Printer) *PrinterResource {
	r := &PrinterResource{printer: printer, machine: &machine[*paper_printer.Printer]{
		b: b, ws: ws, sessionPeer: sessionPeer, key: key, watch: watchPrinter,
	}}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterPrinterResourceService(mux, r)
	})
	return r
}

// GetMux returns the mux of the resource.
func (r *PrinterResource) GetMux() srpc.Mux {
	return r.mux
}

// WatchPrinter reports the Printer with its paths.
func (r *PrinterResource) WatchPrinter(_ *WatchPrinterRequest, strm SRPCPrinterResourceService_WatchPrinterStream) error {
	return r.machine.follow(strm.Context(), (*paper_printer.Printer).GetState, func(paths []*path[*paper_printer.Printer]) error {
		response := &WatchPrinterResponse{Printer: r.printer, Paths: make([]*PrinterPath, 0, len(paths))}
		for _, p := range paths {
			response.Paths = append(response.Paths, &PrinterPath{Path: p.message(), Status: p.status})
		}
		return strm.Send(response)
	})
}

// Print prints one document over the best path that accepts it.
func (r *PrinterResource) Print(strm SRPCPrinterResourceService_PrintStream) error {
	// Read the job before choosing a path, since its format decides.
	first, err := strm.Recv()
	if err != nil {
		return err
	}
	job := first.GetJob().CloneVT()
	if job == nil {
		return errors.New("the first message must contain the job")
	}
	accept := func(status *paper_printer.Printer) error {
		if !status.Accepts(job.GetDocumentFormat()) {
			return errors.Errorf("%s does not accept %s", status.GetIdentity().GetName(), job.GetDocumentFormat())
		}
		return nil
	}

	// Offer the job to each path. The document leaves the caller only once a
	// Device is ready for it.
	return r.machine.use(strm.Context(), (*paper_printer.Printer).GetState, accept,
		func(ctx context.Context, client srpc.Client, equipmentID string) (bool, error) {
			// Name the printer as this Device knows it.
			job.PrinterId = equipmentID
			if err := job.Validate(); err != nil {
				return true, err
			}

			// Send the job alone.
			call, err := paper_printer.NewSRPCPrinterServiceClient(client).Print(ctx)
			if err != nil {
				return false, err
			}
			defer call.Close()
			if err := call.Send(&paper_printer.PrintRequest{Body: &paper_printer.PrintRequest_Job{Job: job}}); err != nil {
				return false, err
			}

			// The first report means that the Device took the job.
			progress, err := call.Recv()
			if err != nil {
				return false, err
			}
			return true, relayPrint(strm, call, progress, job.GetDocumentSize())
		})
}

// relayPrint forwards the document to the Device, then its reports to the
// caller until the job ends. progress is the Device's first report.
func relayPrint(
	strm SRPCPrinterResourceService_PrintStream,
	call paper_printer.SRPCPrinterService_PrintClient,
	progress *paper_printer.PrintProgress,
	size uint64,
) error {
	// Report that the Device is ready, then forward the whole document.
	if err := strm.Send(progress); err != nil {
		return err
	}
	for sent := uint64(0); sent < size; {
		part, err := strm.Recv()
		if err != nil {
			return errors.Wrap(err, "receive the document")
		}
		if err := call.Send(part); err != nil {
			return errors.Wrap(err, "send the document")
		}
		sent += uint64(len(part.GetData()))
	}
	if err := call.CloseSend(); err != nil {
		return err
	}

	// Forward the reports until the job is over.
	for !progress.GetState().IsFinal() {
		var err error
		if progress, err = call.Recv(); err != nil {
			return errors.Wrap(err, "lost touch with the job, which may still print")
		}
		if err := strm.Send(progress); err != nil {
			return err
		}
	}
	return nil
}

// watchPrinter reports the status of one printer of a Device.
func watchPrinter(ctx context.Context, client srpc.Client, equipmentID string, report func(*paper_printer.Printer)) error {
	call, err := paper_printer.NewSRPCPrinterServiceClient(client).
		WatchPrinters(ctx, &paper_printer.WatchPrintersRequest{PrinterId: equipmentID})
	if err != nil {
		return err
	}
	defer call.Close()
	for {
		response, err := call.Recv()
		if err != nil {
			return err
		}
		var status *paper_printer.Printer
		if printers := response.GetPrinters(); len(printers) != 0 {
			status = printers[0]
		}
		report(status)
	}
}

// _ is a type assertion.
var _ SRPCPrinterResourceServiceServer = (*PrinterResource)(nil)
