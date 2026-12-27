//go:build !js

package spacewave_cli

import (
	"bufio"
	"context"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"golang.org/x/term"
)

// s3Presets lists the endpoint presets accepted by storage add s3.
var s3Presets = []string{"aws", "r2", "b2", "minio", "custom"}

// s3AddArgs holds the flags of storage add s3.
type s3AddArgs struct {
	preset     string
	endpoint   string
	region     string
	bucket     string
	prefix     string
	publicURL  string
	accountID  string
	insecure   bool
	setDefault bool
}

// newStorageCommand builds the storage command group.
func newStorageCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	var statePath string
	var sessionIdx uint
	return &cli.Command{
		Name:  "storage",
		Usage: "manage the account's storage backends",
		Flags: clientFlags(&statePath, &sessionIdx),
		Subcommands: []*cli.Command{
			newStorageAddCommand(&statePath, &sessionIdx),
			newStorageListCommand(&statePath, &sessionIdx),
			newStorageTestCommand(&statePath, &sessionIdx),
			newStorageDefaultCommand(&statePath, &sessionIdx),
			newStoragePricingCommand(&statePath, &sessionIdx),
			newStorageRemoveCommand(&statePath, &sessionIdx),
		},
	}
}

// newStorageAddCommand builds the storage add command group.
func newStorageAddCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var args s3AddArgs
	return &cli.Command{
		Name:  "add",
		Usage: "add a storage backend (runs an interactive wizard when called with no arguments)",
		Action: func(c *cli.Context) error {
			if c.Args().Present() {
				return errors.Errorf("unknown storage backend type %q (supported: s3, gdrive)", c.Args().First())
			}
			return runStorageAddWizard(c, *statePath, *sessionIdx)
		},
		Subcommands: []*cli.Command{newStorageAddGdriveCommand(statePath, sessionIdx), {
			Name:      "s3",
			Usage:     "add an S3-compatible bucket",
			ArgsUsage: "<name>",
			Description: "Reads the access key from AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY\n" +
				"(and AWS_SESSION_TOKEN when set), otherwise from standard input: the\n" +
				"access key id on the first line and the secret on the second. Saves\n" +
				"the backend only after writing, reading, and deleting a probe object.",
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:        "preset",
					Usage:       "endpoint preset: " + strings.Join(s3Presets, ", "),
					Value:       "custom",
					Destination: &args.preset,
				},
				&cli.StringFlag{
					Name:        "bucket",
					Usage:       "bucket name",
					Required:    true,
					Destination: &args.bucket,
				},
				&cli.StringFlag{
					Name:        "region",
					Usage:       "bucket region (aws and b2 build the endpoint from it)",
					Destination: &args.region,
				},
				&cli.StringFlag{
					Name:        "endpoint",
					Usage:       "endpoint host[:port], overriding the preset",
					Destination: &args.endpoint,
				},
				&cli.StringFlag{
					Name:        "account-id",
					Usage:       "Cloudflare account id for the r2 preset",
					Destination: &args.accountID,
				},
				&cli.StringFlag{
					Name:        "prefix",
					Usage:       "object key prefix inside the bucket",
					Destination: &args.prefix,
				},
				&cli.StringFlag{
					Name:        "public-url",
					Usage:       "public-read base URL serving this bucket for public Spaces",
					Destination: &args.publicURL,
				},
				&cli.BoolFlag{
					Name:        "insecure",
					Usage:       "connect without TLS (the minio preset sets this)",
					Destination: &args.insecure,
				},
				&cli.BoolFlag{
					Name:        "default",
					Usage:       "place new Spaces on this backend",
					Destination: &args.setDefault,
				},
				outputFlag(),
			},
			Action: func(c *cli.Context) error {
				// Validate the backend name and collect its location and credentials.
				name := c.Args().First()
				if name == "" {
					return errors.New("backend name required")
				}
				location, err := args.location()
				if err != nil {
					return err
				}
				creds, err := readS3Credentials()
				if err != nil {
					return err
				}
				return submitAddS3StorageBackend(c, *statePath, *sessionIdx, name, location, creds, args.setDefault)
			},
		}},
	}
}

// submitAddS3StorageBackend probes and saves an S3 storage backend on the
// selected session, formatting the result according to the --output flag.
func submitAddS3StorageBackend(
	c *cli.Context,
	statePath string,
	sessionIdx uint,
	name string,
	location *account_settings.S3Location,
	creds *block_store_s3.Credentials,
	setDefault bool,
) error {
	// Add the storage backend through the mounted session.
	return withSession(c, statePath, sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
		// Submit the AddStorageBackend RPC to probe and save the bucket.
		resp, err := sess.AddStorageBackend(ctx, &s4wave_session.AddStorageBackendRequest{
			DisplayName: name,
			S3:          location,
			Credentials: creds,
			SetDefault:  setDefault,
		})
		if err != nil {
			return errors.Wrap(err, "add storage backend")
		}

		// Render structured output when --output json/yaml is requested.
		if format := c.String("output"); format == "json" || format == "yaml" {
			data, err := resp.MarshalJSON()
			if err != nil {
				return err
			}
			if err := formatOutput(data, format); err != nil {
				return err
			}
			return checkResultError(resp.GetCheck())
		}

		// Report probe failure or confirm the saved backend.
		if resp.GetStorageBackendId() == "" {
			return checkResultError(resp.GetCheck())
		}
		os.Stdout.WriteString("added " + name + ": " + location.GetBucket() + " on " + location.GetEndpoint() + "\n")
		return nil
	})
}

// location builds the S3 location from the preset and flags.
func (a *s3AddArgs) location() (*account_settings.S3Location, error) {
	location := &account_settings.S3Location{
		Endpoint:     a.endpoint,
		Region:       a.region,
		Bucket:       a.bucket,
		ObjectPrefix: a.prefix,
		DisableSsl:   a.insecure,
		PublicUrl:    a.publicURL,
	}
	switch a.preset {
	case "aws":
		if location.Region == "" {
			location.Region = "us-east-1"
		}
		if location.Endpoint == "" {
			location.Endpoint = "s3." + location.Region + ".amazonaws.com"
		}
	case "r2":
		location.Region = "auto"
		if location.Endpoint == "" {
			if a.accountID == "" {
				return nil, errors.New("the r2 preset needs --account-id or --endpoint")
			}
			location.Endpoint = a.accountID + ".r2.cloudflarestorage.com"
		}
	case "b2":
		if location.Endpoint == "" {
			if location.Region == "" {
				return nil, errors.New("the b2 preset needs --region, such as us-west-004")
			}
			location.Endpoint = "s3." + location.Region + ".backblazeb2.com"
		}
	case "minio":
		if location.Endpoint == "" {
			location.Endpoint = "127.0.0.1:9000"
		}
		location.DisableSsl = true
	case "custom":
		if location.Endpoint == "" {
			return nil, errors.New("the custom preset needs --endpoint")
		}
	default:
		return nil, errors.Errorf("unknown preset %q: use one of %s", a.preset, strings.Join(s3Presets, ", "))
	}
	return location, nil
}

// readS3Credentials reads the access key from the standard environment
// variables, or else from standard input, prompting when it is a terminal.
func readS3Credentials() (*block_store_s3.Credentials, error) {
	// List the storage backends through the mounted session.
	accessKeyID, secret := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY")
	if accessKeyID != "" && secret != "" {
		return &block_store_s3.Credentials{
			AccessKeyId:     accessKeyID,
			SecretAccessKey: secret,
			Token:           os.Getenv("AWS_SESSION_TOKEN"),
		}, nil
	}

	// Prompt on a terminal without echoing the secret.
	stdin := int(os.Stdin.Fd())
	if term.IsTerminal(stdin) {
		os.Stderr.WriteString("Access key ID: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			return nil, errors.Wrap(err, "read access key id")
		}
		os.Stderr.WriteString("Secret access key: ")
		secretData, err := term.ReadPassword(stdin)
		os.Stderr.WriteString("\n")
		if err != nil {
			return nil, errors.Wrap(err, "read secret access key")
		}
		accessKeyID, secret = strings.TrimSpace(line), string(secretData)
	} else {
		scanner := bufio.NewScanner(os.Stdin)
		if scanner.Scan() {
			accessKeyID = strings.TrimSpace(scanner.Text())
		}
		if scanner.Scan() {
			secret = strings.TrimSpace(scanner.Text())
		}
		if err := scanner.Err(); err != nil {
			return nil, errors.Wrap(err, "read credentials")
		}
	}
	if accessKeyID == "" || secret == "" {
		return nil, errors.New("access key id and secret access key are required")
	}
	return &block_store_s3.Credentials{AccessKeyId: accessKeyID, SecretAccessKey: secret}, nil
}

// newStorageListCommand builds the storage list command.
func newStorageListCommand(statePath *string, sessionIdx *uint) *cli.Command {
	return &cli.Command{
		Name:  "list",
		Usage: "list storage backends and the Spaces placed on each",
		Flags: []cli.Flag{outputFlag()},
		Action: func(c *cli.Context) error {
			return withSession(c, *statePath, *sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
				// Check the storage backend through the mounted session.
				resp, err := readStorageBackends(ctx, sess)
				if err != nil {
					return err
				}
				if format := c.String("output"); format == "json" || format == "yaml" {
					data, err := resp.MarshalJSON()
					if err != nil {
						return err
					}
					return formatOutput(data, format)
				}
				if len(resp.GetStorageBackends()) == 0 {
					os.Stdout.WriteString("no storage backends; Spaces use the account's own storage\n")
					return nil
				}
				rows := [][]string{{"NAME", "BUCKET", "ENDPOINT", "SPACES", "DEFAULT"}}
				for _, info := range resp.GetStorageBackends() {
					backend := info.GetBackend()
					isDefault := ""
					if backend.GetId() == resp.GetDefaultStorageBackendId() {
						isDefault = "yes"
					}
					bucket, endpoint := backend.GetS3().GetBucket(), backend.GetS3().GetEndpoint()
					if location := backend.GetGdrive(); location.SizeVT() != 0 {
						bucket, endpoint = location.GetRootFolderId(), "Google Drive"
					}
					rows = append(rows, []string{
						backend.GetDisplayName(),
						bucket,
						endpoint,
						strconv.Itoa(len(info.GetPlacedSpaces())),
						isDefault,
					})
				}
				writeTable(os.Stdout, "", rows)
				return nil
			})
		},
	}
}

// newStorageTestCommand builds the storage test command.
func newStorageTestCommand(statePath *string, sessionIdx *uint) *cli.Command {
	return &cli.Command{
		Name:      "test",
		Usage:     "check a backend with a probe object and measure what it holds",
		ArgsUsage: "<name>",
		Flags:     []cli.Flag{outputFlag()},
		Action: func(c *cli.Context) error {
			return withStorageBackend(c, *statePath, *sessionIdx, func(
				ctx context.Context,
				sess *s4wave_session.Session,
				backend *account_settings.StorageBackend,
			) error {
				// Validate the Space and destination arguments.
				resp, err := sess.CheckStorageBackend(ctx, &s4wave_session.CheckStorageBackendRequest{StorageBackendId: backend.GetId()})
				if err != nil {
					return errors.Wrap(err, "check storage backend")
				}
				if format := c.String("output"); format == "json" || format == "yaml" {
					data, err := resp.MarshalJSON()
					if err != nil {
						return err
					}
					if err := formatOutput(data, format); err != nil {
						return err
					}
					return checkResultError(resp.GetResult())
				}
				if err := checkResultError(resp.GetResult()); err != nil {
					return err
				}
				os.Stdout.WriteString(backend.GetDisplayName() + ": ok, " + formatObjectUsage(resp.GetResult()) + "\n")
				return nil
			})
		},
	}
}

// newStorageDefaultCommand builds the storage default command.
func newStorageDefaultCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var none bool
	return &cli.Command{
		// Resolve the space and destination backend.
		Name:      "default",
		Usage:     "choose the backend new Spaces use",
		ArgsUsage: "<name>",
		Flags: []cli.Flag{&cli.BoolFlag{
			Name:        "none",
			Usage:       "return new Spaces to the account's own storage",
			Destination: &none,
		}},
		Action: func(c *cli.Context) error {
			if none {
				if c.Args().Present() {
					return errors.New("--none takes no backend name")
				}
				return withSession(c, *statePath, *sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
					// Stream the storage move progress to the output.
					if err := sess.SetDefaultStorageBackend(ctx, ""); err != nil {
						return errors.Wrap(err, "clear default storage backend")
					}
					os.Stdout.WriteString("new Spaces use the account's own storage\n")
					return nil
				})
			}
			return withStorageBackend(c, *statePath, *sessionIdx, func(
				ctx context.Context,
				sess *s4wave_session.Session,
				backend *account_settings.StorageBackend,
			) error {
				if err := sess.SetDefaultStorageBackend(ctx, backend.GetId()); err != nil {
					return errors.Wrap(err, "set default storage backend")
				}
				os.Stdout.WriteString("new Spaces use " + backend.GetDisplayName() + "\n")
				return nil
			})
		},
	}
}

// priceFlags lists the flags of storage pricing that set one price.
var priceFlags = []string{"storage", "egress", "class-a", "class-b", "min-storage-days"}

// newStoragePricingCommand builds the storage pricing command.
func newStoragePricingCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var reset bool
	return &cli.Command{
		Name:      "pricing",
		Usage:     "show or override the prices storage reclaim weighs",
		ArgsUsage: "<name>",
		Description: "Storage reclaim rewrites a packfile only when the storage it frees\n" +
			"costs more than the requests and egress of rewriting it. The prices\n" +
			"default to the published list of the service the endpoint names.\n" +
			"Override them when the bill differs, such as free egress to a\n" +
			"device in the bucket's region. Unset prices keep their current value.",
		Flags: []cli.Flag{
			outputFlag(),
			&cli.Float64Flag{Name: "storage", Usage: "dollars per GiB stored for a month"},
			&cli.Float64Flag{Name: "egress", Usage: "dollars per GiB read out of the service"},
			&cli.Float64Flag{Name: "class-a", Usage: "dollars per million PUT or LIST requests"},
			&cli.Float64Flag{Name: "class-b", Usage: "dollars per million GET requests"},
			&cli.UintFlag{Name: "min-storage-days", Usage: "days billed for an object deleted sooner"},
			&cli.BoolFlag{
				Name:        "reset",
				Usage:       "return to the published prices of the endpoint's service",
				Destination: &reset,
			},
		},
		Action: func(c *cli.Context) error {
			return withStorageBackend(c, *statePath, *sessionIdx, func(
				ctx context.Context,
				sess *s4wave_session.Session,
				backend *account_settings.StorageBackend,
			) error {
				// Build the new price list from the flags.
				pricing := backend.GetS3().GetPricing()
				set := slices.ContainsFunc(priceFlags, c.IsSet)
				if reset && set {
					return errors.New("--reset takes no prices")
				}
				if set {
					var err error
					pricing, err = applyPriceFlags(c, effectivePricing(backend))
					if err != nil {
						return err
					}
				}
				if reset {
					pricing = nil
				}

				// Record it.
				if reset || set {
					if err := sess.SetStorageBackendPricing(ctx, backend.GetId(), pricing); err != nil {
						return errors.Wrap(err, "set storage backend pricing")
					}
				}

				// Print the prices in effect.
				effective := pricing
				if effective == nil {
					effective = block_store_s3.PricingForEndpoint(backend.GetS3().GetEndpoint())
				}
				if format := c.String("output"); format == "json" || format == "yaml" {
					data, err := effective.MarshalJSON()
					if err != nil {
						return err
					}
					return formatOutput(data, format)
				}
				writePricing(backend.GetDisplayName(), effective, pricing != nil)
				return nil
			})
		},
	}
}

// effectivePricing returns the price list storage reclaim uses for backend:
// its override, or the published prices of its endpoint's service.
func effectivePricing(backend *account_settings.StorageBackend) *block_store_s3.Pricing {
	if pricing := backend.GetS3().GetPricing(); pricing.SizeVT() != 0 {
		return pricing
	}
	return block_store_s3.PricingForEndpoint(backend.GetS3().GetEndpoint())
}

// applyPriceFlags returns a copy of pricing with the prices the flags set.
func applyPriceFlags(c *cli.Context, pricing *block_store_s3.Pricing) (*block_store_s3.Pricing, error) {
	// Set each price given.
	pricing = pricing.CloneVT()
	if c.IsSet("storage") {
		pricing.StorageGbMonth = c.Float64("storage")
	}
	if c.IsSet("egress") {
		pricing.EgressGb = c.Float64("egress")
	}
	if c.IsSet("class-a") {
		pricing.ClassAPerMillion = c.Float64("class-a")
	}
	if c.IsSet("class-b") {
		pricing.ClassBPerMillion = c.Float64("class-b")
	}

	// Bound the minimum storage duration to its field.
	if c.IsSet("min-storage-days") {
		days := c.Uint("min-storage-days")
		if days > math.MaxUint32 {
			return nil, errors.New("--min-storage-days is too large")
		}
		pricing.MinStorageDays = uint32(days)
	}
	return pricing, pricing.Validate()
}

// writePricing prints the prices storage reclaim uses for the named backend.
func writePricing(name string, pricing *block_store_s3.Pricing, override bool) {
	source := "published prices of the endpoint's service"
	if override {
		source = "overridden"
	}
	dollars := func(v float64) string { return "$" + strconv.FormatFloat(v, 'f', -1, 64) }
	writeFields(os.Stdout, [][2]string{
		{"Backend", name},
		{"Prices", source},
		{"Storage", dollars(pricing.GetStorageGbMonth()) + " per GiB-month"},
		{"Egress", dollars(pricing.GetEgressGb()) + " per GiB"},
		{"Class A", dollars(pricing.GetClassAPerMillion()) + " per million PUT or LIST requests"},
		{"Class B", dollars(pricing.GetClassBPerMillion()) + " per million GET requests"},
		{"Min storage", strconv.FormatUint(uint64(pricing.GetMinStorageDays()), 10) + " days"},
	})
}

// newStorageRemoveCommand builds the storage remove command.
func newStorageRemoveCommand(statePath *string, sessionIdx *uint) *cli.Command {
	return &cli.Command{
		Name:      "remove",
		Usage:     "remove a backend that holds no Space",
		ArgsUsage: "<name>",
		Action: func(c *cli.Context) error {
			return withStorageBackend(c, *statePath, *sessionIdx, func(
				ctx context.Context,
				sess *s4wave_session.Session,
				backend *account_settings.StorageBackend,
			) error {
				if err := sess.RemoveStorageBackend(ctx, backend.GetId()); err != nil {
					return errors.Wrap(err, "remove "+backend.GetDisplayName())
				}
				os.Stdout.WriteString("removed " + backend.GetDisplayName() + "\n")
				return nil
			})
		},
	}
}

// newSpaceMoveStorageCommand builds the space move-storage command.
func newSpaceMoveStorageCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var accountStorage bool
	return &cli.Command{
		Name:      "move-storage",
		Usage:     "move a Space's blocks to another storage backend",
		ArgsUsage: "<space> <backend>",
		Description: "Copies blocks only the old backend holds to this device, switches the\n" +
			"Space to the new storage, and waits for the upload. Stopping early\n" +
			"leaves the upload running in the background.",
		Flags: []cli.Flag{
			outputFlag(),
			&cli.BoolFlag{
				Name:        "account-storage",
				Usage:       "move the blocks to the account's own storage",
				Destination: &accountStorage,
			},
		},
		Action: func(c *cli.Context) error {
			// Connect to the daemon and mount the selected session.
			spaceArg, backendName := c.Args().Get(0), c.Args().Get(1)
			if accountStorage == (backendName != "") {
				return errors.New("name a backend or pass --account-storage")
			}

			// Connect to the daemon and mount the session.
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Open a canceled watch context and read one backend snapshot.
				spaceID, err := client.resolveSpaceID(ctx, sess, spaceArg)
				if err != nil {
					return err
				}
				var backendID string
				dest := "the account's own storage"
				if backendName != "" {
					backend, err := findStorageBackend(ctx, sess, backendName)
					if err != nil {
						return err
					}
					backendID, dest = backend.GetId(), backend.GetDisplayName()
				}

				// Open a canceled watch context and read one Space storage snapshot.
				strm, err := sess.MoveSpaceStorage(ctx, spaceID, backendID)
				if err != nil {
					return errors.Wrap(err, "move space storage")
				}
				defer strm.Close()
				output := c.String("output")
				for {
					resp, err := strm.Recv()
					if err != nil {
						return errors.Wrap(err, "move space storage")
					}
					if output == "json" || output == "yaml" {
						data, err := resp.MarshalJSON()
						if err != nil {
							return err
						}
						if err := formatOutput(data, output); err != nil {
							return err
						}
					} else {
						os.Stdout.WriteString(formatMoveProgress(resp, dest) + "\n")
					}
					if resp.GetPhase() == s4wave_session.MoveSpaceStoragePhase_MoveSpaceStoragePhase_DONE {
						return nil
					}
				}
			})
		},
	}
}

// formatMoveProgress describes one step of a storage move.
func formatMoveProgress(resp *s4wave_session.MoveSpaceStorageResponse, dest string) string {
	switch resp.GetPhase() {
	case s4wave_session.MoveSpaceStoragePhase_MoveSpaceStoragePhase_FETCH:
		return "copying blocks from the old backend: " +
			strconv.FormatInt(resp.GetBlocksFetched(), 10) + " of " +
			strconv.FormatInt(resp.GetBlocksTotal(), 10)
	case s4wave_session.MoveSpaceStoragePhase_MoveSpaceStoragePhase_UPLOAD:
		desc := "uploading to " + dest + ": " +
			strconv.FormatInt(resp.GetPendingBlocks(), 10) + " blocks (" +
			formatByteCount(resp.GetPendingBytes()) + ") left"
		if uploadErr := resp.GetUploadError(); uploadErr != "" {
			desc += ": " + uploadErr
		}
		return desc
	default:
		return "stored in " + dest
	}
}

// withSession connects to the daemon and mounts the selected session, prompting
// to unlock the account's entity key if the daemon needs it to self-enroll into
// encrypted account settings or Spaces.
func withSession(
	c *cli.Context,
	statePath string,
	sessionIdx uint,
	fn func(ctx context.Context, sess *s4wave_session.Session) error,
) error {
	// Run fn against the mounted session, unlocking the entity key once if needed.
	ctx := c.Context
	return withDaemonSession(ctx, c, statePath, sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
		return client.mountWithEntityUnlock(
			ctx,
			func() (*s4wave_session.Session, func(), error) {
				return sess, func() {}, nil
			},
			func() error {
				return fn(ctx, sess)
			},
		)
	})
}

// withStorageBackend mounts the session and resolves the backend named by
// the first argument.
func withStorageBackend(
	c *cli.Context,
	statePath string,
	sessionIdx uint,
	fn func(ctx context.Context, sess *s4wave_session.Session, backend *account_settings.StorageBackend) error,
) error {
	name := c.Args().First()
	if name == "" {
		return errors.New("backend name required")
	}
	return withSession(c, statePath, sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
		backend, err := findStorageBackend(ctx, sess, name)
		if err != nil {
			return err
		}
		return fn(ctx, sess, backend)
	})
}

// findStorageBackend resolves a backend by display name or id.
func findStorageBackend(ctx context.Context, sess *s4wave_session.Session, name string) (*account_settings.StorageBackend, error) {
	resp, err := readStorageBackends(ctx, sess)
	if err != nil {
		return nil, err
	}
	for _, info := range resp.GetStorageBackends() {
		backend := info.GetBackend()
		if backend.GetDisplayName() == name || backend.GetId() == name {
			return backend, nil
		}
	}
	return nil, errors.Errorf("no storage backend named %q", name)
}

// readStorageBackends reads the current storage backends from the watch.
func readStorageBackends(ctx context.Context, sess *s4wave_session.Session) (*s4wave_session.WatchStorageBackendsResponse, error) {
	// Describe the backend name or account storage fallback.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	strm, err := sess.WatchStorageBackends(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "watch storage backends")
	}
	resp, err := strm.Recv()
	if err != nil {
		return nil, errors.Wrap(err, "read storage backends")
	}
	return resp, nil
}

// readSpaceStorage reads where a Space's blocks are stored, or nil when the
// session's provider does not report the storage placement.
func readSpaceStorage(ctx context.Context, sess *s4wave_session.Session, spaceID string) *s4wave_session.WatchSpaceStorageResponse {
	// Count the pending blocks and describe the upload state.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	strm, err := sess.WatchSpaceStorage(ctx, spaceID)
	if err != nil {
		return nil
	}
	resp, err := strm.Recv()
	if err != nil {
		return nil
	}
	return resp
}

// formatSpaceStorage describes where a Space's blocks are stored and what
// remains to upload. The account's own storage is this device's disk: other
// devices receive the Space through sync, not uploads, so formatSpaceStorage
// reports pending blocks only while a write-back from a former backend drains.
func formatSpaceStorage(storage *s4wave_session.WatchSpaceStorageResponse) string {
	// Describe the backend, or the account's own storage on this device.
	name := storage.GetStorageBackendName()
	settled := name + ", uploaded"
	if name == "" {
		name = "account storage"
		settled = name + ", on this device"
	}
	pending := storage.GetPendingBlocks()
	uploadErr := storage.GetUploadError()
	if pending == 0 && uploadErr == "" {
		return settled
	}
	blocks := " blocks"
	if pending == 1 {
		blocks = " block"
	}

	// Describe the pending block count and upload state.
	desc := name + ", " + strconv.FormatInt(pending, 10) + blocks + " (" +
		formatByteCount(storage.GetPendingBytes()) + ") waiting to upload"
	if uploadErr != "" {
		desc += ": " + uploadErr
	}
	return desc
}

// formatObjectUsage describes what a passing check measured under the
// backend's prefix.
func formatObjectUsage(result *block_store_s3.CheckResult) string {
	usage := result.GetUsage()
	objects := " objects"
	if usage.GetObjects() == 1 {
		objects = " object"
	}
	return "holds " + formatByteCount(usage.GetBytes()) + " in " +
		strconv.FormatInt(usage.GetObjects(), 10) + objects
}

// formatByteCount renders a byte count with a binary unit.
func formatByteCount(size int64) string {
	if size < 1024 {
		return strconv.FormatInt(size, 10) + " B"
	}
	value := float64(size) / 1024
	for _, unit := range []string{"KiB", "MiB", "GiB"} {
		if value < 1024 {
			return strconv.FormatFloat(value, 'f', 1, 64) + " " + unit
		}
		value /= 1024
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " TiB"
}

// checkResultError explains a failed connectivity check, or returns nil.
func checkResultError(result *block_store_s3.CheckResult) error {
	var cause string
	switch result.GetOutcome() {
	case block_store_s3.CheckOutcome_CHECK_OUTCOME_OK:
		return nil
	case block_store_s3.CheckOutcome_CHECK_OUTCOME_UNREACHABLE:
		cause = "cannot reach the endpoint"
	case block_store_s3.CheckOutcome_CHECK_OUTCOME_CREDENTIALS_REJECTED:
		cause = "the endpoint rejected the access key"
	case block_store_s3.CheckOutcome_CHECK_OUTCOME_ACCESS_DENIED:
		cause = "the access key cannot write to this bucket"
	case block_store_s3.CheckOutcome_CHECK_OUTCOME_BUCKET_NOT_FOUND:
		cause = "the bucket does not exist"
	case block_store_s3.CheckOutcome_CHECK_OUTCOME_WRONG_REGION:
		cause = "the bucket is in a different region"
	default:
		cause = "the check failed"
	}
	if detail := result.GetDetail(); detail != "" {
		cause += ": " + detail
	}
	return errors.New("storage check failed: " + cause)
}
