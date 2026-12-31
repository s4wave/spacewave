package s4wave_paper

import (
	"context"
	"io"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	paper_pdf "github.com/s4wave/spacewave/paper/pdf"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

const (
	// pdfPartSize is the size of one piece of a PDF.
	pdfPartSize = 256 << 10
	// maxPagesSize bounds the pictures of one PDF, which stay in memory while
	// the caller sends them.
	maxPagesSize = 1 << 30
)

// ScannerResource uses the scanner of one Scanner object.
type ScannerResource struct {
	// scanner is the Scanner record the resource was opened with.
	scanner *Scanner
	// machine follows the paths to the scanner.
	machine *machine[*paper_scanner.Scanner]
	// mux dispatches the resource methods.
	mux srpc.Mux
}

// NewScannerResource serves the Scanner at key to a viewer's Session.
func NewScannerResource(b bus.Bus, ws world.WorldState, sessionPeer peer.ID, key string, scanner *Scanner) *ScannerResource {
	r := &ScannerResource{scanner: scanner, machine: &machine[*paper_scanner.Scanner]{
		b: b, ws: ws, sessionPeer: sessionPeer, key: key, watch: watchScanner,
	}}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterScannerResourceService(mux, r)
	})
	return r
}

// GetMux returns the mux of the resource.
func (r *ScannerResource) GetMux() srpc.Mux {
	return r.mux
}

// WatchScanner reports the Scanner with its paths.
func (r *ScannerResource) WatchScanner(_ *WatchScannerRequest, strm SRPCScannerResourceService_WatchScannerStream) error {
	return r.machine.follow(strm.Context(), (*paper_scanner.Scanner).GetState, func(paths []*path[*paper_scanner.Scanner]) error {
		response := &WatchScannerResponse{Scanner: r.scanner, Paths: make([]*ScannerPath, 0, len(paths))}
		for _, p := range paths {
			response.Paths = append(response.Paths, &ScannerPath{Path: p.message(), Status: p.status})
		}
		return strm.Send(response)
	})
}

// Scan scans over the best path whose scanner has the source.
func (r *ScannerResource) Scan(req *ScanRequest, strm SRPCScannerResourceService_ScanStream) error {
	// Skip a path whose scanner lacks the source.
	settings := req.GetSettings()
	if err := settings.Validate(); err != nil {
		return err
	}
	accept := func(status *paper_scanner.Scanner) error {
		if status.FindSource(settings.GetSource()) == nil {
			return errors.New("the scanner does not have that source")
		}
		return nil
	}

	// Offer the scan to each path, then forward its pages.
	return r.machine.use(strm.Context(), (*paper_scanner.Scanner).GetState, accept,
		func(ctx context.Context, client srpc.Client, equipmentID string) (bool, error) {
			call, err := paper_scanner.NewSRPCScannerServiceClient(client).
				Scan(ctx, &paper_scanner.ScanRequest{ScannerId: equipmentID, Settings: settings})
			if err != nil {
				return false, err
			}
			defer call.Close()
			for taken := false; ; taken = true {
				part, err := call.Recv()
				if err == io.EOF && taken {
					return true, nil
				}
				if err != nil {
					return taken, err
				}
				if err := strm.Send(part); err != nil {
					return true, err
				}
			}
		})
}

// BuildPdf writes the caller's pages as one PDF.
func (r *ScannerResource) BuildPdf(strm SRPCScannerResourceService_BuildPdfStream) error {
	// Collect the pages, whose count the PDF states first.
	var pages []*paper_pdf.Page
	size := 0
	err := paper_scanner.ReadPages(strm.Recv, func(page *paper_scanner.Page, jpeg []byte) error {
		if size += len(jpeg); size > maxPagesSize {
			return errors.New("the document is too large")
		}
		pages = append(pages, &paper_pdf.Page{Info: page, JPEG: jpeg})
		return nil
	})
	if err != nil {
		return err
	}

	// Send the PDF in pieces as it is written.
	return paper_pdf.Write(&pdfSender{strm: strm}, pages)
}

// pdfSender sends the bytes written to it.
type pdfSender struct {
	// strm receives the pieces.
	strm SRPCScannerResourceService_BuildPdfStream
}

// Write sends data in pieces.
func (s *pdfSender) Write(data []byte) (int, error) {
	for sent := 0; sent < len(data); sent += pdfPartSize {
		part := data[sent:min(sent+pdfPartSize, len(data))]
		if err := s.strm.Send(&BuildPdfResponse{Data: part}); err != nil {
			return sent, err
		}
	}
	return len(data), nil
}

// watchScanner reports the status of one scanner of a Device.
func watchScanner(ctx context.Context, client srpc.Client, equipmentID string, report func(*paper_scanner.Scanner)) error {
	call, err := paper_scanner.NewSRPCScannerServiceClient(client).
		WatchScanners(ctx, &paper_scanner.WatchScannersRequest{ScannerId: equipmentID})
	if err != nil {
		return err
	}
	defer call.Close()
	for {
		response, err := call.Recv()
		if err != nil {
			return err
		}
		var status *paper_scanner.Scanner
		if scanners := response.GetScanners(); len(scanners) != 0 {
			status = scanners[0]
		}
		report(status)
	}
}

// _ is a type assertion.
var _ SRPCScannerResourceServiceServer = (*ScannerResource)(nil)
