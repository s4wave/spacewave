//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"golang.org/x/term"
)

// errWizardCancelled is returned when the user presses Ctrl+C or Ctrl+D.
var errWizardCancelled = errors.New("cancelled")

// wizardPreset describes one S3 provider preset in the TUI selector.
type wizardPreset struct {
	id    string
	label string
	hint  string
}

var wizardPresets = []wizardPreset{
	{id: "r2", label: "Cloudflare R2", hint: "Account ID or S3 API URL"},
	{id: "aws", label: "Amazon S3", hint: "AWS region (default us-east-1)"},
	{id: "b2", label: "Backblaze B2", hint: "B2 region (e.g. us-west-004)"},
	{id: "minio", label: "MinIO", hint: "Local or self-hosted S3 (HTTP)"},
	{id: "custom", label: "Custom S3", hint: "Any S3-compatible endpoint"},
	{id: "gdrive", label: "Google Drive", hint: "Encrypted Space backups (bring your own OAuth app)"},
}

// wizardStep identifies the active screen in the interactive storage wizard.
type wizardStep int

const (
	stepPreset wizardStep = iota
	stepEndpoint
	stepBucket
	stepName
	stepPrefix
	stepPublicURL
	stepDefault
	stepAccessKey
	stepSecretKey
	stepGdriveGuide
	stepGdriveClientID
	stepGdriveClientSecret
	stepGdriveFolder
	stepGdriveAccountLabel
	stepConfirm
)

// storageWizardResult holds the validated answers from the interactive wizard.
type storageWizardResult struct {
	isGdrive     bool
	name         string
	location     *account_settings.S3Location
	creds        *block_store_s3.Credentials
	gdriveArgs   *gdriveAddArgs
	gdriveClient block_store_gdrive.OAuthClient
	setDefault   bool
}

// storageWizardState holds the mutable form state across back/forward navigation.
type storageWizardState struct {
	step               wizardStep
	presetIdx          int
	endpointIn         string
	bucket             string
	name               string
	prefix             string
	publicURL          string
	setDefault         bool
	accessKey          string
	secretKey          string
	envCreds           *block_store_s3.Credentials
	gdriveClientID     string
	gdriveClientSecret string
	gdriveFolderName   string
	gdriveAccountLabel string
	errMsg             string
}

// newStorageWizardState initializes a wizard state, detecting AWS and Google
// Drive environment credentials.
func newStorageWizardState() *storageWizardState {
	// Reuse standard AWS and Google Drive environment credentials when set.
	st := &storageWizardState{
		step:               stepPreset,
		gdriveClientID:     strings.TrimSpace(os.Getenv(gdriveClientIDEnv)),
		gdriveClientSecret: strings.TrimSpace(os.Getenv(gdriveClientSecretEnv)),
		gdriveFolderName:   defaultGdriveFolder,
	}
	if ak, sk := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"); ak != "" && sk != "" {
		st.envCreds = &block_store_s3.Credentials{
			AccessKeyId:     ak,
			SecretAccessKey: sk,
			Token:           os.Getenv("AWS_SESSION_TOKEN"),
		}
	}
	return st
}

// preset returns the currently selected provider preset.
func (s *storageWizardState) preset() wizardPreset {
	return wizardPresets[s.presetIdx]
}

// activeSteps returns the ordered list of steps for the current configuration.
func (s *storageWizardState) activeSteps() []wizardStep {
	// Follow the Google Drive OAuth setup walkthrough when Google Drive is selected.
	if s.preset().id == "gdrive" {
		return []wizardStep{
			stepPreset,
			stepGdriveGuide,
			stepGdriveClientID,
			stepGdriveClientSecret,
			stepGdriveFolder,
			stepName,
			stepGdriveAccountLabel,
			stepConfirm,
		}
	}

	// Skip S3 credential prompts when AWS env credentials are present.
	steps := []wizardStep{
		stepPreset,
		stepEndpoint,
		stepBucket,
		stepName,
		stepPrefix,
		stepPublicURL,
		stepDefault,
	}
	if s.envCreds == nil {
		steps = append(steps, stepAccessKey, stepSecretKey)
	}
	return append(steps, stepConfirm)
}

// stepPosition returns the 1-based index and total count of s.step.
func (s *storageWizardState) stepPosition() (int, int) {
	steps := s.activeSteps()
	for i, st := range steps {
		if st == s.step {
			return i + 1, len(steps)
		}
	}
	return 1, len(steps)
}

// returnToConfirm returns the wizard to the review screen with an error banner.
func (s *storageWizardState) returnToConfirm(msg string) {
	s.step = stepConfirm
	s.errMsg = msg
}

// goBack moves to the previous step in activeSteps, clearing any error banner.
func (s *storageWizardState) goBack() {
	// Find the current step and step backward if not at the start.
	s.errMsg = ""
	steps := s.activeSteps()
	for i, st := range steps {
		if st == s.step && i > 0 {
			s.step = steps[i-1]
			return
		}
	}
}

// goNext validates the current step and advances to the next step.
// Returns done=true when confirmed on stepConfirm.
func (s *storageWizardState) goNext() bool {
	// Clear any prior validation error before checking the current field.
	s.errMsg = ""
	if err := s.validateCurrentStep(); err != nil {
		s.errMsg = err.Error()
		return false
	}

	// Apply smart defaults when advancing past endpoint or bucket.
	s.applyStepAutoFill()
	if s.step == stepConfirm {
		return true
	}

	// Move to the next active step.
	steps := s.activeSteps()
	for i, st := range steps {
		if st == s.step && i+1 < len(steps) {
			s.step = steps[i+1]
			return false
		}
	}
	return false
}

// validateCurrentStep checks that the active step has a valid value.
func (s *storageWizardState) validateCurrentStep() error {
	// Validate required fields for the active step.
	switch s.step {
	case stepEndpoint:
		if (s.preset().id == "r2" || s.preset().id == "b2" || s.preset().id == "custom") && strings.TrimSpace(s.endpointIn) == "" {
			return errors.New("this field is required")
		}
	case stepBucket:
		if strings.TrimSpace(s.bucket) == "" {
			return errors.New("bucket name is required")
		}
	case stepName:
		if strings.TrimSpace(s.name) == "" {
			return errors.New("backend name is required")
		}
	case stepAccessKey:
		if strings.TrimSpace(s.accessKey) == "" {
			return errors.New("access key ID is required")
		}
	case stepSecretKey:
		if strings.TrimSpace(s.secretKey) == "" {
			return errors.New("secret access key is required")
		}
	case stepGdriveClientID:
		if strings.TrimSpace(s.gdriveClientID) == "" {
			return errors.New("Google OAuth client ID is required")
		}
	case stepGdriveClientSecret:
		if strings.TrimSpace(s.gdriveClientSecret) == "" {
			return errors.New("Google OAuth client secret is required")
		}
	case stepConfirm:
		_, err := s.buildResult()
		return err
	case stepPreset, stepPrefix, stepPublicURL, stepDefault, stepGdriveGuide, stepGdriveFolder, stepGdriveAccountLabel:
		// These steps take any value or display instructions.
	}
	return nil
}

// applyStepAutoFill extracts bucket and name suggestions from pasted URLs.
func (s *storageWizardState) applyStepAutoFill() {
	// When a full S3 API URL with a bucket path is pasted, prefill bucket.
	if s.step == stepEndpoint {
		_, parsedBucket, _ := parseEndpointOrURL(s.endpointIn)
		if parsedBucket != "" && strings.TrimSpace(s.bucket) == "" {
			s.bucket = parsedBucket
		}
	}

	// Suggest the bucket name as the default S3 backend display name.
	if s.step == stepBucket && strings.TrimSpace(s.name) == "" && strings.TrimSpace(s.bucket) != "" {
		s.name = strings.TrimSpace(s.bucket)
	}

	// Suggest "gdrive" as the default Google Drive backend display name.
	if s.step == stepGdriveFolder && strings.TrimSpace(s.name) == "" {
		s.name = "gdrive"
	}
}

// buildResult constructs the validated S3 or Google Drive configuration from state.
func (s *storageWizardState) buildResult() (*storageWizardResult, error) {
	// Build the Google Drive result when the Drive preset is selected.
	if s.preset().id == "gdrive" {
		client := block_store_gdrive.OAuthClient{
			ClientID:     strings.TrimSpace(s.gdriveClientID),
			ClientSecret: strings.TrimSpace(s.gdriveClientSecret),
		}
		if client.ClientID == "" || client.ClientSecret == "" {
			return nil, block_store_gdrive.ErrOAuthNotConfigured
		}
		folderName := strings.TrimSpace(s.gdriveFolderName)
		if folderName == "" {
			folderName = defaultGdriveFolder
		}
		return &storageWizardResult{
			isGdrive:     true,
			name:         strings.TrimSpace(s.name),
			gdriveClient: client,
			gdriveArgs: &gdriveAddArgs{
				clientID:     client.ClientID,
				clientSecret: client.ClientSecret,
				folderName:   folderName,
				accountLabel: strings.TrimSpace(s.gdriveAccountLabel),
			},
		}, nil
	}

	// Resolve endpoint, region, TLS, and bucket from preset and input.
	args := s3AddArgs{
		preset:     s.preset().id,
		bucket:     strings.TrimSpace(s.bucket),
		prefix:     strings.TrimSpace(s.prefix),
		publicURL:  strings.TrimSpace(s.publicURL),
		setDefault: s.setDefault,
	}
	host, _, insecure := parseEndpointOrURL(s.endpointIn)
	switch args.preset {
	case "r2":
		if strings.Contains(host, ".") {
			args.endpoint = host
		} else {
			args.accountID = host
		}
	case "aws", "b2":
		args.region = strings.TrimSpace(s.endpointIn)
	case "minio":
		args.endpoint = host
	default:
		args.endpoint = host
		args.insecure = insecure
	}

	// Build the S3Location and attach credentials.
	location, err := args.location()
	if err != nil {
		return nil, err
	}
	creds := s.envCreds
	if creds == nil {
		creds = &block_store_s3.Credentials{
			AccessKeyId:     strings.TrimSpace(s.accessKey),
			SecretAccessKey: strings.TrimSpace(s.secretKey),
		}
	}
	return &storageWizardResult{
		name:       strings.TrimSpace(s.name),
		location:   location,
		creds:      creds,
		setDefault: s.setDefault,
	}, nil
}

// parseEndpointOrURL parses either a bare host/account-id or a full http(s)
// S3 API URL like "https://<acct>.r2.cloudflarestorage.com/<bucket>".
func parseEndpointOrURL(raw string) (host, bucket string, insecure bool) {
	// Return trimmed input directly when it has no URL scheme.
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "://") {
		if idx := strings.IndexByte(trimmed, '/'); idx > 0 {
			return trimmed[:idx], strings.Trim(trimmed[idx+1:], "/"), false
		}
		return trimmed, "", false
	}

	// Parse the URL to extract host, optional first path segment, and TLS mode.
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return trimmed, "", false
	}
	pathSeg := strings.Trim(u.Path, "/")
	if idx := strings.IndexByte(pathSeg, '/'); idx > 0 {
		pathSeg = pathSeg[:idx]
	}
	return u.Host, pathSeg, strings.EqualFold(u.Scheme, "http")
}

// runStorageAddWizard runs the interactive TUI wizard on a terminal, probes
// the bucket, and lets the user edit & retry if the connectivity check fails.
func runStorageAddWizard(c *cli.Context, statePath string, sessionIdx uint) error {
	// Show subcommand help when stdin is not an interactive terminal.
	stdinFD := int(os.Stdin.Fd())
	if !term.IsTerminal(stdinFD) {
		return cli.ShowSubcommandHelp(c)
	}

	// Run the TUI loop, returning to the review step if the probe fails.
	state := newStorageWizardState()
	for {
		res, err := runStorageWizardTUI(stdinFD, os.Stdin, os.Stderr, state)
		if err != nil {
			if errors.Is(err, errWizardCancelled) {
				os.Stderr.WriteString("Cancelled.\n")
				return nil
			}
			return err
		}

		// Probe and save the configured backend through the mounted session.
		if res.isGdrive {
			err = submitAddGdriveStorageBackend(c, statePath, sessionIdx, res.name, res.gdriveArgs, res.gdriveClient)
			if err == nil {
				return nil
			}
			state.returnToConfirm("Google Drive setup failed: " + err.Error())
			continue
		}
		os.Stderr.WriteString("\nChecking bucket connectivity...\n")
		err = submitAddS3StorageBackend(c, statePath, sessionIdx, res.name, res.location, res.creds, res.setDefault)
		if err == nil {
			return nil
		}

		// Keep the user's answers and return to the review step on probe failure.
		state.returnToConfirm("Connectivity check failed: " + err.Error())
	}
}

// submitAddGdriveStorageBackend runs Google device sign-in with client and
// saves the Google Drive backend through the mounted session.
func submitAddGdriveStorageBackend(
	c *cli.Context,
	statePath string,
	sessionIdx uint,
	name string,
	args *gdriveAddArgs,
	client block_store_gdrive.OAuthClient,
) error {
	// Build the device flow from the user's OAuth client.
	flow, err := block_store_gdrive.NewDeviceFlow(client)
	if err != nil {
		return err
	}

	// Sign in and save the backend through the mounted session.
	format := c.String("output")
	return withSession(c, statePath, sessionIdx, func(ctx context.Context, sess *s4wave_session.Session) error {
		calls := gdriveAddCalls{
			findBackend: func(ctx context.Context, backendName string) (*account_settings.StorageBackend, error) {
				return findStorageBackend(ctx, sess, backendName)
			},
			addBackend: sess.AddStorageBackend,
		}
		return runStorageAddGdrive(ctx, os.Stdout, format, name, args, flow, calls)
	})
}

// runStorageWizardTUI enters raw mode on the alternate screen, renders the TUI,
// and returns the result.
func runStorageWizardTUI(
	stdinFD int,
	in io.Reader,
	out io.Writer,
	state *storageWizardState,
) (*storageWizardResult, error) {
	// Enter raw mode, switch to alternate screen, disable bracketed paste, and
	// hide the hardware cursor; always restore on exit.
	oldState, err := term.MakeRaw(stdinFD)
	if err != nil {
		return nil, errors.Wrap(err, "enable raw terminal mode")
	}
	_, _ = io.WriteString(out, "\x1b[?1049h\x1b[?2004l\x1b[?25l")
	defer func() {
		_, _ = io.WriteString(out, "\x1b[?25h\x1b[?1049l")
		_ = term.Restore(stdinFD, oldState)
	}()

	// Render the form and handle keystrokes until confirmed or cancelled.
	buf := make([]byte, 4096)
	for {
		renderWizardFrame(out, state)
		n, err := in.Read(buf)
		if err != nil {
			return nil, err
		}
		done, err := handleWizardInput(state, buf[:n])
		if err != nil {
			return nil, err
		}
		if done {
			return state.buildResult()
		}
	}
}

// handleWizardInput applies one raw input chunk to state.
// Returns done=true when confirmed, or errWizardCancelled on Ctrl+C / Ctrl+D.
func handleWizardInput(s *storageWizardState, chunk []byte) (bool, error) {
	// Strip bracketed paste markers when terminals wrap pasted URLs or keys.
	chunk = bytes.ReplaceAll(chunk, []byte("\x1b[200~"), nil)
	chunk = bytes.ReplaceAll(chunk, []byte("\x1b[201~"), nil)
	isMultiBytePaste := len(chunk) > 1 && chunk[0] != 0x1b && s.isTextStep()

	// Process escape sequences and control bytes in order.
	for i := 0; i < len(chunk); {
		b := chunk[i]
		switch b {
		case 0x03, 0x04: // Ctrl+C / Ctrl+D
			return false, errWizardCancelled
		case '\r', '\n':
			if isMultiBytePaste {
				i++
				continue
			}
			if s.goNext() {
				return true, nil
			}
			i++
		case 0x09: // Tab
			switch s.step {
			case stepPreset:
				s.presetIdx = (s.presetIdx + 1) % len(wizardPresets)
			case stepDefault:
				s.setDefault = !s.setDefault
			}
			i++
		case 0x15: // Ctrl+U clears the active text field
			s.setActiveText("")
			i++
		case 0x16: // Ctrl+V pastes from the system clipboard on text steps
			if s.isTextStep() {
				if pasted := readSystemClipboard(); pasted != "" {
					s.setActiveText(s.activeText() + pasted)
				}
			}
			i++
		case 0x7f, 0x08: // Backspace
			if s.isTextStep() {
				s.deleteLastRune()
			} else {
				s.goBack()
			}
			i++
		case 0x1b: // Escape or ANSI arrow / Shift+Tab sequence
			consumed := handleEscapeSequence(s, chunk[i:])
			i += consumed
		default:
			r, size := utf8.DecodeRune(chunk[i:])
			if r != utf8.RuneError && r >= 0x20 {
				handlePrintableRune(s, r)
			}
			i += size
		}
	}
	return false, nil
}

// readSystemClipboard reads single-line trimmed text from the OS clipboard.
func readSystemClipboard() string {
	// Read clipboard via pbpaste on macOS.
	if runtime.GOOS != "darwin" {
		return ""
	}
	out, err := exec.Command("pbpaste").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(string(out), "\r", ""), "\n", ""))
}

// handleEscapeSequence interprets ESC, arrow keys, and Shift+Tab, consuming
// any full CSI escape sequence so stray bytes never leak into text inputs.
func handleEscapeSequence(s *storageWizardState, seq []byte) int {
	// Bare Escape goes back one step.
	if len(seq) == 1 {
		s.goBack()
		return 1
	}

	// Parse CSI sequences (ESC [ <params> <final byte 0x40..0x7E>).
	if len(seq) >= 3 && seq[1] == '[' {
		end := 2
		for end < len(seq) && (seq[end] < 0x40 || seq[end] > 0x7e) {
			end++
		}
		if end >= len(seq) {
			return len(seq)
		}
		finalByte := seq[end]
		if end == 2 {
			switch finalByte {
			case 'A': // Up arrow
				if s.step == stepPreset {
					s.presetIdx = (s.presetIdx + len(wizardPresets) - 1) % len(wizardPresets)
				} else {
					s.goBack()
				}
			case 'B': // Down arrow
				if s.step == stepPreset {
					s.presetIdx = (s.presetIdx + 1) % len(wizardPresets)
				}
			case 'C', 'D': // Right / Left arrow
				switch s.step {
				case stepPreset:
					if finalByte == 'C' {
						s.presetIdx = (s.presetIdx + 1) % len(wizardPresets)
					} else {
						s.presetIdx = (s.presetIdx + len(wizardPresets) - 1) % len(wizardPresets)
					}
				case stepDefault:
					s.setDefault = !s.setDefault
				}
			case 'Z': // Shift+Tab goes back
				s.goBack()
			}
		}
		return end + 1
	}
	return 1
}

// handlePrintableRune applies one printable character to the active step.
func handlePrintableRune(s *storageWizardState, r rune) {
	// Handle quick selection keys on non-text steps.
	if s.step == stepPreset {
		if r >= '1' && int(r-'1') < len(wizardPresets) {
			s.presetIdx = int(r - '1')
		}
		return
	}
	if s.step == stepDefault {
		switch r {
		case 'y', 'Y':
			s.setDefault = true
		case 'n', 'N':
			s.setDefault = false
		case ' ':
			s.setDefault = !s.setDefault
		}
		return
	}
	if s.isTextStep() {
		s.setActiveText(s.activeText() + string(r))
	}
}

// isTextStep reports whether the current step edits a text buffer.
func (s *storageWizardState) isTextStep() bool {
	switch s.step {
	case stepEndpoint, stepBucket, stepName, stepPrefix, stepPublicURL, stepAccessKey, stepSecretKey,
		stepGdriveClientID, stepGdriveClientSecret, stepGdriveFolder, stepGdriveAccountLabel:
		return true
	default:
		return false
	}
}

// activeText returns the text buffer for the current text step.
func (s *storageWizardState) activeText() string {
	switch s.step {
	case stepEndpoint:
		return s.endpointIn
	case stepBucket:
		return s.bucket
	case stepName:
		return s.name
	case stepPrefix:
		return s.prefix
	case stepPublicURL:
		return s.publicURL
	case stepAccessKey:
		return s.accessKey
	case stepSecretKey:
		return s.secretKey
	case stepGdriveClientID:
		return s.gdriveClientID
	case stepGdriveClientSecret:
		return s.gdriveClientSecret
	case stepGdriveFolder:
		return s.gdriveFolderName
	case stepGdriveAccountLabel:
		return s.gdriveAccountLabel
	default:
		return ""
	}
}

// setActiveText updates the text buffer for the current text step.
func (s *storageWizardState) setActiveText(val string) {
	switch s.step {
	case stepEndpoint:
		s.endpointIn = val
	case stepBucket:
		s.bucket = val
	case stepName:
		s.name = val
	case stepPrefix:
		s.prefix = val
	case stepPublicURL:
		s.publicURL = val
	case stepAccessKey:
		s.accessKey = val
	case stepSecretKey:
		s.secretKey = val
	case stepGdriveClientID:
		s.gdriveClientID = val
	case stepGdriveClientSecret:
		s.gdriveClientSecret = val
	case stepGdriveFolder:
		s.gdriveFolderName = val
	case stepGdriveAccountLabel:
		s.gdriveAccountLabel = val
	case stepPreset, stepDefault, stepGdriveGuide, stepConfirm:
		// Non-text steps hold no text buffer.
	}
}

// deleteLastRune removes the last UTF-8 rune from the active text buffer.
func (s *storageWizardState) deleteLastRune() {
	val := s.activeText()
	if val == "" {
		return
	}
	_, size := utf8.DecodeLastRuneInString(val)
	s.setActiveText(val[:len(val)-size])
}

// renderWizardFrame redraws the TUI frame from the top-left of the alternate screen.
func renderWizardFrame(out io.Writer, s *storageWizardState) {
	// Home cursor, clear screen, and write every line with explicit CRLF.
	lines := buildWizardLines(s)
	var sb strings.Builder
	sb.WriteString("\x1b[H\x1b[2J")
	for i, line := range lines {
		sb.WriteString(line)
		if i+1 < len(lines) {
			sb.WriteString("\r\n")
		}
	}
	_, _ = io.WriteString(out, sb.String())
}

// buildWizardLines formats the header, step content, validation banner, and
// keybinding footer for the current wizard state.
func buildWizardLines(s *storageWizardState) []string {
	// Draw the title and step progress bar.
	pos, total := s.stepPosition()
	lines := []string{
		fmt.Sprintf("\x1b[1;36mAdd Storage Backend\x1b[0m  \x1b[2mStep %d/%d\x1b[0m", pos, total),
		"",
	}

	// Render the active step prompt or summary.
	lines = append(lines, buildStepBodyLines(s)...)

	// Append any validation or probe error banner and the key hint bar.
	if s.errMsg != "" {
		lines = append(lines, "", "\x1b[31m! "+s.errMsg+"\x1b[0m")
	}
	lines = append(lines, "", "\x1b[2mEnter: next  ·  Esc / Shift+Tab: back  ·  Ctrl+U: clear  ·  Ctrl+C: cancel\x1b[0m")
	return lines
}

// buildStepBodyLines renders the interactive body of the active step.
func buildStepBodyLines(s *storageWizardState) []string {
	// Dispatch by active step.
	switch s.step {
	case stepPreset:
		out := []string{"\x1b[1mSelect storage provider:\x1b[0m"}
		for i, p := range wizardPresets {
			cursor := "  "
			style := ""
			if i == s.presetIdx {
				cursor = "\x1b[36m❯ \x1b[0m"
				style = "\x1b[1m"
			}
			out = append(out, fmt.Sprintf("%s%s%d. %-14s\x1b[0m \x1b[2m%s\x1b[0m", cursor, style, i+1, p.label, p.hint))
		}
		return out
	case stepGdriveGuide:
		out := []string{"\x1b[1mSet up your Google Cloud OAuth app:\x1b[0m", ""}
		out = append(out, gdriveSetupGuideLines...)
		out = append(out, "", "\x1b[36mPress Enter once you have your Client ID and Client Secret.\x1b[0m")
		return out
	case stepDefault:
		noStyle, yesStyle := "\x1b[1;36m[No]\x1b[0m", "\x1b[2m Yes \x1b[0m"
		if s.setDefault {
			noStyle, yesStyle = "\x1b[2m No \x1b[0m", "\x1b[1;36m[Yes]\x1b[0m"
		}
		return []string{
			"\x1b[1mSet as default backend for new Spaces?\x1b[0m",
			"  " + yesStyle + "   " + noStyle + "   \x1b[2m(y/n or ←/→)\x1b[0m",
		}
	case stepConfirm:
		return buildConfirmLines(s)
	default:
		label, hint := textStepPrompt(s)
		display := s.activeText()
		if s.step == stepSecretKey || s.step == stepGdriveClientSecret {
			display = strings.Repeat("•", utf8.RuneCountInString(display))
		}
		out := []string{"\x1b[1m" + label + "\x1b[0m"}
		if hint != "" {
			out = append(out, "\x1b[2m"+hint+"\x1b[0m")
		}
		out = append(out, "\x1b[36m❯\x1b[0m "+display+"\x1b[7m \x1b[0m")
		return out
	}
}

// textStepPrompt returns the title and hint text for each text input step.
func textStepPrompt(s *storageWizardState) (string, string) {
	switch s.step {
	case stepEndpoint:
		switch s.preset().id {
		case "r2":
			return "Cloudflare Account ID or S3 API URL", "Paste your account ID or full https://<account>.r2.cloudflarestorage.com/<bucket> URL"
		case "aws":
			return "AWS region", "Leave blank for us-east-1"
		case "b2":
			return "Backblaze B2 region", "For example: us-west-004"
		case "minio":
			return "MinIO endpoint", "Leave blank for 127.0.0.1:9000"
		default:
			return "S3 endpoint", "Host[:port] or full http(s):// URL"
		}
	case stepBucket:
		return "Bucket name", "Target bucket for Space blocks"
	case stepName:
		return "Backend name", "Short friendly name shown in spacewave storage list"
	case stepPrefix:
		return "Object key prefix (optional)", "Leave blank to store blocks at the bucket root"
	case stepPublicURL:
		return "Public-read base URL (optional)", "For public Spaces, e.g. https://pub-xxxx.r2.dev"
	case stepAccessKey:
		return "Access key ID", "S3 access key ID with read/write/delete on this bucket"
	case stepSecretKey:
		return "Secret access key", "Stored encrypted in your account settings Secret (never sent to Spacewave servers)"
	case stepGdriveClientID:
		return "Google OAuth Client ID", "Ends with .apps.googleusercontent.com (Ctrl+V pastes from clipboard)"
	case stepGdriveClientSecret:
		return "Google OAuth Client Secret", "Stored encrypted in your account settings Secret (Ctrl+V pastes from clipboard)"
	case stepGdriveFolder:
		return "My Drive folder name", "Leave blank for Spacewave (created in My Drive if missing)"
	case stepGdriveAccountLabel:
		return "Google account label (optional)", "For example, your Google email address"
	default:
		return "", ""
	}
}

// buildConfirmLines builds the review summary shown before probing the backend.
func buildConfirmLines(s *storageWizardState) []string {
	// Resolve the settings and handle validation errors.
	res, err := s.buildResult()
	if err != nil {
		return []string{"\x1b[1mReview:\x1b[0m", "  " + err.Error()}
	}
	if res.isGdrive {
		lines := []string{
			"\x1b[1mReview Google Drive backend (press Enter to sign in & save):\x1b[0m",
			fmt.Sprintf("  Name:          %s", res.name),
			fmt.Sprintf("  Provider:      %s", s.preset().label),
			fmt.Sprintf("  My Drive dir:  %s", res.gdriveArgs.folderName),
			fmt.Sprintf("  Client ID:     %s", res.gdriveClient.ClientID),
			"  Client Secret: (hidden)",
		}
		if res.gdriveArgs.accountLabel != "" {
			lines = append(lines, fmt.Sprintf("  Account:       %s", res.gdriveArgs.accountLabel))
		}
		return lines
	}

	// Label the S3 credential source and default flag.
	credLabel := res.creds.GetAccessKeyId() + " (secret hidden)"
	if s.envCreds != nil {
		credLabel = res.creds.GetAccessKeyId() + " (from AWS_* env)"
	}
	defLabel := "no"
	if res.setDefault {
		defLabel = "yes"
	}

	// Build the formatted review summary lines.
	lines := []string{
		"\x1b[1mReview storage backend (press Enter to test & save):\x1b[0m",
		fmt.Sprintf("  Name:       %s", res.name),
		fmt.Sprintf("  Provider:   %s", s.preset().label),
		fmt.Sprintf("  Endpoint:   %s", res.location.GetEndpoint()),
		fmt.Sprintf("  Bucket:     %s", res.location.GetBucket()),
	}
	if res.location.GetObjectPrefix() != "" {
		lines = append(lines, fmt.Sprintf("  Prefix:     %s", res.location.GetObjectPrefix()))
	}
	if res.location.GetPublicUrl() != "" {
		lines = append(lines, fmt.Sprintf("  Public URL: %s", res.location.GetPublicUrl()))
	}
	lines = append(lines,
		fmt.Sprintf("  Default:    %s", defLabel),
		fmt.Sprintf("  Access key: %s", credLabel),
	)
	return lines
}
