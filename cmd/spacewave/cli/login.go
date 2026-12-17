//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/manifoldco/promptui"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	session_pb "github.com/s4wave/spacewave/core/session"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	"golang.org/x/term"
)

// loginDeps carries the daemon access seams used by the login commands.
type loginDeps struct {
	// resolveStatePath resolves login commands against the selected daemon.
	resolveStatePath func(*cli.Context, string) (string, error)
	// connectDaemon opens the selected daemon connection.
	connectDaemon func(context.Context, string) (*sdkClient, error)
	// closeClient releases the daemon connection after the command.
	closeClient func(*sdkClient)
	// withPassword logs in or creates an account with a username and password.
	withPassword func(
		ctx context.Context,
		client *sdkClient,
		providerID string,
		username string,
		password string,
	) (*s4wave_provider_spacewave.LoginOrCreateAccountResponse, error)
	// withEntityKey logs in with a PEM entity key.
	withEntityKey func(
		ctx context.Context,
		client *sdkClient,
		providerID string,
		pemData []byte,
	) (*session_pb.SessionListEntry, error)
	// browserHandoff starts the browser handoff and returns its session entry.
	browserHandoff func(
		ctx context.Context,
		client *sdkClient,
		providerID string,
		req *s4wave_provider_spacewave.StartBrowserHandoffRequest,
	) (*session_pb.SessionListEntry, error)
}

// newLoginDeps builds the login command dependencies backed by the daemon.
func newLoginDeps() *loginDeps {
	return &loginDeps{
		resolveStatePath: resolveStatePathFromContext,
		connectDaemon:    connectDaemon,
		closeClient:      func(client *sdkClient) { client.close() },
		withPassword:     loginWithPassword,
		withEntityKey:    loginWithEntityKey,
		browserHandoff:   loginBrowserHandoff,
	}
}

// loginWithPassword logs in through the Spacewave provider with a username and password.
func loginWithPassword(
	ctx context.Context,
	client *sdkClient,
	providerID string,
	username string,
	password string,
) (*s4wave_provider_spacewave.LoginOrCreateAccountResponse, error) {
	// Look up the Spacewave provider on the client.
	swProv, cleanup, err := client.lookupSpacewaveProvider(ctx, providerID)
	if err != nil {
		return nil, errors.Wrap(err, "lookup spacewave provider")
	}
	defer cleanup()

	// Log in or create the account with the username and password.
	resp, err := swProv.LoginOrCreateAccount(ctx, username, password)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// loginWithEntityKey logs in through the Spacewave provider with a PEM entity key.
func loginWithEntityKey(
	ctx context.Context,
	client *sdkClient,
	providerID string,
	pemData []byte,
) (*session_pb.SessionListEntry, error) {
	// Look up the Spacewave provider on the client.
	swProv, cleanup, err := client.lookupSpacewaveProvider(ctx, providerID)
	if err != nil {
		return nil, errors.Wrap(err, "lookup spacewave provider")
	}
	defer cleanup()

	// Log in with the PEM entity key.
	resp, err := swProv.LoginWithEntityKey(ctx, pemData)
	if err != nil {
		return nil, err
	}
	return resp.GetSessionListEntry(), nil
}

// loginBrowserHandoff starts the Spacewave provider's browser handoff.
func loginBrowserHandoff(
	ctx context.Context,
	client *sdkClient,
	providerID string,
	req *s4wave_provider_spacewave.StartBrowserHandoffRequest,
) (*session_pb.SessionListEntry, error) {
	// Look up the Spacewave provider on the client.
	swProv, cleanup, err := client.lookupSpacewaveProvider(ctx, providerID)
	if err != nil {
		return nil, errors.Wrap(err, "lookup spacewave provider")
	}
	defer cleanup()

	// Start the browser handoff and return its session entry.
	resp, err := swProv.StartBrowserHandoff(ctx, req)
	if err != nil {
		return nil, errors.Wrap(err, "start browser handoff")
	}
	return resp.GetSessionListEntry(), nil
}

// newLoginCommand builds the login command.
func newLoginCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	// Build the daemon-backed dependencies shared by the login subcommands.
	d := newLoginDeps()

	// Declare the shared client and PEM flags.
	var statePath string
	var sessionIdx uint
	var useBrowser bool
	var pemFile string

	// Build the login command bound to those flags.
	return &cli.Command{
		Name:  "login",
		Usage: "add a Spacewave session to this device",
		Flags: append(clientFlags(&statePath, &sessionIdx),
			&cli.StringFlag{
				Name:    "username",
				Usage:   "account username",
				EnvVars: []string{"SPACEWAVE_USERNAME"},
			},
			&cli.StringFlag{
				Name:    "password",
				Usage:   "account password (prompted if not provided)",
				EnvVars: []string{"SPACEWAVE_PASSWORD"},
			},
			&cli.StringFlag{
				Name:        "pem-file",
				Usage:       "PEM key file for authentication instead of username/password",
				Destination: &pemFile,
			},
			&cli.StringFlag{
				Name:  "provider-id",
				Usage: "provider ID (default: spacewave)",
			},
			&cli.BoolFlag{
				Name:        "browser",
				Usage:       "use browser handoff instead of direct password login",
				Destination: &useBrowser,
			},
		),
		Subcommands: []*cli.Command{
			newLoginLocalCommand(&statePath, &sessionIdx),
			d.newLoginBrowserCommand(),
			newLoginPairCommand(),
			newLoginFileCommand(),
		},
		Action: func(c *cli.Context) error {
			if useBrowser && pemFile != "" {
				return errors.New("--browser and --pem-file cannot be used together")
			}
			if useBrowser {
				return d.runLoginBrowser(c, statePath, c.String("output"))
			}
			if pemFile == "" && c.String("username") == "" && c.String("password") == "" {
				return d.runLoginChooser(c, statePath, c.String("output"))
			}
			return d.runLogin(c, statePath, c.String("output"), pemFile)
		},
	}
}

func (d *loginDeps) runLoginChooser(c *cli.Context, statePath, outputFormat string) error {
	// Reject non-interactive terminals before prompting.
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("choose a login method: spacewave login browser, spacewave login local, spacewave login p2p, or spacewave login file <path>")
	}

	// Prompt the user to choose a login method and dispatch it.
	choices := []string{
		"Log in to Spacewave Cloud",
		"Create a local account on this device",
		"Pair using a device code",
		"Add a .s4wave session file",
	}
	choice, _, err := (&promptui.Select{
		Label: "How would you like to log in?",
		Items: choices,
		Size:  len(choices),
	}).Run()
	if err != nil {
		return errors.Wrap(err, "choose login method")
	}
	switch choice {
	case 0:
		return d.runLoginBrowser(c, statePath, outputFormat)
	case 1:
		return runAccountCreateLocal(c, statePath, outputFormat)
	case 2:
		return runLoginPair(c, statePath, "", "", outputFormat)
	default:
		return runLoginFile(c, statePath, outputFormat, "")
	}
}

// newLoginLocalCommand builds the login local subcommand.
func newLoginLocalCommand(statePath *string, sessionIdx *uint) *cli.Command {
	return &cli.Command{
		Name:  "local",
		Usage: "create a local offline account",
		Action: func(c *cli.Context) error {
			return runAccountCreateLocal(c, *statePath, c.String("output"))
		},
	}
}

// newLoginBrowserCommand builds the login browser subcommand.
func (d *loginDeps) newLoginBrowserCommand() *cli.Command {
	var statePath string
	var username string
	return &cli.Command{
		Name:  "browser",
		Usage: "sign in via the browser handoff flow",
		Flags: []cli.Flag{
			statePathFlag(&statePath),
			&cli.StringFlag{
				Name:  "provider-id",
				Usage: "provider ID (default: spacewave)",
			},
			&cli.StringFlag{
				Name:        "username",
				Usage:       "prefill the browser auth flow with this username",
				Destination: &username,
			},
		},
		Action: func(c *cli.Context) error {
			return d.runLoginBrowser(c, statePath, c.String("output"))
		},
	}
}

// runLogin implements the login command logic.
func (d *loginDeps) runLogin(c *cli.Context, statePath, outputFormat, pemFile string) error {
	// Dispatch to the PEM login flow when a PEM file is given.
	providerID := c.String("provider-id")
	if pemFile != "" {
		if c.String("password") != "" {
			return errors.New("--password cannot be used with --pem-file")
		}
		pemData, err := os.ReadFile(pemFile)
		if err != nil {
			return errors.Wrap(err, "read PEM file")
		}
		return d.runLoginWithEntityKey(c, statePath, outputFormat, providerID, pemData)
	}

	// Prompt for the username when not supplied.
	username := c.String("username")
	if username == "" {
		os.Stderr.WriteString("Username: ")
		var buf [256]byte
		n, err := os.Stdin.Read(buf[:])
		if err != nil {
			return errors.Wrap(err, "read username")
		}
		username = string(buf[:n])
		if len(username) > 0 && username[len(username)-1] == '\n' {
			username = username[:len(username)-1]
		}
		if username == "" {
			return errors.New("username required")
		}
	}

	// Prompt for the password when not supplied.
	password := c.String("password")
	if password == "" {
		os.Stderr.WriteString("Password: ")
		pw, err := term.ReadPassword(int(os.Stdin.Fd()))
		os.Stderr.WriteString("\n")
		if err != nil {
			return errors.Wrap(err, "read password")
		}
		password = string(pw)
		if password == "" {
			return errors.New("password required")
		}
	}

	// Resolve the state path from the context or flag.
	ctx := c.Context
	resolved, err := d.resolveStatePath(c, statePath)
	if err != nil {
		return err
	}

	// Connect to the daemon with the resolved state path.
	client, err := d.connectDaemon(ctx, resolved)
	if err != nil {
		return err
	}
	defer d.closeClient(client)

	// Log in with the collected credentials.
	resp, err := d.withPassword(ctx, client, providerID, username, password)
	if err != nil {
		if isBrowserAuthRequired(err) {
			cmdName := c.App.Name
			if cmdName == "" {
				cmdName = "spacewave"
			}
			return errors.Wrap(
				err,
				"login requires browser handoff; rerun with `"+cmdName+" login --browser`",
			)
		}
		return errors.Wrap(err, "login")
	}

	// Extract the session list entry from the response.
	entry := resp.GetSessionListEntry()
	if outputFormat == "json" || outputFormat == "yaml" {
		return printSessionListEntry(entry, outputFormat)
	}

	// Print the login result as text.
	w := os.Stdout
	action := "Logged in."
	if resp.GetIsNewAccount() {
		action = "Account created."
	}
	w.WriteString(action + "\n\n")

	// Print the session reference fields.
	ref := entry.GetSessionRef().GetProviderResourceRef()
	writeFields(w, [][2]string{
		{"Provider", ref.GetProviderId()},
		{"Account", ref.GetProviderAccountId()},
		{"Session", ref.GetId()},
	})
	return nil
}

func (d *loginDeps) runLoginWithEntityKey(
	c *cli.Context,
	statePath, outputFormat, providerID string,
	pemData []byte,
) error {
	// Resolve the state path from the context or flag.
	ctx := c.Context
	resolved, err := d.resolveStatePath(c, statePath)
	if err != nil {
		return err
	}

	// Connect to the daemon with the resolved state path.
	client, err := d.connectDaemon(ctx, resolved)
	if err != nil {
		return err
	}
	defer d.closeClient(client)

	// Log in with the PEM entity key.
	entry, err := d.withEntityKey(ctx, client, providerID, pemData)
	if err != nil {
		return errors.Wrap(err, "login with entity key")
	}

	// Marshal the session entry as JSON or YAML when requested.
	if outputFormat == "json" || outputFormat == "yaml" {
		return printSessionListEntry(entry, outputFormat)
	}

	// Print the login result as text.
	os.Stdout.WriteString("Logged in with PEM key.\n\n")
	ref := entry.GetSessionRef().GetProviderResourceRef()
	writeFields(os.Stdout, [][2]string{
		{"Provider", ref.GetProviderId()},
		{"Account", ref.GetProviderAccountId()},
		{"Session", ref.GetId()},
	})
	return nil
}

// isBrowserAuthRequired reports whether the error indicates browser auth is required.
func isBrowserAuthRequired(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "browser_auth_required")
}

// runLoginBrowser implements browser-delegated login for CLI clients.
func (d *loginDeps) runLoginBrowser(c *cli.Context, statePath, outputFormat string) error {
	return d.runLoginBrowserWithStreams(c, statePath, outputFormat, os.Stdout, os.Stderr)
}

// runLoginBrowserWithStreams implements browser-delegated login for CLI clients.
func (d *loginDeps) runLoginBrowserWithStreams(
	c *cli.Context,
	statePath, outputFormat string,
	stdout, stderr io.Writer,
) error {
	// Resolve the state path from the context or flag.
	ctx := c.Context
	resolved, err := d.resolveStatePath(c, statePath)
	if err != nil {
		return err
	}

	// Connect to the daemon with the resolved state path.
	client, err := d.connectDaemon(ctx, resolved)
	if err != nil {
		return err
	}
	defer d.closeClient(client)

	// Read the provider ID and announce the browser flow.
	providerID := c.String("provider-id")
	_, err = stderr.Write([]byte("Opening browser for Spacewave CLI sign-in...\n"))
	if err != nil {
		return errors.Wrap(err, "write status")
	}

	// Start the browser handoff for login.
	entry, err := d.browserHandoff(
		ctx,
		client,
		providerID,
		&s4wave_provider_spacewave.StartBrowserHandoffRequest{
			ClientType: "cli",
			Username:   c.String("username"),
			AuthIntent: "login",
		},
	)
	if err != nil {
		return err
	}

	// Marshal the session entry as JSON or YAML when requested.
	if outputFormat == "json" || outputFormat == "yaml" {
		return printSessionListEntry(entry, outputFormat)
	}

	// Print the login result as text.
	_, err = stdout.Write([]byte("Signed in via browser.\n\n"))
	if err != nil {
		return errors.Wrap(err, "write success")
	}

	// Print the session reference fields.
	ref := entry.GetSessionRef().GetProviderResourceRef()
	writeFields(stdout, [][2]string{
		{"Provider", ref.GetProviderId()},
		{"Account", ref.GetProviderAccountId()},
		{"Session", ref.GetId()},
	})
	return nil
}

func (d *loginDeps) runBrowserSignupWithStreams(
	c *cli.Context,
	statePath, outputFormat string,
	stdout, stderr io.Writer,
) error {
	// Resolve the state path from the context or flag.
	ctx := c.Context
	resolved, err := d.resolveStatePath(c, statePath)
	if err != nil {
		return err
	}

	// Connect to the daemon with the resolved state path.
	client, err := d.connectDaemon(ctx, resolved)
	if err != nil {
		return err
	}
	defer d.closeClient(client)

	// Read the provider ID and announce the browser flow.
	providerID := c.String("provider-id")
	username := c.String("username")
	_, err = stderr.Write([]byte("Opening browser for Spacewave CLI sign-up...\n"))
	if err != nil {
		return errors.Wrap(err, "write status")
	}

	// Start the browser handoff for sign-up.
	entry, err := d.browserHandoff(
		ctx,
		client,
		providerID,
		&s4wave_provider_spacewave.StartBrowserHandoffRequest{
			ClientType: "cli",
			Username:   username,
			AuthIntent: "signup",
		},
	)
	if err != nil {
		return err
	}

	// Marshal the session entry as JSON or YAML when requested.
	if outputFormat == "json" || outputFormat == "yaml" {
		return printSessionListEntry(entry, outputFormat)
	}

	// Print the sign-up result as text.
	_, err = stdout.Write([]byte("Browser sign-up complete.\n\n"))
	if err != nil {
		return errors.Wrap(err, "write success")
	}

	// Print the session reference fields.
	ref := entry.GetSessionRef().GetProviderResourceRef()
	writeFields(stdout, [][2]string{
		{"Provider", ref.GetProviderId()},
		{"Account", ref.GetProviderAccountId()},
		{"Session", ref.GetId()},
	})
	return nil
}
