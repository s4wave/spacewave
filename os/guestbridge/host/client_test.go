package host

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
)

// TestClientSurvivesDialContextCancel verifies that canceling the context
// passed to NewClient does not tear down the persistent GuestBridge MuxedConn.
func TestClientSurvivesDialContextCancel(t *testing.T) {
	// Start an in-memory GuestBridge server with a live UI backend.
	serverConn, clientConn := net.Pipe()
	srv := guest.NewServer([]string{"/bin/sh"}, nil)
	srv.SetUIBackend(guest.NewLiveUIBackend(320, 240))
	srvCtx, cancelSrv := context.WithCancel(t.Context())
	defer cancelSrv()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		defer serverConn.Close()
		_ = srv.ServeRWC(srvCtx, serverConn)
	}()

	// Open the host client with a short-lived dial context and cancel it right away.
	dialCtx, cancelDial := context.WithTimeout(t.Context(), 5*time.Second)
	client, err := NewClient(dialCtx, clientConn)
	if err != nil {
		cancelDial()
		t.Fatalf("NewClient: %v", err)
	}
	defer func() {
		_ = client.Close()
		cancelSrv()
		<-srvDone
	}()
	cancelDial()

	// Confirm Ping and CaptureRegion still succeed after dialCtx is canceled.
	callCtx, cancelCall := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelCall()
	if _, err := client.Ping(callCtx, "after-dial-cancel"); err != nil {
		t.Fatalf("Ping after dialCtx cancel: %v", err)
	}
	resp, err := client.CaptureRegion(callCtx, &guestbridge.CaptureRegionRequest{})
	if err != nil {
		t.Fatalf("CaptureRegion after dialCtx cancel: %v", err)
	}
	if len(resp.GetPngData()) == 0 {
		t.Fatal("CaptureRegion returned empty PNG data")
	}
}
