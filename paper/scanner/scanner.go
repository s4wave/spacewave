// Package paper_scanner declares what a scanner does and the service that
// offers scanners to other Devices.
package paper_scanner

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/paper"
)

// maxDefaultResolution bounds the resolution of a scan that names none. Text
// looks soft at half of it, and files grow fast above it.
const maxDefaultResolution = 600

// Letter returns the size of US Letter paper.
func Letter() *Size {
	return &Size{Width: 21590, Height: 27940}
}

// A4 returns the size of ISO A4 paper.
func A4() *Size {
	return &Size{Width: 21000, Height: 29700}
}

// Driver scans on one scanner.
type Driver interface {
	paper.Equipment[*Scanner]

	// Scan scans the page on the glass, or every sheet in the feeder, and calls
	// emit with each page and its JPEG in order. Ending ctx or a failed emit
	// cancels the scan.
	Scan(ctx context.Context, settings *ScanSettings, emit func(page *Page, jpeg []byte) error) error
}

// Directory finds the scanners one protocol reaches.
type Directory = paper.Directory[Driver]

// Validate requires a scanner and settings a scanner can follow.
func (r *ScanRequest) Validate() error {
	if r.GetScannerId() == "" {
		return errors.New("scanner_id is required")
	}
	return r.GetSettings().Validate()
}

// Validate requires known choices.
func (s *ScanSettings) Validate() error {
	if _, ok := Source_name[int32(s.GetSource())]; !ok {
		return errors.Errorf("unknown source %d", s.GetSource())
	}
	if _, ok := ColorMode_name[int32(s.GetColorMode())]; !ok {
		return errors.Errorf("unknown color mode %d", s.GetColorMode())
	}
	if size := s.GetSize(); (size.GetWidth() == 0) != (size.GetHeight() == 0) {
		return errors.New("size needs a width and a height")
	}
	return nil
}

// WithDefaults returns a copy of the settings with every choice made for a
// scan from source.
func (s *ScanSettings) WithDefaults(source *SourceAbilities) *ScanSettings {
	// Start from the caller's choices.
	out := s.CloneVT()
	if out == nil {
		out = &ScanSettings{}
	}

	// Fill in the rest, with the sharpest resolution up to the bound.
	if out.GetResolution() == 0 {
		for _, resolution := range source.GetResolutions() {
			if resolution <= maxDefaultResolution {
				out.Resolution = max(out.Resolution, resolution)
			}
		}
	}
	if out.GetSize().GetWidth() == 0 {
		out.Size = Letter()
	}
	return out
}

// FindSource returns the abilities of one source, or nil when the scanner does
// not have it.
func (s *Scanner) FindSource(source Source) *SourceAbilities {
	for _, abilities := range s.GetSources() {
		if abilities.GetSource() == source {
			return abilities
		}
	}
	return nil
}
