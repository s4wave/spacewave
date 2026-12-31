// Command matrix-mail sends and reads plain-text messages in a Matrix room
// over HTTPS. It honors HTTPS_PROXY and SSL_CERT_FILE and never accepts or
// prints access tokens on the command line.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
)

const (
	// userAgent identifies requests so reverse proxies that require a User-Agent accept them.
	userAgent = "spacewave-matrix-mail/1.0"
	// maxBodyBytes bounds response payloads read from the homeserver.
	maxBodyBytes = 4 << 20
	// defaultHomeserver is the default Matrix homeserver URL.
	defaultHomeserver = "https://matrix.cjs.zip"
)

// config holds the target room and saved access token written with mode 0600.
type config struct {
	homeserver  string
	userID      string
	accessToken string
	deviceID    string
	roomID      string
}

// client wraps plain HTTPS Matrix client-server API calls.
type client struct {
	baseURL string
	token   string
	http    *http.Client
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "matrix-mail: %v\n", err)
		os.Exit(1)
	}
}

// run dispatches the login, send, and read subcommands.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: matrix-mail <login|send|read> [flags]")
	}
	switch args[0] {
	case "login":
		return runLogin(ctx, args[1:], stdin, stdout)
	case "send":
		return runSend(ctx, args[1:], stdin, stdout)
	case "read":
		return runRead(ctx, args[1:], stdout)
	case "-h", "--help", "help":
		_, err := fmt.Fprintln(stderr, "usage: matrix-mail <login|send|read> [flags]")
		return err
	default:
		return fmt.Errorf("unknown subcommand %q (want login, send, or read)", args[0])
	}
}

// defaultConfigPath returns ~/.config/matrix-mail/config.json.
func defaultConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "matrix-mail", "config.json"), nil
}

// loadConfig reads cfgPath when present; a missing file returns a zero config.
func loadConfig(cfgPath string) (config, error) {
	// Read existing JSON if present, treating a missing file as empty defaults.
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return config{}, nil
		}
		return config{}, err
	}

	// Parse and extract the saved config fields.
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return config{}, fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	return config{
		homeserver:  string(v.GetStringBytes("homeserver")),
		userID:      string(v.GetStringBytes("user_id")),
		accessToken: string(v.GetStringBytes("access_token")),
		deviceID:    string(v.GetStringBytes("device_id")),
		roomID:      string(v.GetStringBytes("room_id")),
	}, nil
}

// saveConfig writes cfg atomically with mode 0600.
func saveConfig(cfgPath string, cfg config) error {
	// Create the parent directory with private permissions before encoding.
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		return err
	}

	// Build JSON via fastjson without reflection.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("homeserver", arena.NewString(cfg.homeserver))
	if cfg.userID != "" {
		obj.Set("user_id", arena.NewString(cfg.userID))
	}
	if cfg.accessToken != "" {
		obj.Set("access_token", arena.NewString(cfg.accessToken))
	}

	// Add optional metadata and replace the file atomically.
	if cfg.deviceID != "" {
		obj.Set("device_id", arena.NewString(cfg.deviceID))
	}
	if cfg.roomID != "" {
		obj.Set("room_id", arena.NewString(cfg.roomID))
	}
	data := append(obj.MarshalTo(nil), '\n')
	return writeFileAtomic(cfgPath, data, 0o600)
}

// writeFileAtomic replaces path via a sibling temp file with explicit mode.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	// Create a sibling temporary file in the destination directory.
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-matrix-mail-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	// Enforce file mode and write the full payload before closing.
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	// Atomically move the completed temporary file into place.
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// resolveAuth merges flags, saved config, and MATRIX_ACCESS_TOKEN without ever
// reading tokens from command-line arguments.
func resolveAuth(cfgPath, serverFlag, roomFlag string) (config, error) {
	// Load saved configuration from the explicit or default path.
	if cfgPath == "" {
		var err error
		cfgPath, err = defaultConfigPath()
		if err != nil {
			return config{}, err
		}
	}
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return config{}, err
	}

	// Apply endpoint, room, and MATRIX_ACCESS_TOKEN overrides.
	if serverFlag != "" {
		cfg.homeserver = serverFlag
	}
	if cfg.homeserver == "" {
		cfg.homeserver = defaultHomeserver
	}
	cfg.homeserver = strings.TrimRight(cfg.homeserver, "/")
	if roomFlag != "" {
		cfg.roomID = roomFlag
	}
	if envTok := strings.TrimSpace(os.Getenv("MATRIX_ACCESS_TOKEN")); envTok != "" {
		cfg.accessToken = envTok
	}

	// Require both an access token and a target room ID.
	if cfg.accessToken == "" {
		return config{}, errors.New("missing access token: run `matrix-mail login` or set MATRIX_ACCESS_TOKEN")
	}
	if cfg.roomID == "" {
		return config{}, errors.New("missing room ID: pass --room or save it in config")
	}
	return cfg, nil
}

// runLogin saves credentials from --password-stdin or --token-stdin into a 0600 config file.
func runLogin(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	// Register config and homeserver flags.
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file path (default ~/.config/matrix-mail/config.json)")
	server := fs.String("server", defaultHomeserver, "Matrix homeserver base URL")
	user := fs.String("user", "", "Matrix username or full user ID (for --password-stdin)")

	// Register credential input flags and parse args.
	room := fs.String("room", "", "default Matrix room ID")
	deviceName := fs.String("device-name", "matrix-mail", "device display name on password login")
	pwStdin := fs.Bool("password-stdin", false, "read login password from stdin")
	tokStdin := fs.Bool("token-stdin", false, "read access token directly from stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Require exactly one stdin credential mode.
	if *pwStdin == *tokStdin {
		return errors.New("pass exactly one of --password-stdin or --token-stdin")
	}

	// Resolve config destination and read the bounded secret from stdin.
	if *cfgPath == "" {
		var err error
		*cfgPath, err = defaultConfigPath()
		if err != nil {
			return err
		}
	}
	secretBytes, err := io.ReadAll(io.LimitReader(stdin, 64<<10))
	if err != nil {
		return err
	}
	secret := strings.TrimSpace(string(secretBytes))
	if secret == "" {
		return errors.New("empty credential on stdin")
	}

	// Verify a supplied token or exchange a password for a new device token.
	cfg := config{
		homeserver: strings.TrimRight(*server, "/"),
		roomID:     *room,
	}
	if *tokStdin {
		cfg.accessToken = secret
		if err := populateWhoami(ctx, &cfg); err != nil {
			return err
		}
	} else {
		if *user == "" {
			return errors.New("--user is required with --password-stdin")
		}
		if err := loginWithPassword(ctx, &cfg, *user, secret, *deviceName); err != nil {
			return err
		}
	}

	// Persist credentials with mode 0600 without echoing the access token.
	if err := saveConfig(*cfgPath, cfg); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "saved %s for %s (device %s)\n", *cfgPath, cfg.userID, cfg.deviceID)
	return err
}

// populateWhoami fills cfg.userID and cfg.deviceID using cfg.accessToken.
func populateWhoami(ctx context.Context, cfg *config) error {
	// Fetch the authenticated identity from the homeserver.
	v, err := newClient(cfg.homeserver, cfg.accessToken).doJSON(ctx, http.MethodGet, "/_matrix/client/v3/account/whoami", nil)
	if err != nil {
		return fmt.Errorf("verify token: %w", err)
	}

	// Record user and device IDs without touching the token.
	cfg.userID = string(v.GetStringBytes("user_id"))
	cfg.deviceID = string(v.GetStringBytes("device_id"))
	return nil
}

// loginWithPassword exchanges user and password for an access token.
func loginWithPassword(ctx context.Context, cfg *config, user, password, deviceName string) error {
	// Encode the m.id.user identifier object.
	var arena fastjson.Arena
	idObj := arena.NewObject()
	idObj.Set("type", arena.NewString("m.id.user"))
	idObj.Set("user", arena.NewString(user))

	// Encode the m.login.password request payload.
	reqObj := arena.NewObject()
	reqObj.Set("type", arena.NewString("m.login.password"))
	reqObj.Set("identifier", idObj)
	reqObj.Set("password", arena.NewString(password))
	reqObj.Set("initial_device_display_name", arena.NewString(deviceName))

	// Post the login request and save the returned session fields.
	v, err := newClient(cfg.homeserver, "").doJSON(ctx, http.MethodPost, "/_matrix/client/v3/login", reqObj.MarshalTo(nil))
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	cfg.userID = string(v.GetStringBytes("user_id"))
	cfg.accessToken = string(v.GetStringBytes("access_token"))
	cfg.deviceID = string(v.GetStringBytes("device_id"))
	return nil
}

// runSend posts one plain-text m.room.message event from --text or stdin.
func runSend(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	// Parse send flags and resolve authentication.
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file path")
	server := fs.String("server", "", "Matrix homeserver base URL override")
	room := fs.String("room", "", "Matrix room ID override")
	text := fs.String("text", "", "message text (omit to read from stdin)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := resolveAuth(*cfgPath, *server, *room)
	if err != nil {
		return err
	}

	// Read message body from --text or stdin.
	msg := *text
	if msg == "" {
		data, err := io.ReadAll(io.LimitReader(stdin, maxBodyBytes))
		if err != nil {
			return err
		}
		msg = strings.TrimRight(string(data), "\r\n")
	}
	if msg == "" {
		return errors.New("message text is empty")
	}

	// Allocate a random transaction ID and endpoint path.
	txnID, err := randomTxnID()
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/_matrix/client/v3/rooms/%s/send/m.room.message/%s",
		url.PathEscape(cfg.roomID), url.PathEscape(txnID))

	// Send the event and print the returned event ID.
	var arena fastjson.Arena
	body := arena.NewObject()
	body.Set("msgtype", arena.NewString("m.text"))
	body.Set("body", arena.NewString(msg))
	v, err := newClient(cfg.homeserver, cfg.accessToken).doJSON(ctx, http.MethodPut, path, body.MarshalTo(nil))
	if err != nil {
		return fmt.Errorf("send message: %w", err)
	}
	_, err = fmt.Fprintln(stdout, string(v.GetStringBytes("event_id")))
	return err
}

// runRead fetches new m.room.message events via /sync, prints them, saves the
// next_batch cursor atomically, and exits cleanly when --once is set.
func runRead(ctx context.Context, args []string, stdout io.Writer) error {
	// Register target and auth flags.
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file path")
	server := fs.String("server", "", "Matrix homeserver base URL override")
	room := fs.String("room", "", "Matrix room ID override")

	// Register cursor and polling flags, then parse args.
	cursorPath := fs.String("cursor-file", "", "file storing Matrix next_batch token")
	once := fs.Bool("once", true, "read new messages once and exit")
	ignoreSelf := fs.Bool("ignore-self", true, "skip messages sent by the authenticated user")
	timeoutMs := fs.Int("timeout-ms", 0, "Matrix /sync long-poll timeout in milliseconds")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Resolve config path and authentication.
	if *cfgPath == "" {
		var err error
		*cfgPath, err = defaultConfigPath()
		if err != nil {
			return err
		}
	}
	cfg, err := resolveAuth(*cfgPath, *server, *room)
	if err != nil {
		return err
	}

	// Load the previous next_batch cursor and resolve self identity when needed.
	if *cursorPath == "" {
		*cursorPath = filepath.Join(filepath.Dir(*cfgPath), "cursor")
	}
	since := ""
	if data, err := os.ReadFile(*cursorPath); err == nil {
		since = strings.TrimSpace(string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if *ignoreSelf && cfg.userID == "" {
		if err := populateWhoami(ctx, &cfg); err != nil {
			return err
		}
	}

	// Poll /sync, emit matching room messages, and advance the cursor atomically.
	c := newClient(cfg.homeserver, cfg.accessToken)
	for {
		next, err := syncOnce(ctx, c, cfg, since, *timeoutMs, *ignoreSelf, stdout)
		if err != nil {
			return err
		}
		if next != "" && next != since {
			since = next
			if err := writeFileAtomic(*cursorPath, []byte(since+"\n"), 0o600); err != nil {
				return err
			}
		}
		if *once {
			return nil
		}
	}
}

// syncOnce executes one Matrix /sync call and prints new text events from cfg.roomID.
func syncOnce(ctx context.Context, c *client, cfg config, since string, timeoutMs int, ignoreSelf bool, stdout io.Writer) (string, error) {
	// Build query parameters and call /sync.
	q := url.Values{}
	q.Set("timeout", fmt.Sprintf("%d", timeoutMs))
	if since != "" {
		q.Set("since", since)
	}
	v, err := c.doJSON(ctx, http.MethodGet, "/_matrix/client/v3/sync?"+q.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("sync: %w", err)
	}

	// Print new plain-text messages for the target room.
	events := v.GetArray("rooms", "join", cfg.roomID, "timeline", "events")
	for _, ev := range events {
		if string(ev.GetStringBytes("type")) != "m.room.message" {
			continue
		}
		if string(ev.GetStringBytes("content", "msgtype")) != "m.text" {
			continue
		}
		sender := string(ev.GetStringBytes("sender"))
		if ignoreSelf && cfg.userID != "" && sender == cfg.userID {
			continue
		}
		eventID := string(ev.GetStringBytes("event_id"))
		body := string(ev.GetStringBytes("content", "body"))
		if _, err := fmt.Fprintf(stdout, "[%s %s]\n%s\n", eventID, sender, body); err != nil {
			return "", err
		}
	}
	return string(v.GetStringBytes("next_batch")), nil
}

// newClient constructs an HTTPS client that honors HTTPS_PROXY and SSL_CERT_FILE
// via http.DefaultTransport.
func newClient(baseURL, token string) *client {
	return &client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http: &http.Client{
			Transport: http.DefaultTransport,
			Timeout:   90 * time.Second,
		},
	}
}

// doJSON performs one JSON Matrix API request without logging Authorization headers.
func (c *client) doJSON(ctx context.Context, method, path string, reqBody []byte) (*fastjson.Value, error) {
	// Build the HTTP request with User-Agent and optional Bearer token.
	var bodyReader io.Reader
	if len(reqBody) > 0 {
		bodyReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if len(reqBody) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	// Execute the request and read the bounded response body.
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, err
	}

	// Check HTTP status and parse the JSON response.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if len(data) == 0 {
		return nil, nil
	}
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, fmt.Errorf("decode %s %s: %w", method, path, err)
	}
	return v, nil
}

// randomTxnID returns a 16-byte random hex transaction ID for idempotent sends.
func randomTxnID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}
