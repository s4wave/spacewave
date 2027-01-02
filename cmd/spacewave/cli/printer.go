//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"mime"
	"net/http"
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
	paper_printer "github.com/s4wave/spacewave/paper/printer"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
)

// printPartSize is the size of one piece of a document.
const printPartSize = 256 << 10

// printerKind describes printers to the shared commands.
var printerKind = &paperKind{
	noun:   "printer",
	typeID: s4wave_paper.PrinterTypeID,
	readName: func(ctx context.Context, ws world.WorldState, key string) (string, error) {
		printer, err := world.LookupObjectBody[s4wave_paper.Printer](ctx, ws, key)
		return printer.GetName(), err
	},
	find: func(ctx context.Context, client srpc.Client) ([]foundMachine, error) {
		return lastFound(ctx, func(ctx context.Context, emit func([]foundMachine)) error {
			// Watch the Device's printers.
			watch, err := paper_printer.NewSRPCPrinterServiceClient(client).WatchPrinters(ctx, &paper_printer.WatchPrintersRequest{})
			if err != nil {
				return err
			}
			defer watch.Close()
			for {
				response, err := watch.Recv()
				if err != nil {
					return err
				}
				found := make([]foundMachine, 0, len(response.GetPrinters()))
				for _, printer := range response.GetPrinters() {
					found = append(found, foundMachine{identity: printer.GetIdentity(), state: printer.GetState()})
				}
				emit(found)
			}
		})
	},
	newCreateOp: func(key, name, deviceKey string, identity *paper.Identity) world.Operation {
		return &s4wave_paper.CreatePrinterOp{
			ObjectKey: key, Name: name, Uuid: identity.GetUuid(),
			DeviceObjectKey: deviceKey, EquipmentId: identity.GetId(), Timestamp: timestamppb.Now(),
		}
	},
	readPaths: func(ctx context.Context, client srpc.Client) ([]machinePath, error) {
		return readSettled(ctx, func(ctx context.Context, emit func([]machinePath) error) error {
			// Watch the printer's paths.
			watch, err := s4wave_paper.NewSRPCPrinterResourceServiceClient(client).WatchPrinter(ctx, &s4wave_paper.WatchPrinterRequest{})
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

// newPrinterCommand builds the printer command.
func newPrinterCommand() *cli.Command {
	return &cli.Command{
		Name:        "printer",
		Usage:       "print on the printers that the Space's Devices reach",
		Subcommands: append(printerKind.commands(), newPrintCommand()),
	}
}

// newPrintCommand prints files and waits until each is done.
func newPrintCommand() *cli.Command {
	// Collect the settings of every file.
	var args paperArgs
	var printer, pages, media string
	var copies uint
	var duplex, fit, mono bool
	return &cli.Command{
		Name:      "print",
		Usage:     "print files one-sided at actual size",
		ArgsUsage: "FILE...",
		Flags: args.flags(
			&cli.StringFlag{
				Name: "printer", Aliases: []string{"p"}, EnvVars: []string{"SPACEWAVE_PRINTER"},
				Usage: "printer name or key (default: the only printer in the Space)", Destination: &printer,
			},
			&cli.StringFlag{Name: "pages", Usage: "pages to print, such as 3 or 1-2,5", Destination: &pages},
			&cli.UintFlag{Name: "copies", Aliases: []string{"n"}, Usage: "number of copies", Value: 1, Destination: &copies},
			&cli.BoolFlag{Name: "duplex", Usage: "print on both sides", Destination: &duplex},
			&cli.BoolFlag{Name: "fit", Usage: "scale pages to fit the paper", Destination: &fit},
			&cli.BoolFlag{Name: "mono", Usage: "print in black and white", Destination: &mono},
			&cli.StringFlag{Name: "media", Usage: "paper, such as na_letter_8.5x11in (default: the printer's)", Destination: &media},
		),
		Action: func(c *cli.Context) error {
			// Check the settings before contacting the printer.
			if c.NArg() == 0 {
				return errors.New("name a file to print")
			}
			ranges, err := parsePageRanges(pages)
			if err != nil {
				return err
			}
			settings := &paper_printer.PrintSettings{
				Copies: uint32(min(copies, 1<<20)), Pages: ranges, Media: media, Monochrome: mono, //nolint:gosec // bounded.
				Sides: paper_printer.Sides_SIDES_ONE, Scaling: paper_printer.Scaling_SCALING_ACTUAL_SIZE,
			}
			if duplex {
				settings.Sides = paper_printer.Sides_SIDES_TWO_LONG_EDGE
			}
			if fit {
				settings.Scaling = paper_printer.Scaling_SCALING_FIT
			}

			// Print each file in turn.
			mount, err := args.mount(c, printerKind.resolver(printer))
			if err != nil {
				return err
			}
			defer mount.release()
			client := s4wave_paper.NewSRPCPrinterResourceServiceClient(mount.TypedClient)
			for _, file := range c.Args().Slice() {
				if err := printFile(c.Context, client, file, settings); err != nil {
					return errors.Wrap(err, file)
				}
				if _, err := os.Stderr.WriteString("printed " + file + "\n"); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// printFile prints one file and waits for the job to end.
func printFile(
	ctx context.Context,
	client s4wave_paper.SRPCPrinterResourceServiceClient,
	name string,
	settings *paper_printer.PrintSettings,
) error {
	// Read the file's size and format.
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	format, err := detectFormat(file)
	if err != nil {
		return err
	}

	// Offer the job and wait for a Device to take it.
	call, err := client.Print(ctx)
	if err != nil {
		return err
	}
	defer call.Close()
	job := &paper_printer.PrintJob{
		Name: filepath.Base(name), DocumentFormat: format, DocumentSize: uint64(max(info.Size(), 0)), Settings: settings, //nolint:gosec // not negative.
	}
	if err := call.Send(&paper_printer.PrintRequest{Body: &paper_printer.PrintRequest_Job{Job: job}}); err != nil {
		return err
	}
	if _, err := call.Recv(); err != nil {
		return err
	}

	// Send the document.
	for buf := make([]byte, printPartSize); ; {
		n, err := file.Read(buf)
		if n != 0 {
			if err := call.Send(&paper_printer.PrintRequest{Body: &paper_printer.PrintRequest_Data{Data: buf[:n]}}); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}

	// End the document, so a file that shrank fails the job instead of leaving
	// the Device waiting for the rest.
	if err := call.CloseSend(); err != nil {
		return err
	}

	// Follow the job, telling the person what it waits for.
	for {
		progress, err := call.Recv()
		if err != nil {
			return err
		}
		detail := progress.GetDetail()
		switch progress.GetState() {
		case paper_printer.JobState_JOB_STATE_COMPLETED:
			return nil
		case paper_printer.JobState_JOB_STATE_CANCELED:
			return errors.New("someone canceled the job at the printer")
		case paper_printer.JobState_JOB_STATE_FAILED:
			return errors.Errorf("the printer gave up on the job: %s", detail)
		case paper_printer.JobState_JOB_STATE_STOPPED:
			if _, err := os.Stderr.WriteString("the printer needs you: " + detail + "\n"); err != nil {
				return err
			}
		}
	}
}

// detectFormat returns the MIME type of a file from its first bytes and rewinds
// it.
func detectFormat(file io.ReadSeeker) (string, error) {
	// Read as much as the detection looks at.
	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	if err != nil && err != io.ErrUnexpectedEOF {
		return "", errors.Wrap(err, "read the file")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	format, _, err := mime.ParseMediaType(http.DetectContentType(head[:n]))
	return format, err
}

// parsePageRanges parses a list such as "1-2,5". An empty list prints every
// page.
func parsePageRanges(list string) ([]*paper_printer.PageRange, error) {
	if list == "" {
		return nil, nil
	}
	var out []*paper_printer.PageRange
	for part := range strings.SplitSeq(list, ",") {
		// Read one page as a range of itself.
		first, last, isRange := strings.Cut(strings.TrimSpace(part), "-")
		if !isRange {
			last = first
		}
		from, err := strconv.ParseUint(first, 10, 31)
		if err != nil {
			return nil, errors.Errorf("page list %q: write pages such as 3 or 1-2,5", list)
		}
		to, err := strconv.ParseUint(last, 10, 31)
		if err != nil {
			return nil, errors.Errorf("page list %q: write pages such as 3 or 1-2,5", list)
		}
		out = append(out, &paper_printer.PageRange{First: uint32(from), Last: uint32(to)})
	}
	return out, nil
}
