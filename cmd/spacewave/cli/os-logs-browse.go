//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
)

// watchTaskLogs opens a live incremental WatchBuildTaskLogs stream on h.
func (h *osHostConnection) watchTaskLogs(
	ctx context.Context,
	req *os_build_service.WatchBuildTaskLogsRequest,
) (os_build_service.SRPCOSBuildService_WatchBuildTaskLogsClient, error) {
	return h.build.WatchBuildTaskLogs(ctx, req)
}

// browseRunTree lists one child-Space UnixFS directory on h.
func (h *osHostConnection) browseRunTree(
	ctx context.Context,
	req *os_build_service.BrowseRunTreeRequest,
) (*os_build_service.BrowseRunTreeResponse, error) {
	return h.build.BrowseRunTree(ctx, req)
}

// readRunFile reads a bounded child-Space UnixFS file slice on h.
func (h *osHostConnection) readRunFile(
	ctx context.Context,
	req *os_build_service.ReadRunFileRequest,
) (*os_build_service.ReadRunFileResponse, error) {
	return h.build.ReadRunFile(ctx, req)
}

// newOSLogsCommand builds the spacewave os logs subcommand for bounded
// incremental task log streaming with offset resume and final tail.
func newOSLogsCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure task log streaming, offset resume, and final tail flags.
	var (
		childSpaceID     string
		taskName         string
		afterSeq         uint64
		follow           bool
		includeFinalTail bool
	)
	return &cli.Command{
		Name:      "logs",
		Usage:     "stream live Buildroot compiler logs for one task with resume and final tail",
		ArgsUsage: "<run-id>",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart reconnect",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "task",
				Usage:       "task or package step name (for example, compile or pkg-busybox)",
				Required:    true,
				Destination: &taskName,
			},
			&cli.Uint64Flag{
				Name:        "after-seq",
				Usage:       "resume strictly after this 1-based log sequence number",
				Destination: &afterSeq,
			},
			&cli.BoolFlag{
				Name:        "follow",
				Aliases:     []string{"f"},
				Usage:       "follow live output until the task completes",
				Value:       true,
				Destination: &follow,
			},
			&cli.BoolFlag{
				Name:        "final-tail",
				Usage:       "append the published final .log artifact tail on completion",
				Value:       true,
				Destination: &includeFinalTail,
			},
		),
		Action: func(c *cli.Context) error {
			// Require run_id and connect to the explicit remote OS Host.
			runID := strings.TrimSpace(c.Args().First())
			if runID == "" {
				return errors.New("run ID argument is required")
			}
			host, err := connectOSHost(c, common)
			if err != nil {
				return err
			}
			defer host.release()

			// Stream incremental BuildLogLine frames from WatchBuildTaskLogs.
			strm, err := host.watchTaskLogs(c.Context, &os_build_service.WatchBuildTaskLogsRequest{
				RunId:            runID,
				ChildSpaceId:     strings.TrimSpace(childSpaceID),
				TaskName:         strings.TrimSpace(taskName),
				AfterSeq:         afterSeq,
				Follow:           follow,
				IncludeFinalTail: includeFinalTail,
			})
			if err != nil {
				return err
			}
			for {
				resp, rerr := strm.Recv()
				if rerr == io.EOF {
					return nil
				}
				if rerr != nil {
					return rerr
				}
				for _, line := range resp.GetLines() {
					_, _ = fmt.Fprintf(os.Stdout, "%6d | %s\n", line.GetSeq(), line.GetText())
				}
				if resp.GetComplete() {
					return nil
				}
			}
		},
	}
}

// newOSBrowseCommand builds the spacewave os browse subcommand for listing
// directories inside a run's child-Space UnixFS inputs, outputs, or artifacts.
func newOSBrowseCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure child-Space tree selection flags.
	var (
		childSpaceID string
		rootRef      string
		stepName     string
		artifactName string
	)
	return &cli.Command{
		Name:      "browse",
		Aliases:   []string{"tree"},
		Usage:     "browse UnixFS directories inside a build run's isolated child Space",
		ArgsUsage: "<run-id> [path]",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart reconnect",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "root-ref",
				Usage:       "verified task input or output BlockRef inside the child Space",
				Destination: &rootRef,
			},
			&cli.StringFlag{
				Name:        "step",
				Usage:       "step name when selecting a step output tree",
				Destination: &stepName,
			},
			&cli.StringFlag{
				Name:        "artifact",
				Usage:       "output tree name (defaults to the primary images tree)",
				Destination: &artifactName,
			},
		),
		Action: func(c *cli.Context) error {
			// Parse run_id and optional directory path.
			outFmt, err := validateOSOutputFormat(common.output)
			if err != nil {
				return err
			}
			runID := strings.TrimSpace(c.Args().First())
			if runID == "" {
				return errors.New("run ID argument is required")
			}
			relPath := strings.TrimSpace(c.Args().Get(1))

			// Connect to the remote OS Host and query BrowseRunTree.
			host, err := connectOSHost(c, common)
			if err != nil {
				return err
			}
			defer host.release()
			resp, err := host.browseRunTree(c.Context, &os_build_service.BrowseRunTreeRequest{
				RunId:        runID,
				ChildSpaceId: strings.TrimSpace(childSpaceID),
				RootRef:      strings.TrimSpace(rootRef),
				StepName:     strings.TrimSpace(stepName),
				ArtifactName: strings.TrimSpace(artifactName),
				Path:         relPath,
			})
			if err != nil {
				return err
			}

			// Emit structured JSON/YAML or a concise directory listing.
			if outFmt == "json" || outFmt == "yaml" {
				data, merr := marshalOSProtoJSON(resp)
				if merr != nil {
					return merr
				}
				return formatOutput(data, outFmt)
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintf(tw, "TYPE\tSIZE\tNAME\n")
			for _, e := range resp.GetEntries() {
				kind := "file"
				if e.GetIsDir() {
					kind = "dir"
				} else if e.GetSymlinkTarget() != "" {
					kind = "link"
				}
				_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\n", kind, e.GetSize(), e.GetName())
			}
			return tw.Flush()
		},
	}
}

// newOSCatCommand builds the spacewave os cat subcommand for reading a bounded
// file slice from a run's child-Space UnixFS tree.
func newOSCatCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure child-Space file selection and offset/length flags.
	var (
		childSpaceID string
		rootRef      string
		stepName     string
		artifactName string
		offset       uint64
		maxBytes     uint
	)
	return &cli.Command{
		Name:      "cat",
		Usage:     "read a file from a build run's isolated child-Space UnixFS tree",
		ArgsUsage: "<run-id> <path>",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart reconnect",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "root-ref",
				Usage:       "verified task input or output BlockRef inside the child Space",
				Destination: &rootRef,
			},
			&cli.StringFlag{
				Name:        "step",
				Usage:       "step name when selecting a step output tree",
				Destination: &stepName,
			},
			&cli.StringFlag{
				Name:        "artifact",
				Usage:       "output tree name (defaults to the primary images tree)",
				Destination: &artifactName,
			},
			&cli.Uint64Flag{
				Name:        "offset",
				Usage:       "starting byte offset",
				Destination: &offset,
			},
			&cli.UintFlag{
				Name:        "max-bytes",
				Usage:       "maximum bytes to read (default 65536, max 262144)",
				Value:       65536,
				Destination: &maxBytes,
			},
		),
		Action: func(c *cli.Context) error {
			// Require run_id and file path before connecting to the remote host.
			runID := strings.TrimSpace(c.Args().First())
			relPath := strings.TrimSpace(c.Args().Get(1))
			if runID == "" || relPath == "" {
				return errors.New("usage: spacewave os cat <run-id> <path>")
			}

			// Connect to the remote OS Host and read the bounded file slice.
			host, err := connectOSHost(c, common)
			if err != nil {
				return err
			}
			defer host.release()
			resp, err := host.readRunFile(c.Context, &os_build_service.ReadRunFileRequest{
				RunId:        runID,
				ChildSpaceId: strings.TrimSpace(childSpaceID),
				RootRef:      strings.TrimSpace(rootRef),
				StepName:     strings.TrimSpace(stepName),
				ArtifactName: strings.TrimSpace(artifactName),
				Path:         relPath,
				Offset:       offset,
				MaxBytes:     uint32(maxBytes), //nolint:gosec // bounded on server
			})
			if err != nil {
				return err
			}
			_, err = os.Stdout.Write(resp.GetData())
			return err
		},
	}
}
