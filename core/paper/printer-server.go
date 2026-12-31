//go:build !js

package core_paper

import (
	"io"
	"os"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/paper"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
)

// printerServer serves the printers of a directory.
type printerServer struct {
	// directory finds the printers.
	directory paper_printer.Directory
}

// WatchPrinters reports printers and their state while the caller listens.
func (s *printerServer) WatchPrinters(
	req *paper_printer.WatchPrintersRequest,
	strm paper_printer.SRPCPrinterService_WatchPrintersStream,
) error {
	return paper.WatchStatus(strm.Context(), s.directory, req.GetPrinterId(), func(printers []*paper_printer.Printer) error {
		return strm.Send(&paper_printer.WatchPrintersResponse{Printers: printers})
	})
}

// Print stores the whole document, then prints it and reports the job.
func (s *printerServer) Print(strm paper_printer.SRPCPrinterService_PrintStream) error {
	// Read the job and find its printer before taking the document.
	first, err := strm.Recv()
	if err != nil {
		return err
	}
	job := first.GetJob()
	if job == nil {
		return errors.New("the first message must contain the job")
	}
	if err := job.Validate(); err != nil {
		return err
	}
	printer, err := paper.Find(strm.Context(), s.directory, job.GetPrinterId())
	if err != nil {
		return errors.Wrap(err, "printer")
	}

	// Refuse a document the printer would print as pages of raw text.
	status := printer.ReadStatus(strm.Context())
	if status.GetState() == paper.State_STATE_UNREACHABLE {
		return errors.Errorf("the printer does not answer: %s", status.GetDetail())
	}
	if !status.Accepts(job.GetDocumentFormat()) {
		return errors.Errorf(
			"%s does not accept %s: add the printer to the Device's own print queues, which convert it",
			status.GetIdentity().GetName(), job.GetDocumentFormat(),
		)
	}
	if err := strm.Send(&paper_printer.PrintProgress{State: paper_printer.JobState_JOB_STATE_READY}); err != nil {
		return err
	}

	// Store the document in a file that disappears with the call.
	document, err := os.CreateTemp("", "spacewave-print-")
	if err != nil {
		return err
	}
	defer func() {
		_ = document.Close()
		_ = os.Remove(document.Name())
	}()
	for size := uint64(0); size < job.GetDocumentSize(); {
		part, err := strm.Recv()
		if err != nil {
			return errors.Wrap(err, "receive the document")
		}
		size += uint64(len(part.GetData()))
		if size > job.GetDocumentSize() {
			return errors.New("the document is longer than the job says")
		}
		if _, err := document.Write(part.GetData()); err != nil {
			return err
		}
	}

	// Print it from the start.
	if _, err := document.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return printer.Print(strm.Context(), job, document, strm.Send)
}

// _ is a type assertion.
var _ paper_printer.SRPCPrinterServiceServer = (*printerServer)(nil)
