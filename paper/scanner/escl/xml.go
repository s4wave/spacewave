package paper_scanner_escl

import (
	"slices"
	"strconv"
	"strings"

	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

// rangeResolutions are the resolutions offered for a scanner that supports a
// range instead of a list.
var rangeResolutions = []uint32{75, 100, 150, 200, 300, 400, 600, 1200}

// colorMode returns the eSCL name of a color mode.
func colorMode(mode paper_scanner.ColorMode) string {
	if mode == paper_scanner.ColorMode_COLOR_MODE_COLOR {
		return "RGB24"
	}
	return "Grayscale8"
}

// capabilities is the ScannerCapabilities document.
type capabilities struct {
	// Version is the eSCL version the scanner speaks.
	Version string `xml:"Version"`
	// MakeAndModel is the manufacturer's name for the scanner.
	MakeAndModel string `xml:"MakeAndModel"`
	// Platen describes the glass, or is nil without one.
	Platen *inputCaps `xml:"Platen>PlatenInputCaps"`
	// Feeder describes one-sided feeder scans, or is nil without a feeder.
	Feeder *inputCaps `xml:"Adf>AdfSimplexInputCaps"`
	// FeederDuplex describes two-sided feeder scans, or is nil.
	FeederDuplex *inputCaps `xml:"Adf>AdfDuplexInputCaps"`
}

// inputCaps is what the scanner can do with one source.
type inputCaps struct {
	// MaxWidth is the widest area in 1/300 inch.
	MaxWidth uint32 `xml:"MaxWidth"`
	// MaxHeight is the tallest area in 1/300 inch.
	MaxHeight uint32 `xml:"MaxHeight"`
	// ColorModes lists the eSCL names of the color modes.
	ColorModes []string `xml:"SettingProfiles>SettingProfile>ColorModes>ColorMode"`
	// Resolutions lists the discrete resolutions.
	Resolutions []uint32 `xml:"SettingProfiles>SettingProfile>SupportedResolutions>DiscreteResolutions>DiscreteResolution>XResolution"`
	// MinResolution starts the range of resolutions, or is 0.
	MinResolution uint32 `xml:"SettingProfiles>SettingProfile>SupportedResolutions>ResolutionRange>XResolutionRange>Min"`
	// MaxResolution ends the range of resolutions, or is 0.
	MaxResolution uint32 `xml:"SettingProfiles>SettingProfile>SupportedResolutions>ResolutionRange>XResolutionRange>Max"`
}

// scannerStatus is the ScannerStatus document.
type scannerStatus struct {
	// State is the scanner's state, such as Idle.
	State string `xml:"State"`
	// AdfState is the feeder's state, such as ScannerAdfLoaded.
	AdfState string `xml:"AdfState"`
}

// source returns the capabilities of one source, or nil without it.
func (c *capabilities) source(source paper_scanner.Source) *inputCaps {
	switch source {
	case paper_scanner.Source_SOURCE_GLASS:
		return c.Platen
	case paper_scanner.Source_SOURCE_FEEDER:
		return c.Feeder
	case paper_scanner.Source_SOURCE_FEEDER_TWO_SIDED:
		return c.FeederDuplex
	default:
		return nil
	}
}

// sources lists the abilities of each source the scanner has.
func (c *capabilities) sources() []*paper_scanner.SourceAbilities {
	var out []*paper_scanner.SourceAbilities
	for _, source := range []paper_scanner.Source{
		paper_scanner.Source_SOURCE_GLASS,
		paper_scanner.Source_SOURCE_FEEDER,
		paper_scanner.Source_SOURCE_FEEDER_TWO_SIDED,
	} {
		if caps := c.source(source); caps != nil {
			out = append(out, caps.abilities(source))
		}
	}
	return out
}

// abilities translates the capabilities of one source.
func (c *inputCaps) abilities(source paper_scanner.Source) *paper_scanner.SourceAbilities {
	// Offer listed resolutions, or the common ones inside the range.
	resolutions := slices.Clone(c.Resolutions)
	for _, resolution := range rangeResolutions {
		if c.MaxResolution != 0 && resolution >= c.MinResolution && resolution <= c.MaxResolution {
			resolutions = append(resolutions, resolution)
		}
	}
	slices.Sort(resolutions)

	// Drop 0, which a broken scanner may list and no page can be measured by.
	resolutions = slices.DeleteFunc(resolutions, func(resolution uint32) bool { return resolution == 0 })

	// Offer the color modes this package can ask for, gray first.
	var modes []paper_scanner.ColorMode
	if slices.Contains(c.ColorModes, colorMode(paper_scanner.ColorMode_COLOR_MODE_GRAY)) {
		modes = append(modes, paper_scanner.ColorMode_COLOR_MODE_GRAY)
	}
	if slices.Contains(c.ColorModes, colorMode(paper_scanner.ColorMode_COLOR_MODE_COLOR)) {
		modes = append(modes, paper_scanner.ColorMode_COLOR_MODE_COLOR)
	}
	return &paper_scanner.SourceAbilities{
		Source:      source,
		MaxSize:     &paper_scanner.Size{Width: toPWG(c.MaxWidth), Height: toPWG(c.MaxHeight)},
		Resolutions: slices.Compact(resolutions),
		ColorModes:  modes,
	}
}

// marshalSettings encodes a scan of width by height, in 1/300 inch. Some
// scanners ignore settings that contain line breaks and scan with their
// defaults, so the document stays on one line.
func marshalSettings(version string, settings *paper_scanner.ScanSettings, width, height uint32) string {
	// Name the source. A two-sided scan is a feeder scan with a flag.
	source, duplex := "Platen", ""
	switch settings.GetSource() {
	case paper_scanner.Source_SOURCE_FEEDER:
		source = "Feeder"
	case paper_scanner.Source_SOURCE_FEEDER_TWO_SIDED:
		source, duplex = "Feeder", "<scan:Duplex>true</scan:Duplex>"
	}

	// Write the elements in the order of the eSCL schema.
	resolution := strconv.FormatUint(uint64(settings.GetResolution()), 10)
	return strings.Join([]string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<scan:ScanSettings xmlns:scan="http://schemas.hp.com/imaging/escl/2011/05/03"`,
		` xmlns:pwg="http://www.pwg.org/schemas/2010/12/sm">`,
		"<pwg:Version>", version, "</pwg:Version><scan:Intent>Document</scan:Intent>",
		"<pwg:ScanRegions><pwg:ScanRegion>",
		"<pwg:ContentRegionUnits>escl:ThreeHundredthsOfInches</pwg:ContentRegionUnits>",
		"<pwg:XOffset>0</pwg:XOffset><pwg:YOffset>0</pwg:YOffset>",
		"<pwg:Width>", strconv.FormatUint(uint64(width), 10), "</pwg:Width>",
		"<pwg:Height>", strconv.FormatUint(uint64(height), 10), "</pwg:Height>",
		"</pwg:ScanRegion></pwg:ScanRegions>",
		"<pwg:InputSource>", source, "</pwg:InputSource>",
		"<scan:ColorMode>", colorMode(settings.GetColorMode()), "</scan:ColorMode>",
		"<scan:XResolution>", resolution, "</scan:XResolution>",
		"<scan:YResolution>", resolution, "</scan:YResolution>",
		"<pwg:DocumentFormat>image/jpeg</pwg:DocumentFormat>", duplex,
		"</scan:ScanSettings>",
	}, "")
}

// toPWG converts 1/300 inch to hundredths of a millimeter.
func toPWG(units uint32) uint32 {
	return uint32(uint64(units) * 2540 / 300) //nolint:gosec // paper sizes fit.
}

// fromPWG converts hundredths of a millimeter to 1/300 inch.
func fromPWG(size uint32) uint32 {
	return uint32(uint64(size) * 300 / 2540) //nolint:gosec // paper sizes fit.
}
