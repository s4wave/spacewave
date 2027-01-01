//go:build !js

package spacewave_cli

import (
	"bufio"
	"context"
	"io"
	"os"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"golang.org/x/term"
)

const (
	// defaultGdriveFolder is the My Drive folder storage add gdrive creates
	// when no folder is named.
	defaultGdriveFolder = "Spacewave"
	// gdriveClientIDEnv is the environment variable holding the user's Google
	// Cloud OAuth client ID.
	gdriveClientIDEnv = "SPACEWAVE_GDRIVE_CLIENT_ID" //nolint:gosec // env var name, not a credential.
	// gdriveClientSecretEnv is the environment variable holding the user's
	// Google Cloud OAuth client secret.
	gdriveClientSecretEnv = "SPACEWAVE_GDRIVE_CLIENT_SECRET" //nolint:gosec // env var name, not a credential.
)

// gdriveSetupGuideLines are the Google Cloud Console steps shown before asking
// for a Google Drive OAuth client ID and client secret.
var gdriveSetupGuideLines = []string{
	"Google Drive uses your own Google Cloud OAuth app (no shared credentials):",
	"  1. Open https://console.cloud.google.com/ and create or select a project.",
	"  2. Enable the Google Drive API:",
	"     https://console.cloud.google.com/apis/library/drive.googleapis.com",
	"  3. Configure the OAuth consent screen (Google Auth Platform -> Audience):",
	"     choose External, then publish \"In production\" so refresh tokens do",
	"     not expire after 7 days (or add yourself as a test user for testing).",
	"  4. Create an OAuth client (Google Auth Platform -> Clients -> Create):",
	"     Application type: \"TVs and Limited Input devices\".",
	"  5. Paste the Client ID and Client Secret below.",
}

// gdriveAddArgs holds the flags of storage add gdrive.
type gdriveAddArgs struct {
	clientID     string
	clientSecret string
	folderID     string
	folderName   string
	reuse        string
	accountLabel string
	setDefault   bool
}

// gdriveAddCalls are the session calls storage add gdrive makes.
type gdriveAddCalls struct {
	// findBackend resolves a saved backend by name or id.
	findBackend func(ctx context.Context, name string) (*account_settings.StorageBackend, error)
	// addBackend submits the AddStorageBackend RPC.
	addBackend func(ctx context.Context, req *s4wave_session.AddStorageBackendRequest) (*s4wave_session.AddStorageBackendResponse, error)
}

// newStorageAddGdriveCommand builds the storage add gdrive command.
func newStorageAddGdriveCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var args gdriveAddArgs
	return &cli.Command{
		Name:      "gdrive",
		Usage:     "add a Google Drive folder",
		ArgsUsage: "<name>",
		Description: "Signs in to Google Drive with your own Google Cloud OAuth app using a\n" +
			"device code: open the printed page on any device and enter the code.\n" +
			"When --client-id or --client-secret is omitted in a terminal, walks you\n" +
			"through creating a \"TVs and Limited Input devices\" OAuth client on\n" +
			"Google Cloud. The app sees only the files it creates. Creates the folder\n" +
			"(Spacewave by default) in My Drive unless --folder-id names one, and\n" +
			"saves the backend only after it lists the folder.\n" +
			"--reuse-token copies the sign-in of a saved Google Drive backend instead.",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "client-id",
				Usage:       "Google Cloud OAuth client ID (TVs and Limited Input devices)",
				EnvVars:     []string{gdriveClientIDEnv},
				Destination: &args.clientID,
			},
			&cli.StringFlag{
				Name:        "client-secret",
				Usage:       "Google Cloud OAuth client secret",
				EnvVars:     []string{gdriveClientSecretEnv},
				Destination: &args.clientSecret,
			},
			&cli.StringFlag{
				Name:        "folder-id",
				Usage:       "id of an existing folder the app created to hold the backups",
				Destination: &args.folderID,
			},
			&cli.StringFlag{
				Name:        "folder-name",
				Usage:       "name of the folder to find or create in My Drive",
				Value:       defaultGdriveFolder,
				Destination: &args.folderName,
			},
			&cli.StringFlag{
				Name:        "reuse-token",
				Usage:       "name of a saved Google Drive backend whose sign-in to reuse",
				Destination: &args.reuse,
			},
			&cli.StringFlag{
				Name:        "account-label",
				Usage:       "label of the Google account, such as its email address",
				Destination: &args.accountLabel,
			},
			&cli.BoolFlag{
				Name:        "default",
				Usage:       "place new Spaces on this backend",
				Destination: &args.setDefault,
			},
			outputFlag(),
		},
		Action: func(c *cli.Context) error {
			// Require a name and, for a new sign-in, resolve the user's OAuth client.
			name := c.Args().First()
			if name == "" {
				return errors.New("backend name required")
			}
			format := c.String("output")
			promptOut := io.Writer(os.Stdout)
			if format == "json" || format == "yaml" {
				promptOut = os.Stderr
			}
			var flow *block_store_gdrive.DeviceFlow
			if args.reuse == "" {
				oauthClient, err := promptGdriveOAuthClient(
					os.Stdin,
					promptOut,
					int(os.Stdin.Fd()),
					block_store_gdrive.OAuthClient{
						ClientID:     args.clientID,
						ClientSecret: args.clientSecret,
					},
					true,
				)
				if err != nil {
					return err
				}
				args.clientID = oauthClient.ClientID
				args.clientSecret = oauthClient.ClientSecret
				flow, err = block_store_gdrive.NewDeviceFlow(oauthClient)
				if err != nil {
					return err
				}
			}

			// Sign in and add the backend through the mounted session.
			return withSession(c, *statePath, *sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
				calls := gdriveAddCalls{
					findBackend: func(ctx context.Context, name string) (*account_settings.StorageBackend, error) {
						return findStorageBackend(ctx, sess, name)
					},
					addBackend: sess.AddStorageBackend,
				}
				return runStorageAddGdrive(ctx, os.Stdout, format, name, &args, flow, calls)
			})
		},
	}
}

// runStorageAddGdrive signs in with flow, or takes the sign-in of the backend
// args names to reuse, and adds the Drive backend. It writes the sign-in
// prompt and the result to out, the prompt to stderr instead when format
// asks for structured output. The refresh token goes only into the request.
func runStorageAddGdrive(
	ctx context.Context,
	out io.Writer,
	format, name string,
	args *gdriveAddArgs,
	flow *block_store_gdrive.DeviceFlow,
	calls gdriveAddCalls,
) error {
	// Describe the location: the named folder, or the one to find or create.
	structured := format == "json" || format == "yaml"
	req := &s4wave_session.AddStorageBackendRequest{
		DisplayName: name,
		Gdrive: &account_settings.GdriveLocation{
			RootFolderId: args.folderID,
			AccountLabel: args.accountLabel,
		},
		SetDefault: args.setDefault,
	}
	if args.folderID == "" {
		if args.folderName == "" {
			return errors.New("name a folder with --folder-id or --folder-name")
		}
		req.GdriveCreateFolder = args.folderName
	}

	// Take the saved backend's sign-in, or sign in with a device code.
	if args.reuse != "" {
		source, err := calls.findBackend(ctx, args.reuse)
		if err != nil {
			return err
		}
		if source.GetGdrive().SizeVT() == 0 {
			return errors.Errorf("storage backend %q is not a google drive backend", args.reuse)
		}
		req.ReuseCredentialBackendId = source.GetId()
	} else {
		prompt := out
		if structured {
			prompt = os.Stderr
		}
		refreshToken, err := runGdriveSignIn(ctx, prompt, flow)
		if err != nil {
			return err
		}
		clientID := args.clientID
		clientSecret := args.clientSecret
		if flow != nil && flow.Config != nil {
			if clientID == "" {
				clientID = flow.Config.ClientID
			}
			if clientSecret == "" {
				clientSecret = flow.Config.ClientSecret
			}
		}
		req.Credentials = &block_store_s3.Credentials{
			GdriveRefreshToken: refreshToken,
			GdriveClientId:     clientID,
			GdriveClientSecret: clientSecret,
		}
	}

	// Save the backend after the daemon checks the folder.
	resp, err := calls.addBackend(ctx, req)
	if err != nil {
		return errors.Wrap(err, "add storage backend")
	}

	// Render structured output when --output json/yaml is requested.
	if structured {
		data, err := resp.MarshalJSON()
		if err != nil {
			return err
		}
		if err := formatOutput(data, format); err != nil {
			return err
		}
		return checkResultError(resp.GetCheck())
	}

	// Report a failed check or confirm the saved backend.
	if resp.GetStorageBackendId() == "" {
		return checkResultError(resp.GetCheck())
	}
	where := "folder " + args.folderID
	if args.folderID == "" {
		where = "folder " + args.folderName + " in My Drive"
	}
	_, err = io.WriteString(out, "added "+name+": Google Drive "+where+"\n")
	return err
}

// runGdriveSignIn runs a Google Drive device sign-in: it prints the page and
// code the user enters, waits for the approval, and returns the refresh
// token. The token is never written to out.
func runGdriveSignIn(ctx context.Context, out io.Writer, flow *block_store_gdrive.DeviceFlow) (string, error) {
	// Ask Google for a device code and show it.
	code, err := flow.Start(ctx)
	if err != nil {
		return "", err
	}
	msg := "To sign in to Google Drive, open " + code.VerificationURL + "\n" +
		"and enter the code " + code.UserCode + "\n" +
		"Waiting for approval...\n"
	if _, err := io.WriteString(out, msg); err != nil {
		return "", err
	}

	// Wait for the approval; a denial and an expired code end the command.
	tok, err := flow.Poll(ctx, code)
	switch {
	case errors.Is(err, block_store_gdrive.ErrAccessDenied):
		return "", errors.New("google drive sign-in was denied: nothing was added")
	case errors.Is(err, block_store_gdrive.ErrDeviceCodeExpired):
		return "", errors.New("google drive sign-in code expired before it was approved: run the command again")
	case err != nil:
		return "", err
	}
	if _, err := io.WriteString(out, "Signed in to Google Drive.\n"); err != nil {
		return "", err
	}
	return tok.RefreshToken, nil
}

// promptGdriveOAuthClient returns existing when both fields are populated, or
// walks an interactive terminal user through creating a Google Cloud OAuth
// client and reads any missing Client ID and Client Secret.
func promptGdriveOAuthClient(
	in io.Reader,
	out io.Writer,
	stdinFD int,
	existing block_store_gdrive.OAuthClient,
	showGuide bool,
) (block_store_gdrive.OAuthClient, error) {
	// Return immediately when both fields are already supplied.
	client := block_store_gdrive.OAuthClient{
		ClientID:     strings.TrimSpace(existing.ClientID),
		ClientSecret: strings.TrimSpace(existing.ClientSecret),
	}
	if client.ClientID != "" && client.ClientSecret != "" {
		return client, nil
	}

	// Non-interactive callers must pass flags or environment variables.
	if stdinFD < 0 || !term.IsTerminal(stdinFD) {
		return block_store_gdrive.OAuthClient{}, errors.Wrap(
			block_store_gdrive.ErrOAuthNotConfigured,
			"pass --client-id and --client-secret (or set "+gdriveClientIDEnv+" and "+gdriveClientSecretEnv+"), or run in a terminal for the setup walkthrough",
		)
	}

	// Print the Google Cloud Console walkthrough when requested.
	if showGuide {
		if _, err := io.WriteString(out, strings.Join(gdriveSetupGuideLines, "\n")+"\n\n"); err != nil {
			return block_store_gdrive.OAuthClient{}, err
		}
	}

	// Prompt for the Client ID when omitted.
	reader := bufio.NewReader(in)
	if client.ClientID == "" {
		if _, err := io.WriteString(out, "Google OAuth Client ID: "); err != nil {
			return block_store_gdrive.OAuthClient{}, err
		}
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return block_store_gdrive.OAuthClient{}, err
		}
		client.ClientID = strings.TrimSpace(line)
	}

	// Prompt for the Client Secret without echoing it to the terminal.
	if client.ClientSecret == "" {
		if _, err := io.WriteString(out, "Google OAuth Client Secret: "); err != nil {
			return block_store_gdrive.OAuthClient{}, err
		}
		secretBytes, err := term.ReadPassword(stdinFD)
		_, _ = io.WriteString(out, "\n")
		if err != nil {
			return block_store_gdrive.OAuthClient{}, err
		}
		client.ClientSecret = strings.TrimSpace(string(secretBytes))
	}

	// Validate both fields before starting the device flow.
	if client.ClientID == "" || client.ClientSecret == "" {
		return block_store_gdrive.OAuthClient{}, block_store_gdrive.ErrOAuthNotConfigured
	}
	return client, nil
}
