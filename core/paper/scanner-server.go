//go:build !js

package core_paper

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/paper"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

// scannerServer serves the scanners of a directory.
type scannerServer struct {
	// directory finds the scanners.
	directory paper_scanner.Directory
}

// WatchScanners reports scanners and their state while the caller listens.
func (s *scannerServer) WatchScanners(
	req *paper_scanner.WatchScannersRequest,
	strm paper_scanner.SRPCScannerService_WatchScannersStream,
) error {
	return paper.WatchStatus(strm.Context(), s.directory, req.GetScannerId(), func(scanners []*paper_scanner.Scanner) error {
		return strm.Send(&paper_scanner.WatchScannersResponse{Scanners: scanners})
	})
}

// Scan runs one scan and streams its pages.
func (s *scannerServer) Scan(req *paper_scanner.ScanRequest, strm paper_scanner.SRPCScannerService_ScanStream) error {
	// Find the scanner and require that it answers.
	if err := req.Validate(); err != nil {
		return err
	}
	scanner, err := paper.Find(strm.Context(), s.directory, req.GetScannerId())
	if err != nil {
		return errors.Wrap(err, "scanner")
	}
	if status := scanner.ReadStatus(strm.Context()); status.GetState() == paper.State_STATE_UNREACHABLE {
		return errors.Errorf("the scanner does not answer: %s", status.GetDetail())
	}

	// Tell the caller that this Device takes the scan, then send each page.
	if err := strm.Send(&paper_scanner.PagePart{Body: &paper_scanner.PagePart_Ready{Ready: true}}); err != nil {
		return err
	}
	return scanner.Scan(strm.Context(), req.GetSettings(), func(page *paper_scanner.Page, jpeg []byte) error {
		return paper_scanner.SendPage(page, jpeg, strm.Send)
	})
}

// _ is a type assertion.
var _ paper_scanner.SRPCScannerServiceServer = (*scannerServer)(nil)
