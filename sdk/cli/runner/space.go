package runner

import (
	"context"
	"io"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// RunSpaceList executes the shared space list command against the configured client factory.
func RunSpaceList(config Config, c *cli.Context, outputFormat string, sessionIdx uint32, watch bool) error {
	// Connect to the daemon using the configured client factory.
	config = config.defaults()
	ctx := c.Context
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := config.ClientFactory.NewClient(ctx, c)
	if err != nil {
		return err
	}
	defer client.Close()

	// Mount the session whose spaces will be listed.
	sess, err := client.MountSession(ctx, sessionIdx)
	if err != nil {
		return err
	}
	defer sess.Release()

	// Open the session resource stream for space updates.
	strm, err := sess.WatchResourcesList(ctx)
	if err != nil {
		return errors.Wrap(err, "watch resources list")
	}
	defer strm.Close()

	// Read and display the initial space snapshot.
	resp, err := strm.Recv()
	if err != nil {
		return errors.Wrap(err, "recv resources list")
	}
	if err := writeSpacesList(config, outputFormat, resp); err != nil {
		return err
	}
	if !watch {
		return nil
	}

	// Display subsequent space snapshots while watching.
	for {
		resp, err = strm.Recv()
		if err != nil {
			return errors.Wrap(err, "recv resources list")
		}
		if _, err := config.Stdout.Write([]byte("\n--- " + config.Now().Format(time.RFC3339) + " ---\n")); err != nil {
			return err
		}
		if err := writeSpacesList(config, outputFormat, resp); err != nil {
			return err
		}
	}
}

func writeSpacesList(config Config, outputFormat string, resp *s4wave_session.WatchResourcesListResponse) error {
	switch outputFormat {
	case "json", "yaml":
		data, err := resp.MarshalJSON()
		if err != nil {
			return err
		}
		return formatOutput(config.Stdout, data, outputFormat)
	default:
		return printSpacesList(config.Stdout, resp)
	}
}

// printSpacesList writes a table of the spaces in resp.
func printSpacesList(w io.Writer, resp *s4wave_session.WatchResourcesListResponse) error {
	// Read the current spaces and report an empty list when needed.
	spaces := resp.GetSpacesList()
	if len(spaces) == 0 {
		_, err := io.WriteString(w, "no spaces\n")
		return err
	}

	// Build and write the space identifier and name table.
	rows := [][]string{{"ID", "NAME"}}
	for _, sp := range spaces {
		rows = append(rows, []string{
			truncateID(sp.GetEntry().GetRef().GetProviderResourceRef().GetId(), 8),
			sp.GetSpaceMeta().GetName(),
		})
	}
	return writeTable(w, "", rows)
}
