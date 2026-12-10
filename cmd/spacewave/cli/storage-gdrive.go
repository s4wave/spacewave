//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// defaultGdriveFolder is the My Drive folder storage add gdrive creates when
// no folder is named.
const defaultGdriveFolder = "Spacewave"

// gdriveAddArgs holds the flags of storage add gdrive.
type gdriveAddArgs struct {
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
		Description: "Signs in to Google Drive with a device code: open the printed page on\n" +
			"any device and enter the code. The app sees only the files it creates.\n" +
			"Creates the folder (Spacewave by default) in My Drive unless --folder-id\n" +
			"names one, and saves the backend only after it lists the folder.\n" +
			"--reuse-token copies the sign-in of a saved Google Drive backend instead.",
		Flags: []cli.Flag{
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
			// Require a name and, for a new sign-in, the build's OAuth client.
			name := c.Args().First()
			if name == "" {
				return errors.New("backend name required")
			}
			var flow *block_store_gdrive.DeviceFlow
			if args.reuse == "" {
				var err error
				flow, err = block_store_gdrive.NewDeviceFlow()
				if err != nil {
					return err
				}
			}

			// Sign in and add the backend through the mounted session.
			format := c.String("output")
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
		req.Credentials = &block_store_s3.Credentials{GdriveRefreshToken: refreshToken}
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
