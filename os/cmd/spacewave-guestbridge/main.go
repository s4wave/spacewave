// Command spacewave-guestbridge runs the in-guest GuestBridge starpc daemon
// inside a Spacewave OS KVM guest or Linux namespace sandbox over virtio-vsock
// or a private Unix domain socket with zero SSH and zero host account keys.
package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
)

// closeTimeout bounds how long shutdown waits for killed commands to be reaped.
const closeTimeout = 5 * time.Second

// main runs the mount helper when bazil invokes this executable as fusermount3,
// and the GuestBridge daemon otherwise.
func main() {
	// Dispatch the mount helper before parsing the daemon's flags.
	if runMountHelper() {
		return
	}

	// Declare CLI flags for transport listener and optional UI inspection backend.
	var (
		listenURI  string
		vsockPort  uint
		unixSocket string
		shellPath  string
		enableUI   bool
		uiWidth    uint
		uiHeight   uint
	)

	// Bind transport listener flags.
	defaultUI := strings.TrimSpace(os.Getenv("SPACEWAVE_GRAPHICAL_PROFILE")) != ""
	flag.StringVar(&listenURI, "listen", "", "GuestBridge listen URI (vsock://0:4242 or unix:///run/spacewave-guestbridge.sock)")
	flag.UintVar(&vsockPort, "vsock-port", uint(guestbridge.DefaultVsockPort), "virtio-vsock listen port when --listen and --unix-socket are unset")
	flag.StringVar(&unixSocket, "unix-socket", "", "private Unix domain socket path")
	flag.StringVar(&shellPath, "shell", "/bin/sh", "default interactive shell path")

	// Bind optional UI inspection flags and parse the command line.
	flag.BoolVar(&enableUI, "ui", defaultUI, "enable GuestUIInspectionService virtual display and input backend")
	flag.UintVar(&uiWidth, "ui-width", 1280, "virtual display width in pixels")
	flag.UintVar(&uiHeight, "ui-height", 720, "virtual display height in pixels")
	flag.Parse()

	// Resolve the listener address from flags.
	var (
		addr *guestbridge.Address
		err  error
	)
	switch {
	case strings.TrimSpace(listenURI) != "":
		addr, err = guestbridge.ParseAddress(listenURI)
	case strings.TrimSpace(unixSocket) != "":
		addr = &guestbridge.Address{
			Kind:       guestbridge.TransportUnix,
			SocketPath: unixSocket,
		}
	default:
		addr = &guestbridge.Address{
			Kind: guestbridge.TransportVsock,
			CID:  0,
			Port: uint32(vsockPort),
		}
	}
	if err != nil {
		_, _ = os.Stderr.WriteString("spacewave-guestbridge: " + err.Error() + "\n")
		os.Exit(2)
	}

	// Give commands a /proc. Those that do not need one still run without it.
	if err := mountProc(); err != nil {
		_, _ = os.Stderr.WriteString("spacewave-guestbridge: " + err.Error() + "\n")
	}

	// Open the listener and serve persistent muxed connections until signaled.
	ln, err := addr.Listen()
	if err != nil {
		_, _ = os.Stderr.WriteString("spacewave-guestbridge: listen " + addr.String() + ": " + err.Error() + "\n")
		os.Exit(1)
	}
	defer ln.Close()
	_, _ = os.Stdout.WriteString("SPACEWAVE_GUESTBRIDGE_READY addr=" + addr.String() + " pid=" + strconv.Itoa(os.Getpid()) + "\n")

	// Serve persistent muxed connections until SIGTERM or SIGINT arrives.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	srv := guest.NewServer([]string{shellPath}, nil)
	if enableUI {
		srv.SetUIBackend(guest.NewLiveUIBackend(uint32(uiWidth), uint32(uiHeight)))
	}
	serveErr := srv.ServeListener(ctx, ln)

	// Kill and reap the commands before exiting, which would orphan them.
	closeCtx, cancelClose := context.WithTimeout(context.Background(), closeTimeout)
	closeErr := srv.Close(closeCtx)
	cancelClose()
	if closeErr != nil {
		_, _ = os.Stderr.WriteString("spacewave-guestbridge: " + closeErr.Error() + "\n")
	}
	if serveErr != nil && ctx.Err() == nil {
		_, _ = os.Stderr.WriteString("spacewave-guestbridge: serve error: " + serveErr.Error() + "\n")
		os.Exit(1)
	}
}
