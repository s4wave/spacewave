// Command duet-bridge lets one paired client read and send messages in one
// Matrix room without holding the Matrix access token.
//
// It listens on a loopback address behind a reverse proxy that terminates TLS
// and passes every path under /duet to it unchanged. For Caddy, inside the
// site's block:
//
//	@duet path /duet /duet/*
//	handle @duet {
//		reverse_proxy 127.0.0.1:8787
//	}
//
// The client's Matrix access token is the one line of a file with mode 0600.
// The state directory holds keys.json, replay.json, mailbox.json and sent.json,
// each with mode 0600.
package main

import (
	"context"
	"flag"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetbridge"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

func main() {
	// Log to stderr, which a service manager collects.
	log := logrus.New()
	log.SetFormatter(&logrus.TextFormatter{FullTimestamp: true})
	le := logrus.NewEntry(log)

	// Serve until the process is told to stop.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, le, os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		le.WithError(err).Error("duet-bridge stopped")
		stop()
		os.Exit(1)
	}
}

// run parses args and serves the bridge until ctx ends.
func run(ctx context.Context, le *logrus.Entry, args []string) error {
	// Declare the Matrix flags.
	var conf duetbridge.Config
	fs := flag.NewFlagSet("duet-bridge", flag.ContinueOnError)
	fs.StringVar(&conf.Homeserver, "homeserver", "", "base URL of the Matrix homeserver (required)")
	fs.StringVar(&conf.Room, "room", "", "ID of the one Matrix room to read and write (required)")
	fs.StringVar(&conf.AdminUser, "admin-user", "", "full Matrix user ID that may approve and revoke keys (optional with --admin-token-file)")
	fs.StringVar(&conf.AdminTokenFile, "admin-token-file", "", "file with mode 0600 holding a one-time admin sign-in token (removed on first use)")
	fs.BoolVar(&conf.Join, "join", false, "accept an invite to the room at the start")
	tokenFile := fs.String("token-file", "", "file with mode 0600 that holds the client's Matrix access token (required)")

	// Declare the service flags.
	listen := fs.String("listen", "127.0.0.1:8787", "loopback address to listen on")
	fs.StringVar(&conf.PublicURL, "public-url", "", "address of the bridge as clients use it, such as https://example.org/duet (required)")
	fs.StringVar(&conf.StateDir, "state-dir", "", "directory for the saved state (required)")
	fs.StringVar(&conf.ClientIPHeader, "client-ip-header", "",
		"header in which the reverse proxy passes the caller's address, for the rate limits; set it only if callers cannot send it themselves")
	fs.StringVar(&conf.DoorbellCommand, "doorbell-command", "",
		"program to run, with no arguments, when messages stay unread; DUET_BRIDGE_UNREAD holds their number (default off)")
	fs.DurationVar(&conf.DoorbellDelay, "doorbell-delay", time.Minute, "how long a message stays unread before the doorbell")

	// Parse them and read the token.
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *tokenFile == "" {
		return errors.New("--token-file is required")
	}
	token, err := duetmail.ReadSecretFile(*tokenFile)
	if err != nil {
		return errors.Wrap(err, "token file")
	}
	conf.Token = token

	// Load the bridge and start listening.
	bridge, err := duetbridge.New(le, conf)
	if err != nil {
		return err
	}
	listener, err := listenLoopback(ctx, *listen)
	if err != nil {
		return err
	}
	le.WithField("address", listener.Addr().String()).Info("duet-bridge is listening")

	// Run the room reader beside the server.
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return bridge.Run(ctx) })
	group.Go(func() error { return serve(ctx, listener, bridge.Handler()) })
	return group.Wait()
}

// listenLoopback listens on address, refusing one that other machines reach.
func listenLoopback(ctx context.Context, address string) (net.Listener, error) {
	// Check the host before opening the port.
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.Wrap(err, "--listen")
	}
	if !duetmail.IsLoopback(host) {
		return nil, errors.New("--listen must name a loopback address, such as 127.0.0.1:8787")
	}
	return (&net.ListenConfig{}).Listen(ctx, "tcp", address)
}

// serve answers requests on listener until ctx ends.
func serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	// Bound every phase of a request. Both times cover the longest wait, since
	// the end of the read time also ends the context of a waiting request.
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       duetmail.MaxWait + 30*time.Second,
		WriteTimeout:      duetmail.MaxWait + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
		// The end of ctx also ends the requests that wait for a message.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	// Let the open requests finish after ctx ends.
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		done <- server.Shutdown(stopCtx)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}
