//go:build !js

package spacewave_cli

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/paper"
	paper_pdf "github.com/s4wave/spacewave/paper/pdf"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	"golang.org/x/term"
)

// scannerKind describes scanners to the shared commands.
var scannerKind = &paperKind{
	noun:   "scanner",
	typeID: s4wave_paper.ScannerTypeID,
	readName: func(ctx context.Context, ws world.WorldState, key string) (string, error) {
		scanner, err := world.LookupObjectBody[s4wave_paper.Scanner](ctx, ws, key)
		return scanner.GetName(), err
	},
	find: func(ctx context.Context, client srpc.Client) ([]foundMachine, error) {
		return lastFound(ctx, func(ctx context.Context, emit func([]foundMachine)) error {
			// Watch the Device's scanners.
			watch, err := paper_scanner.NewSRPCScannerServiceClient(client).WatchScanners(ctx, &paper_scanner.WatchScannersRequest{})
			if err != nil {
				return err
			}
			defer watch.Close()
			for {
				response, err := watch.Recv()
				if err != nil {
					return err
				}
				found := make([]foundMachine, 0, len(response.GetScanners()))
				for _, scanner := range response.GetScanners() {
					found = append(found, foundMachine{identity: scanner.GetIdentity(), state: scanner.GetState()})
				}
				emit(found)
			}
		})
	},
	newCreateOp: func(key, name, deviceKey string, identity *paper.Identity) world.Operation {
		return &s4wave_paper.CreateScannerOp{
			ObjectKey: key, Name: name, Uuid: identity.GetUuid(),
			DeviceObjectKey: deviceKey, EquipmentId: identity.GetId(), Timestamp: timestamppb.Now(),
		}
	},
	readPaths: func(ctx context.Context, client srpc.Client) ([]machinePath, error) {
		return readSettled(ctx, func(ctx context.Context, emit func([]machinePath) error) error {
			// Watch the scanner's paths.
			watch, err := s4wave_paper.NewSRPCScannerResourceServiceClient(client).WatchScanner(ctx, &s4wave_paper.WatchScannerRequest{})
			if err != nil {
				return err
			}
			defer watch.Close()
			for {
				response, err := watch.Recv()
				if err != nil {
					return err
				}
				paths := make([]machinePath, 0, len(response.GetPaths()))
				for _, p := range response.GetPaths() {
					paths = append(paths, machinePath{
						path: p.GetPath(), state: p.GetStatus().GetState(), detail: p.GetStatus().GetDetail(),
						known: p.GetStatus().GetIdentity().GetId() != "" || p.GetPath().GetError() != "",
					})
				}
				if err := emit(paths); err != nil {
					return err
				}
			}
		})
	},
}

// newScannerCommand builds the scanner command.
func newScannerCommand() *cli.Command {
	return &cli.Command{
		Name:        "scanner",
		Usage:       "scan on the scanners that the Space's Devices reach",
		Subcommands: append(scannerKind.commands(), newScanCommand()),
	}
}

// scanArgs are the flags of the scan command.
type scanArgs struct {
	paperArgs
	// scanner names the Scanner object, or is empty for the only one.
	scanner string
	// output is the PDF to write.
	output string
	// dpi is the resolution, or 0 for the scanner's best up to 600.
	dpi uint
	// paper names the paper size: letter or a4.
	paper string
	// color scans in color instead of gray.
	color bool
	// feeder scans every sheet in the feeder instead of the glass.
	feeder bool
	// duplex scans both sides of each sheet in the feeder.
	duplex bool
	// one scans once without asking.
	one bool
	// appendPages adds the pages to the end of the PDF.
	appendPages bool
	// force replaces an existing PDF.
	force bool
}

// newScanCommand scans pages into one PDF.
func newScanCommand() *cli.Command {
	var args scanArgs
	return &cli.Command{
		Name:   "scan",
		Usage:  "scan pages into one PDF, asking for each page on the glass",
		Flags:  args.scanFlags(),
		Action: args.run,
	}
}

// scanFlags returns the command's flags, which fill in a.
func (a *scanArgs) scanFlags() []cli.Flag {
	return a.flags(
		&cli.StringFlag{
			Name: "scanner", EnvVars: []string{"SPACEWAVE_SCANNER"},
			Usage: "scanner name or key (default: the only scanner in the Space)", Destination: &a.scanner,
		},
		&cli.StringFlag{Name: "output", Aliases: []string{"o"}, Usage: "PDF to write", Required: true, Destination: &a.output},
		&cli.UintFlag{Name: "dpi", Usage: "resolution (default: the scanner's best, up to 600)", Destination: &a.dpi},
		&cli.StringFlag{Name: "paper", Usage: "paper size: letter or a4", Value: "letter", Destination: &a.paper},
		&cli.BoolFlag{Name: "color", Usage: "scan in color (default: gray)", Destination: &a.color},
		&cli.BoolFlag{Name: "feeder", Usage: "scan every sheet in the feeder", Destination: &a.feeder},
		&cli.BoolFlag{Name: "duplex", Usage: "scan both sides of each sheet in the feeder", Destination: &a.duplex},
		&cli.BoolFlag{Name: "one", Usage: "scan the page on the glass without asking", Destination: &a.one},
		&cli.BoolFlag{Name: "append", Usage: "add the page on the glass to the end of the PDF", Destination: &a.appendPages},
		&cli.BoolFlag{Name: "force", Usage: "replace an existing PDF", Destination: &a.force},
	)
}

// run scans the pages and writes the PDF.
func (a *scanArgs) run(c *cli.Context) error {
	// Refuse to lose a document before anyone places a page.
	pages, err := a.openOutput()
	if err != nil {
		return err
	}
	settings, err := a.settings()
	if err != nil {
		return err
	}
	ask := settings.GetSource() == paper_scanner.Source_SOURCE_GLASS && !a.one && !a.appendPages
	if ask && !term.IsTerminal(int(os.Stdin.Fd())) { //nolint:gosec // file descriptors fit.
		return errors.New("no terminal to ask on: pass --one, then --append for each further page")
	}

	// Open the scanner.
	mount, err := a.mount(c, scannerKind.resolver(a.scanner))
	if err != nil {
		return err
	}
	defer mount.release()
	client := s4wave_paper.NewSRPCScannerResourceServiceClient(mount.TypedClient)
	scan := func() ([]*paper_pdf.Page, error) { return scanPages(c.Context, client, settings) }

	// Scan once, or for as long as the person places pages.
	var scanned []*paper_pdf.Page
	if ask {
		scanned, err = promptPages(os.Stdin, os.Stderr, scan)
	} else {
		scanned, err = scan()
	}
	if err != nil {
		return err
	}
	if len(scanned) == 0 {
		return errors.New("no pages scanned")
	}

	// Write the whole document and print its path for scripts.
	pages = append(pages, scanned...)
	if err := writePDF(a.output, pages); err != nil {
		return err
	}
	if _, err := os.Stderr.WriteString("wrote " + strconv.Itoa(len(pages)) + " pages\n"); err != nil {
		return err
	}
	_, err = os.Stdout.WriteString(a.output + "\n")
	return err
}

// openOutput checks that the PDF can be written and returns the pages it keeps.
func (a *scanArgs) openOutput() ([]*paper_pdf.Page, error) {
	// Read the document that gets more pages.
	if a.appendPages {
		data, err := os.ReadFile(a.output)
		if err != nil {
			return nil, err
		}
		return paper_pdf.Read(data)
	}

	// Keep an existing file unless told otherwise.
	if _, err := os.Stat(a.output); err == nil && !a.force {
		return nil, errors.Errorf("%s exists: pass --append to add a page or --force to replace it", a.output)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	_, err := os.Stat(filepath.Dir(a.output))
	return nil, err
}

// settings translates the flags.
func (a *scanArgs) settings() (*paper_scanner.ScanSettings, error) {
	// Take the paper size by name, then the color and the source.
	settings := &paper_scanner.ScanSettings{Resolution: uint32(min(a.dpi, 1<<20))} //nolint:gosec // bounded.
	switch a.paper {
	case "letter":
		settings.Size = paper_scanner.Letter()
	case "a4":
		settings.Size = paper_scanner.A4()
	default:
		return nil, errors.Errorf("paper %q: choose letter or a4", a.paper)
	}
	if a.color {
		settings.ColorMode = paper_scanner.ColorMode_COLOR_MODE_COLOR
	}
	switch {
	case a.duplex:
		settings.Source = paper_scanner.Source_SOURCE_FEEDER_TWO_SIDED
	case a.feeder:
		settings.Source = paper_scanner.Source_SOURCE_FEEDER
	}
	return settings, nil
}

// scanPages runs one scan and returns its pages.
func scanPages(
	ctx context.Context,
	client s4wave_paper.SRPCScannerResourceServiceClient,
	settings *paper_scanner.ScanSettings,
) ([]*paper_pdf.Page, error) {
	// Collect the pages as they arrive.
	call, err := client.Scan(ctx, &s4wave_paper.ScanRequest{Settings: settings})
	if err != nil {
		return nil, err
	}
	defer call.Close()
	var pages []*paper_pdf.Page
	err = paper_scanner.ReadPages(call.Recv, func(page *paper_scanner.Page, jpeg []byte) error {
		pages = append(pages, &paper_pdf.Page{Info: page, JPEG: jpeg})
		return nil
	})
	return pages, err
}

// promptPages scans each time the person presses Enter, until they enter q.
// Entering r scans the last page again.
func promptPages(in io.Reader, out io.Writer, scan func() ([]*paper_pdf.Page, error)) ([]*paper_pdf.Page, error) {
	var pages []*paper_pdf.Page
	lines := bufio.NewScanner(in)
	for {
		// Offer to redo a page once there is one.
		next := "Place page " + strconv.Itoa(len(pages)+1) + " face down. Enter to scan"
		if len(pages) == 0 {
			next += ", q to quit: "
		} else {
			next += ", r to rescan page " + strconv.Itoa(len(pages)) + ", q to finish: "
		}
		if _, err := io.WriteString(out, next); err != nil {
			return nil, err
		}

		// Follow the answer. The end of the input finishes the document.
		if !lines.Scan() {
			return pages, lines.Err()
		}
		answer := strings.ToLower(strings.TrimSpace(lines.Text()))
		redo := answer == "r" && len(pages) != 0
		if answer == "q" {
			return pages, nil
		}
		if answer != "" && !redo {
			continue
		}

		// Keep the old page unless its replacement arrives, and every page when
		// one scan fails.
		scanned, err := scan()
		if err != nil {
			if _, err := io.WriteString(out, "error: "+err.Error()+"\n"); err != nil {
				return nil, err
			}
			continue
		}
		if redo {
			pages = pages[:len(pages)-1]
		}
		pages = append(pages, scanned...)
	}
}

// writePDF writes the pages to name, which changes only once the whole PDF is
// on disk.
func writePDF(name string, pages []*paper_pdf.Page) (rerr error) {
	// Write beside the target, so the rename stays on one filesystem.
	part, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if rerr != nil {
			_ = part.Close()
			_ = os.Remove(part.Name())
		}
	}()
	if err := paper_pdf.Write(part, pages); err != nil {
		return err
	}

	// Publish the finished file. A scan may be private, so only its owner may
	// read it.
	if err := part.Sync(); err != nil {
		return err
	}
	if err := part.Close(); err != nil {
		return err
	}
	return os.Rename(part.Name(), name)
}
