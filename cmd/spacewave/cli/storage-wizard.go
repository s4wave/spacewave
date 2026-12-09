//go:build !js

package spacewave_cli

import (
	"bufio"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"golang.org/x/term"
)

// storageWizardResult holds the answers collected by the interactive storage add wizard.
type storageWizardResult struct {
	name       string
	location   *account_settings.S3Location
	creds      *block_store_s3.Credentials
	setDefault bool
}

// runStorageAddWizard prompts interactively on a terminal for an S3-compatible
// storage backend, probes it, and saves it through the mounted session.
func runStorageAddWizard(c *cli.Context, statePath string, sessionIdx uint) error {
	// Require a terminal when no subcommand or arguments were passed.
	stdin := int(os.Stdin.Fd())
	if !term.IsTerminal(stdin) {
		return cli.ShowSubcommandHelp(c)
	}

	// Collect backend configuration and credentials interactively.
	res, err := collectStorageAddWizard(os.Stdin, os.Stderr, func() (string, error) {
		data, err := term.ReadPassword(stdin)
		os.Stderr.WriteString("\n")
		if err != nil {
			return "", err
		}
		return string(data), nil
	})
	if err != nil {
		return err
	}

	// Probe and save the storage backend on the selected session.
	os.Stderr.WriteString("Checking bucket connectivity...\n")
	return submitAddS3StorageBackend(c, statePath, sessionIdx, res.name, res.location, res.creds, res.setDefault)
}

// collectStorageAddWizard reads storage backend settings from in and writes
// prompts to out. readSecret is called to collect the secret access key when
// AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY are not set in the environment.
func collectStorageAddWizard(
	in io.Reader,
	out io.Writer,
	readSecret func() (string, error),
) (*storageWizardResult, error) {
	// Prompt for the backend display name and provider preset.
	reader := bufio.NewReader(in)
	name, err := promptRequiredLine(reader, out, "Backend name (e.g. my-r2): ")
	if err != nil {
		return nil, err
	}
	preset, err := promptPreset(reader, out)
	if err != nil {
		return nil, err
	}

	// Collect preset-specific endpoint and region fields.
	args := s3AddArgs{preset: preset}
	if err := promptPresetFields(reader, out, &args); err != nil {
		return nil, err
	}

	// Collect bucket name, optional prefix, optional public URL, and default flag.
	if err := promptBucketOptions(reader, out, &args); err != nil {
		return nil, err
	}

	// Build and validate the S3 location from the collected answers.
	location, err := args.location()
	if err != nil {
		return nil, err
	}

	// Read credentials from the environment or prompt for them.
	creds, err := promptS3Credentials(reader, out, readSecret)
	if err != nil {
		return nil, err
	}

	return &storageWizardResult{
		name:       name,
		location:   location,
		creds:      creds,
		setDefault: args.setDefault,
	}, nil
}

// promptPreset asks for one of the supported S3 endpoint presets, defaulting to custom.
func promptPreset(reader *bufio.Reader, out io.Writer) (string, error) {
	// Loop until the user enters a valid preset or accepts the default.
	label := "Provider preset [" + strings.Join(s3Presets, "/") + "] (custom): "
	for {
		val, err := promptOptionalLine(reader, out, label)
		if err != nil {
			return "", err
		}
		if val == "" {
			return "custom", nil
		}
		val = strings.ToLower(val)
		if slices.Contains(s3Presets, val) {
			return val, nil
		}
		_, _ = io.WriteString(out, "Unknown preset "+val+". Choose one of: "+strings.Join(s3Presets, ", ")+"\n")
	}
}

// promptPresetFields collects the endpoint, region, account ID, and TLS flags
// appropriate for args.preset.
func promptPresetFields(reader *bufio.Reader, out io.Writer, args *s3AddArgs) error {
	// Ask only for the fields needed by the chosen preset.
	var err error
	switch args.preset {
	case "aws":
		args.region, err = promptOptionalLine(reader, out, "AWS region (us-east-1): ")
		if err != nil {
			return err
		}
		args.endpoint, err = promptOptionalLine(reader, out, "Endpoint override (optional): ")
		return err
	case "r2":
		args.accountID, err = promptOptionalLine(reader, out, "Cloudflare account ID: ")
		if err != nil {
			return err
		}
		if args.accountID == "" {
			args.endpoint, err = promptRequiredLine(reader, out, "R2 endpoint (host[:port]): ")
			return err
		}
		return nil
	case "b2":
		args.region, err = promptRequiredLine(reader, out, "Backblaze B2 region (e.g. us-west-004): ")
		return err
	case "minio":
		args.endpoint, err = promptOptionalLine(reader, out, "MinIO endpoint (127.0.0.1:9000): ")
		return err
	default:
		args.endpoint, err = promptRequiredLine(reader, out, "S3 endpoint (host[:port]): ")
		if err != nil {
			return err
		}
		args.region, err = promptOptionalLine(reader, out, "Region (optional): ")
		if err != nil {
			return err
		}
		args.insecure, err = promptYesNo(reader, out, "Disable TLS (insecure HTTP)? [y/N]: ", false)
		return err
	}
}

// promptBucketOptions collects the bucket name, optional prefix, optional
// public-read base URL, and whether to make the backend the default.
func promptBucketOptions(reader *bufio.Reader, out io.Writer, args *s3AddArgs) error {
	// Prompt for the required bucket name and optional prefix.
	var err error
	args.bucket, err = promptRequiredLine(reader, out, "Bucket name: ")
	if err != nil {
		return err
	}
	args.prefix, err = promptOptionalLine(reader, out, "Object key prefix (optional): ")
	if err != nil {
		return err
	}

	// Prompt for the optional public-read URL and default-backend choice.
	args.publicURL, err = promptOptionalLine(reader, out, "Public-read base URL (optional, for public Spaces): ")
	if err != nil {
		return err
	}
	args.setDefault, err = promptYesNo(reader, out, "Set as default backend for new Spaces? [y/N]: ", false)
	return err
}

// promptS3Credentials reads S3 credentials from environment variables when set,
// or prompts interactively through reader and readSecret.
func promptS3Credentials(
	reader *bufio.Reader,
	out io.Writer,
	readSecret func() (string, error),
) (*block_store_s3.Credentials, error) {
	// Reuse standard AWS environment variables when both are present.
	accessKeyID, secret := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY")
	if accessKeyID != "" && secret != "" {
		_, _ = io.WriteString(out, "Using credentials from AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY.\n")
		return &block_store_s3.Credentials{
			AccessKeyId:     accessKeyID,
			SecretAccessKey: secret,
			Token:           os.Getenv("AWS_SESSION_TOKEN"),
		}, nil
	}

	// Prompt for the access key ID and hidden secret access key.
	var err error
	accessKeyID, err = promptRequiredLine(reader, out, "Access key ID: ")
	if err != nil {
		return nil, err
	}
	_, _ = io.WriteString(out, "Secret access key: ")
	secret, err = readSecret()
	if err != nil {
		return nil, errors.Wrap(err, "read secret access key")
	}

	// Require a non-empty secret before returning the credentials.
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil, errors.New("secret access key is required")
	}
	return &block_store_s3.Credentials{
		AccessKeyId:     accessKeyID,
		SecretAccessKey: secret,
	}, nil
}

// promptRequiredLine prompts until a non-empty trimmed line is entered.
func promptRequiredLine(reader *bufio.Reader, out io.Writer, label string) (string, error) {
	// Repeat the prompt if the user submits an empty line.
	for {
		val, err := promptOptionalLine(reader, out, label)
		if err != nil {
			return "", err
		}
		if val != "" {
			return val, nil
		}
		_, _ = io.WriteString(out, "A value is required.\n")
	}
}

// promptOptionalLine writes label and reads one trimmed line from reader.
func promptOptionalLine(reader *bufio.Reader, out io.Writer, label string) (string, error) {
	// Write the prompt label and read until newline or EOF.
	_, _ = io.WriteString(out, label)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && line == "" {
		return "", io.EOF
	}
	return strings.TrimSpace(line), nil
}

// promptYesNo asks a yes/no question, returning defaultVal on an empty reply.
func promptYesNo(reader *bufio.Reader, out io.Writer, label string, defaultVal bool) (bool, error) {
	// Read the answer and accept y/yes or n/no.
	val, err := promptOptionalLine(reader, out, label)
	if err != nil {
		return false, err
	}
	if val == "" {
		return defaultVal, nil
	}
	switch strings.ToLower(val) {
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	default:
		return defaultVal, nil
	}
}
