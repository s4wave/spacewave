// Package paper_printer declares what a printer does and the service that
// offers printers to other Devices.
package paper_printer

import (
	"context"
	"io"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/paper"
)

// maxCopies bounds the copies one job prints, so a mistyped number cannot
// empty the tray many times over.
const maxCopies = 999

// maxDocumentSize bounds the document of one job, which the Device stores until
// it is complete.
const maxDocumentSize = 1 << 30

// Driver prints on one printer.
type Driver interface {
	paper.Equipment[*Printer]

	// Print sends the job's document to the printer and calls report on each
	// change of the job until it ends. It returns once report received a final
	// state. Once it starts to send the document, ending ctx stops only the
	// reports, so a printer never gets half a document.
	Print(ctx context.Context, job *PrintJob, document io.Reader, report func(*PrintProgress) error) error
}

// Directory finds the printers one protocol reaches.
type Directory = paper.Directory[Driver]

// IsFinal reports whether the job ended.
func (s JobState) IsFinal() bool {
	return s == JobState_JOB_STATE_COMPLETED || s == JobState_JOB_STATE_CANCELED || s == JobState_JOB_STATE_FAILED
}

// Accepts reports whether the printer takes documents of a MIME type.
func (p *Printer) Accepts(documentFormat string) bool {
	return slices.Contains(p.GetDocumentFormats(), documentFormat)
}

// Validate requires a printer, a document type and settings a printer can
// follow.
func (j *PrintJob) Validate() error {
	if j.GetPrinterId() == "" {
		return errors.New("printer_id is required")
	}
	if j.GetDocumentFormat() == "" {
		return errors.New("document_format is required")
	}
	if size := j.GetDocumentSize(); size == 0 || size > maxDocumentSize {
		return errors.Errorf("a document has 1 to %d bytes, not %d", maxDocumentSize, size)
	}
	return j.GetSettings().Validate()
}

// Validate requires known choices, a sane number of copies and rising page
// ranges.
func (s *PrintSettings) Validate() error {
	// Refuse choices this version does not know instead of ignoring them.
	if s.GetCopies() > maxCopies {
		return errors.Errorf("copies must be at most %d", maxCopies)
	}
	if _, ok := Sides_name[int32(s.GetSides())]; !ok {
		return errors.Errorf("unknown sides %d", s.GetSides())
	}
	if _, ok := Scaling_name[int32(s.GetScaling())]; !ok {
		return errors.Errorf("unknown scaling %d", s.GetScaling())
	}

	// Require page ranges in the order printers accept them.
	var last uint32
	for _, pages := range s.GetPages() {
		if pages.GetFirst() <= last || pages.GetLast() < pages.GetFirst() {
			return errors.Errorf("page range %d-%d must rise and not overlap", pages.GetFirst(), pages.GetLast())
		}
		last = pages.GetLast()
	}
	return nil
}
