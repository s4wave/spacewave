// Package duetbridge is the service that lets one paired client read and send
// messages in one Matrix room without holding the Matrix access token. It
// serves a signed API for the client and a page where the admin approves and
// revokes client keys.
package duetbridge

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/backoff"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/cmd/internal/matrixroom"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

const (
	// userAgent names the bridge to the homeserver.
	userAgent = "spacewave-duet-bridge/1.0"
	// syncWait is how long the homeserver may hold one sync open.
	syncWait = 30 * time.Second
	// doorbellTimeout bounds one run of the doorbell command.
	doorbellTimeout = 30 * time.Second
)

// userIDPattern matches a full Matrix user ID.
var userIDPattern = regexp.MustCompile(`^@[^:\s]+:[^\s]+$`)

// Config configures a Bridge.
type Config struct {
	// Homeserver is the base URL of the Matrix homeserver.
	Homeserver string
	// Token is the access token of the client's Matrix account.
	Token string
	// Room is the ID of the one room the bridge reads and writes.
	Room string
	// Join accepts an invite to Room at the start.
	Join bool
	// AdminUser is the full ID of the only account that may approve keys.
	AdminUser string
	// AdminTokenFile holds a single-use admin sign-in token (mode 0600) that
	// is removed immediately upon first successful sign-in.
	AdminTokenFile string
	// PublicURL is the address of the bridge as clients and browsers use it.
	PublicURL string
	// StateDir holds the state files.
	StateDir string
	// ClientIPHeader names the header in which the reverse proxy passes the
	// caller's address. Without it, all callers share one rate limit.
	ClientIPHeader string
	// DoorbellCommand is a program to run when messages stay unread for
	// DoorbellDelay. An empty path turns the doorbell off.
	DoorbellCommand string
	// DoorbellDelay is how long a message stays unread before the doorbell.
	DoorbellDelay time.Duration
}

// Bridge connects the paired client to the Matrix room.
type Bridge struct {
	// le is the logger. It never receives a credential or a message.
	le *logrus.Entry
	// conf is the checked configuration.
	conf Config
	// audience is the public URL that request signatures cover.
	audience string
	// origin is the origin that the page's forms are sent from.
	origin string
	// clock returns the current time.
	clock func() time.Time
	// matrix calls the homeserver as the client's account.
	matrix *matrixroom.Client
	// connected reports whether the last sync worked.
	connected atomic.Bool
	// keys, replay, mailbox and sent are the saved state.
	keys    *keyStore
	replay  *replayWindow
	mailbox *mailbox
	sent    *sentLog
	// pairing and sessions live in memory only.
	pairing       *pairDesk
	sessions      *sessionStore
	adminTokenMtx sync.Mutex
	// signInLimit and pairLimit slow down guessing and flooding.
	signInLimit, pairLimit *limiter
	// messageWaits and pairWaits bound the requests held open. They are apart,
	// so keys that are not paired cannot use up the paired client's places.
	messageWaits, pairWaits chan struct{}
}

// New checks conf and loads the state directory.
func New(le *logrus.Entry, conf Config) (*Bridge, error) {
	return newBridge(le, conf, time.Now)
}

// newBridge is New with the clock that tests replace.
func newBridge(le *logrus.Entry, conf Config, clock func() time.Time) (*Bridge, error) {
	// Check the addresses.
	homeserver, err := duetmail.ParseBaseURL(conf.Homeserver)
	if err != nil {
		return nil, errors.Wrap(err, "homeserver")
	}
	public, err := duetmail.ParseBaseURL(conf.PublicURL)
	if err != nil {
		return nil, errors.Wrap(err, "public URL")
	}
	if public.Path != duetmail.BasePath {
		return nil, errors.New("public URL: the path must be " + duetmail.BasePath)
	}

	// Check the account names and the doorbell.
	if !strings.HasPrefix(conf.Room, "!") {
		return nil, errors.New("room: want a room ID, which starts with an exclamation mark")
	}
	if conf.AdminUser == "" && conf.AdminTokenFile == "" {
		return nil, errors.New("admin user or admin token file is required")
	}
	if conf.AdminUser != "" && !userIDPattern.MatchString(conf.AdminUser) {
		return nil, errors.New("admin user: want a full Matrix user ID, such as @name:example.org")
	}
	if conf.DoorbellCommand != "" && !filepath.IsAbs(conf.DoorbellCommand) {
		return nil, errors.New("doorbell command: want an absolute path")
	}

	// Load the state.
	conf.Homeserver = homeserver.String()
	b := &Bridge{le: le, conf: conf, clock: clock, audience: public.String()}
	b.origin = (&url.URL{Scheme: public.Scheme, Host: public.Host}).String()
	if err := b.openState(); err != nil {
		return nil, err
	}

	// Build the parts that live in memory.
	b.matrix = matrixroom.NewClient(conf.Homeserver, conf.Token, userAgent)
	b.pairing = &pairDesk{keys: b.keys, clock: clock}
	b.sessions = &sessionStore{clock: clock, sessions: make(map[[32]byte]adminSession)}
	b.signInLimit = &limiter{perClient: 5, total: 30, window: 15 * time.Minute, clock: clock}
	b.pairLimit = &limiter{perClient: 10, total: 30, window: 10 * time.Minute, clock: clock}
	b.messageWaits = make(chan struct{}, 16)
	b.pairWaits = make(chan struct{}, maxPairRequests)
	return b, nil
}

// openState loads the state files, creating their directory when needed.
func (b *Bridge) openState() error {
	// Keep the directory to its owner when it is new.
	dir := b.conf.StateDir
	if dir == "" {
		return errors.New("state directory: want a path")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.Wrap(err, "state directory")
	}

	// Load the keys and the replay window.
	var err error
	b.keys, err = openKeyStore(filepath.Join(dir, "keys.json"), b.clock)
	if err != nil {
		return err
	}
	b.replay, err = openReplayWindow(filepath.Join(dir, "replay.json"), b.clock)
	if err != nil {
		return err
	}

	// Load the messages in both directions.
	b.mailbox, err = openMailbox(filepath.Join(dir, "mailbox.json"), b.conf.Homeserver, b.conf.Room)
	if err != nil {
		return err
	}
	b.sent, err = openSentLog(filepath.Join(dir, "sent.json"))
	return err
}

// Run reads the room into the mailbox until ctx ends. It retries every
// failure, so the page and the API stay up while the homeserver is away.
func (b *Bridge) Run(ctx context.Context) error {
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return b.runSync(ctx) })
	if b.conf.DoorbellCommand != "" {
		group.Go(func() error { return b.runDoorbell(ctx) })
	}
	return group.Wait()
}

// runSync restarts the sync with a growing delay after each failure.
func (b *Bridge) runSync(ctx context.Context) error {
	// Wait between one second and one minute after a failure.
	bo := (&backoff.Backoff{
		BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
		Exponential: &backoff.Exponential{InitialInterval: 1000, MaxInterval: 60000},
	}).Construct()

	// Follow the room, starting the delays over once a sync has worked.
	for {
		err := b.syncRoom(ctx, bo.Reset)
		b.connected.Store(false)
		if ctx.Err() != nil {
			return nil
		}
		b.le.WithError(err).Warn("reading the Matrix room failed, retrying")
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(bo.NextBackOff()): //gostyle:timer backoff
		}
	}
}

// syncRoom reads the room until a request fails. It calls worked after each
// successful sync.
func (b *Bridge) syncRoom(ctx context.Context, worked func()) error {
	// Learn which messages are the client's own. The admin's account would
	// make the admin's messages look like them.
	self, err := b.matrix.Whoami(ctx)
	if err != nil {
		return err
	}
	if self.UserID == b.conf.AdminUser {
		return errors.New("the access token belongs to the admin's account and must belong to the client's")
	}

	// Require membership of the one room, or accept its invite when asked to.
	joined, err := b.matrix.Joined(ctx, b.conf.Room)
	if err != nil {
		return err
	}
	if !joined && !b.conf.Join {
		return matrixroom.ErrNotJoined
	}
	if !joined {
		if err := b.matrix.Join(ctx, b.conf.Room); err != nil {
			return err
		}
	}

	// Move new messages from others into the mailbox. The first sync does not
	// wait, so the bridge soon knows that it is connected.
	for wait := time.Duration(0); ; wait = syncWait {
		since, err := b.waitForSpace(ctx)
		if err != nil {
			return err
		}
		events, next, err := b.matrix.Sync(ctx, b.conf.Room, since, wait)
		if err != nil {
			return err
		}
		events = slices.DeleteFunc(events, func(ev matrixroom.Event) bool { return ev.Sender == self.UserID })
		if err := b.mailbox.receive(events, next); err != nil {
			return err
		}
		b.connected.Store(true)
		worked()
	}
}

// waitForSpace returns the position to read from once the mailbox has space.
func (b *Bridge) waitForSpace(ctx context.Context) (string, error) {
	for {
		since, space, changed := b.mailbox.position()
		if space {
			return since, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-changed:
		}
	}
}

// runDoorbell runs the doorbell command once for each group of messages that
// stays unread for the configured delay.
func (b *Bridge) runDoorbell(ctx context.Context) error {
	var rung uint64
	for {
		// Wait for a message that no run has announced.
		newest, count, changed := b.mailbox.unreadAfter(rung)
		if count == 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-changed:
			}
			continue
		}

		// Give the client time to read it, then look again.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(b.conf.DoorbellDelay): //gostyle:timer deadline
		}
		_, unread, _ := b.mailbox.unreadAfter(0)
		if unread != 0 {
			b.ringDoorbell(ctx, unread)
		}
		rung = newest
	}
}

// ringDoorbell runs the doorbell command with the number of unread messages in
// its environment and nothing about their content.
func (b *Bridge) ringDoorbell(ctx context.Context, unread int) {
	// Run the command that the configuration names, without a shell.
	ctx, cancel := context.WithTimeout(ctx, doorbellTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.conf.DoorbellCommand) //nolint:gosec // The operator chooses the command.
	cmd.Env = append(os.Environ(), "DUET_BRIDGE_UNREAD="+strconv.Itoa(unread))
	if err := cmd.Run(); err != nil {
		b.le.WithError(err).Warn("the doorbell command failed")
	}
}

// Handler returns the handler of every path under duetmail.BasePath.
func (b *Bridge) Handler() http.Handler {
	// Serve the client API.
	const base = duetmail.BasePath
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+base+duetmail.PairPath, b.servePairRequest)
	mux.HandleFunc("GET "+base+duetmail.PairPath, b.servePairStatus)
	mux.HandleFunc("GET "+base+duetmail.MessagesPath, b.serveMessages)
	mux.HandleFunc("POST "+base+duetmail.MessagesPath, b.serveSend)
	mux.HandleFunc("POST "+base+duetmail.AckPath, b.serveAck)

	// Serve the admin page and its forms.
	mux.HandleFunc("GET "+base+"/{$}", b.servePage)
	mux.HandleFunc("POST "+base+"/sign-in", b.serveSignIn)
	mux.HandleFunc("POST "+base+"/sign-out", b.adminForm(b.serveSignOut))
	mux.HandleFunc("POST "+base+"/approve", b.adminForm(b.serveApprove))
	mux.HandleFunc("POST "+base+"/reject", b.adminForm(b.serveReject))
	mux.HandleFunc("POST "+base+"/revoke", b.adminForm(b.serveRevoke))
	mux.HandleFunc("GET "+base, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, base+"/", http.StatusPermanentRedirect)
	})

	// Keep every answer out of caches and frames. The no-transform directive
	// stops Cloudflare from rewriting the page.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Limit what a browser does with the answer.
		h := w.Header()
		h.Set("Cache-Control", "no-store, no-transform")
		h.Set("Content-Security-Policy", pagePolicy)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")

		// Pass the request on to its handler.
		mux.ServeHTTP(w, r)
	})
}
