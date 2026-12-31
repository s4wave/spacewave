// Command duet-mail reads and sends messages through a duet-bridge. It needs
// only HTTPS and honors HTTPS_PROXY, NO_PROXY and SSL_CERT_FILE.
//
//	duet-mail pair                 pair this machine's key, waiting for approval
//	duet-mail wait                 print new messages as JSON and exit
//	duet-mail ack CURSOR           save the read position once they are handled
//	duet-mail send --text TEXT     send a message, or its text from stdin
//
// Until "ack" saves their cursor, "wait" returns the same messages again.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
)

// The exit codes.
const (
	// exitOK means the command did what it was asked to.
	exitOK = 0
	// exitError means it failed.
	exitError = 1
	// exitUsage means the arguments are wrong.
	exitUsage = 2
	// exitTimeout means --timeout passed first.
	exitTimeout = 3
	// exitNotPaired means the key is not paired, or was revoked or expired.
	exitNotPaired = 4
	// exitNotApproved means the pairing request was rejected or expired.
	exitNotApproved = 5
)

const (
	// usage is the help text.
	usage = `usage: duet-mail <pair|wait|ack|send> [flags]

  pair          make a key if there is none and wait for the admin's approval
  wait          print new messages as one line of JSON and exit
  ack CURSOR    save the read position after the messages are handled
  send          send --text, or the text on stdin

exit codes: 0 done, 1 error, 2 wrong arguments, 3 --timeout passed,
4 key not paired, revoked or expired, 5 pairing rejected or expired
`
	// defaultServer is the public URL of the bridge.
	defaultServer = "https://matrix.cjs.zip/duet"
	// pollWait is how long one request waits for a message.
	pollWait = 50 * time.Second
)

// errUsage reports wrong arguments.
var errUsage = errors.New("wrong arguments")

// errNotApproved reports a pairing request that ended without approval.
var errNotApproved = errors.New("the pairing request was rejected or expired")

// options holds the flags the commands share.
type options struct {
	// server is the public URL of the bridge.
	server string
	// keyPath is the file of the private key.
	keyPath string
	// sharedKey accepts a key file that others can read.
	sharedKey bool
	// timeout ends the command, or is zero for no limit.
	timeout time.Duration
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run runs one command and returns its exit code.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Pick the command.
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "pair":
		err = runPair(ctx, args[1:], stdout, stderr)
	case "wait":
		err = runWait(ctx, args[1:], stdout, stderr)
	case "ack":
		err = runAck(ctx, args[1:], stdout, stderr)
	case "send":
		err = runSend(ctx, args[1:], stdin, stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return exitOK
	default:
		err = errors.Wrapf(errUsage, "unknown command %q", args[0])
	}

	// Turn the outcome into the exit code.
	code := exitCode(err)
	if code != exitOK {
		fmt.Fprintf(stderr, "duet-mail: %v\n", err)
	}
	return code
}

// exitCode returns the exit code of a command's outcome.
func exitCode(err error) int {
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.Is(err, errUsage):
		return exitUsage
	case errors.Is(err, context.DeadlineExceeded):
		return exitTimeout
	case errors.Is(err, errNotApproved):
		return exitNotApproved
	case hasCode(err, duetmail.CodeNotPaired):
		return exitNotPaired
	default:
		return exitError
	}
}

// newFlagSet returns the flag set of a command with the shared flags.
func newFlagSet(name string, timeout time.Duration, stderr io.Writer) (*flag.FlagSet, *options) {
	// Keep the default key beside the user's other configuration.
	keyPath := ""
	if dir, err := os.UserConfigDir(); err == nil {
		keyPath = filepath.Join(dir, "duet-mail", "key.pem")
	}

	// Declare the shared flags.
	opts := &options{}
	fs := flag.NewFlagSet("duet-mail "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.server, "server", defaultServer, "public URL of the bridge")
	fs.StringVar(&opts.keyPath, "key", keyPath, "file with mode 0600 that holds the private key")
	fs.BoolVar(&opts.sharedKey, "shared-key", false,
		"accept a key file with a looser mode, for a folder that keeps no file modes; everyone who can read it can use the bridge")
	fs.DurationVar(&opts.timeout, "timeout", timeout, "give up after this long, 0 for never")
	return fs, opts
}

// start parses args and returns the client with a context that ends at the
// timeout. The command must take exactly nargs arguments after its flags.
func start(ctx context.Context, fs *flag.FlagSet, opts *options, args []string, nargs int, makeKey bool, stderr io.Writer) (context.Context, context.CancelFunc, *client, error) {
	// Check the arguments.
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil, nil, err
		}
		return nil, nil, nil, errors.Wrap(errUsage, err.Error())
	}
	if fs.NArg() != nargs || opts.timeout < 0 {
		return nil, nil, nil, errors.Wrapf(errUsage, "want %d arguments after the flags and no negative --timeout", nargs)
	}

	// Load the key and build the client.
	key, err := loadKey(opts.keyPath, makeKey, opts.sharedKey)
	if err != nil {
		return nil, nil, nil, err
	}
	c, err := newClient(opts.server, key, stderr)
	if err != nil {
		return nil, nil, nil, errors.Wrap(errUsage, err.Error())
	}

	// Start the clock.
	if opts.timeout == 0 {
		ctx, cancel := context.WithCancel(ctx)
		return ctx, cancel, c, nil
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	return ctx, cancel, c, nil
}

// loadKey reads the private key at path, making one first when makeKey is set
// and there is none. Only its owner may be able to open the file, unless shared
// is set.
func loadKey(path string, makeKey, shared bool) (crypto.PrivKey, error) {
	// Read the key.
	if path == "" {
		return nil, errors.Wrap(errUsage, "--key is required")
	}
	read := duetmail.ReadPrivateFile
	if shared {
		read = os.ReadFile
	}
	data, err := read(path)
	if os.IsNotExist(err) && makeKey {
		return createKey(path, shared)
	}
	if os.IsNotExist(err) {
		return nil, errors.Errorf("there is no key at %s, so run duet-mail pair first", path)
	}
	if err != nil {
		return nil, err
	}

	// Parse it without repeating its content in an error.
	key, err := keypem.ParsePrivKeyPem(data)
	if err != nil || key == nil || key.Type() != crypto.KeyType_Ed25519 {
		return nil, errors.Errorf("%s does not hold an Ed25519 private key", path)
	}
	return key, nil
}

// createKey makes a key and saves it at path. Unless shared is set, it leaves no
// key in a folder that lets others read it.
func createKey(path string, shared bool) (crypto.PrivKey, error) {
	// Make the key.
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	data, err := keypem.MarshalPrivKeyPem(key)
	if err != nil {
		return nil, err
	}

	// Save it for its owner only.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := duetmail.WriteFileAtomic(path, data); err != nil {
		return nil, err
	}

	// Check the mode the folder gave the file.
	if shared {
		return key, nil
	}
	if _, err := duetmail.ReadPrivateFile(path); err != nil {
		_ = os.Remove(path)
		return nil, errors.Wrap(err, "this folder cannot keep the key private, so choose another or pass --shared-key")
	}
	return key, nil
}

// runPair asks the bridge to pair the key and waits for the decision.
func runPair(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	// Load or make the key.
	fs, opts := newFlagSet("pair", 0, stderr)
	ctx, cancel, c, err := start(ctx, fs, opts, args, 0, true, stderr)
	if err != nil {
		return err
	}
	defer cancel()

	// Ask, then show what the admin compares. The fingerprint comes from the
	// key itself and not from the bridge.
	var status *duetmail.PairStatus
	err = c.retry(ctx, func() error {
		status, err = c.requestPairing(ctx)
		return err
	})
	if err != nil {
		return err
	}
	if err := printPairRequest(stdout, c, status); err != nil {
		return err
	}

	// Wait for the decision. The bridge forgets the request when it expires.
	for status.Status == duetmail.PairPending {
		err = c.retry(ctx, func() error {
			status, err = c.pairStatus(ctx, waitFor(ctx))
			return err
		})
		if hasCode(err, duetmail.CodeNoRequest) {
			return errNotApproved
		}
		if err != nil {
			return err
		}
	}
	if status.Status != duetmail.PairApproved {
		return errNotApproved
	}

	// Report how long the key stays paired.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("status", arena.NewString(status.Status))
	obj.Set("key_expires_at", arena.NewString(duetmail.FormatTime(status.ExpiresAt)))
	return printJSON(stdout, obj)
}

// printPairRequest prints what the admin needs to approve the request.
func printPairRequest(stdout io.Writer, c *client, status *duetmail.PairStatus) error {
	// Compute the fingerprint of the local key.
	id, err := peer.IDFromPrivateKey(c.key)
	if err != nil {
		return err
	}
	fingerprint, err := duetmail.Fingerprint(id)
	if err != nil {
		return err
	}

	// Print one line of JSON.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("status", arena.NewString(status.Status))
	obj.Set("code", arena.NewString(status.Code))
	obj.Set("fingerprint", arena.NewString(fingerprint))
	obj.Set("approve_url", arena.NewString(c.approveURL()))
	obj.Set("expires_at", arena.NewString(duetmail.FormatTime(status.ExpiresAt)))
	return printJSON(stdout, obj)
}

// runWait prints the next messages. It repeats the long poll until there is
// one, the key stops being paired or the timeout passes.
func runWait(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	// Read the flags.
	fs, opts := newFlagSet("wait", 0, stderr)
	after := fs.String("after", "", "cursor to read after (default the acknowledged one)")
	ctx, cancel, c, err := start(ctx, fs, opts, args, 0, false, stderr)
	if err != nil {
		return err
	}
	defer cancel()

	// Repeat the long poll, saying once when the bridge loses the room, since
	// no message can arrive until it is back.
	connected := true
	for {
		var batch *duetmail.Batch
		err = c.retry(ctx, func() error {
			batch, err = c.messages(ctx, *after, waitFor(ctx))
			return err
		})
		if err != nil {
			return err
		}
		if len(batch.Messages) != 0 {
			data, err := batch.MarshalJSON()
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(data, '\n'))
			return err
		}
		if connected != batch.Connected {
			connected = batch.Connected
			fmt.Fprintf(stderr, "duet-mail: the bridge's connection to Matrix is up: %t\n", connected)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// waitFor returns how long the next request may wait, which is less than usual
// when the timeout comes first.
func waitFor(ctx context.Context) time.Duration {
	// Round up, so the last request ends just after the timeout and not in a
	// burst of requests that wait for no time.
	deadline, ok := ctx.Deadline()
	if !ok {
		return pollWait
	}
	left := time.Until(deadline).Truncate(time.Second) + time.Second
	return max(min(left, pollWait), 0)
}

// runAck saves the read position.
func runAck(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	// Read the cursor.
	fs, opts := newFlagSet("ack", 2*time.Minute, stderr)
	ctx, cancel, c, err := start(ctx, fs, opts, args, 1, false, stderr)
	if err != nil {
		return err
	}
	defer cancel()

	// Save it and print the bridge's answer.
	var answer *fastjson.Value
	err = c.retry(ctx, func() error {
		answer, err = c.ack(ctx, fs.Arg(0))
		return err
	})
	if err != nil {
		return err
	}
	return printJSON(stdout, answer)
}

// runSend sends one message. Every repeat carries the same ID, so the room
// gets the message once.
func runSend(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	// Read the flags.
	fs, opts := newFlagSet("send", 2*time.Minute, stderr)
	text := fs.String("text", "", "message text (default read from stdin)")
	id := fs.String("id", "", "message ID that makes a repeat of this command safe (default random)")
	ctx, cancel, c, err := start(ctx, fs, opts, args, 0, false, stderr)
	if err != nil {
		return err
	}
	defer cancel()

	// Read the text, without the newline that ends a piped one.
	if *text == "" {
		data, err := io.ReadAll(io.LimitReader(stdin, duetmail.MaxTextBytes+1))
		if err != nil {
			return err
		}
		*text = strings.TrimRight(string(data), "\r\n")
	}
	if *text == "" || len(*text) > duetmail.MaxTextBytes {
		return errors.Wrapf(errUsage, "want a text of 1 to %d bytes", duetmail.MaxTextBytes)
	}

	// Choose the ID once for every attempt.
	if *id == "" {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return err
		}
		*id = hex.EncodeToString(raw[:])
	}

	// Send it and print the bridge's answer.
	var answer *fastjson.Value
	err = c.retry(ctx, func() error {
		answer, err = c.send(ctx, *id, *text)
		return err
	})
	if err != nil {
		return errors.Wrapf(err, "message %s", *id)
	}
	return printJSON(stdout, answer)
}

// printJSON prints v on one line.
func printJSON(stdout io.Writer, v *fastjson.Value) error {
	_, err := stdout.Write(append(v.MarshalTo(nil), '\n'))
	return err
}
