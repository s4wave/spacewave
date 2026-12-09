//go:build !js

package spacewave_cli

import (
	"os"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// sessionNameArgs are the arguments of the session name command.
type sessionNameArgs struct {
	statePath  string
	sessionIdx uint
}

// newSessionNameCommand builds the command that names an account.
func newSessionNameCommand() *cli.Command {
	args := &sessionNameArgs{}
	return &cli.Command{
		Name:      "name",
		Usage:     "name the account of a session",
		ArgsUsage: "<name>",
		Description: "Sets the friendly display name the account picker and session list show for an account. " +
			"Every session of the account shows the new name.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}

// BuildFlags returns the flags that select the session to name.
func (a *sessionNameArgs) BuildFlags() []cli.Flag {
	return clientFlags(&a.statePath, &a.sessionIdx)
}

// Run sets the local account display name through the mounted session.
func (a *sessionNameArgs) Run(c *cli.Context) error {
	// Require one nonblank name.
	if c.NArg() != 1 {
		return errors.New("usage: session name [--session-index N] <name>")
	}
	name := strings.Join(strings.Fields(c.Args().First()), " ")
	if name == "" {
		return errors.New("session name must not be blank")
	}

	// Connect to the daemon and mount the selected session.
	ctx := c.Context
	return withDaemonClient(ctx, c, a.statePath, func(client *sdkClient) error {
		// Mount the selected session.
		idx := sessionIndex32(a.sessionIdx)
		sess, err := client.mountSession(ctx, idx)
		if err != nil {
			return err
		}
		defer sess.Release()

		// Set the display name through the unified session service.
		if _, err := sess.SetDisplayName(ctx, &s4wave_session.SetDisplayNameRequest{DisplayName: name}); err != nil {
			return errors.Wrap(err, "set display name")
		}
		os.Stdout.WriteString("named session " + strconv.FormatUint(uint64(idx), 10) + " " + strconv.Quote(name) + "\n")
		return nil
	})
}
