//go:build !js

package browser_testbed

import (
	"strconv"
	"testing"
	"time"

	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/sirupsen/logrus"
)

func TestStopEndsSessionsAndClearsPort(t *testing.T) {
	// Serve a call that lasts as long as its session.
	started, ended := make(chan struct{}), make(chan struct{})
	mux := srpc.NewMux(srpc.InvokerFunc(func(_, _ string, strm srpc.Stream) (bool, error) {
		close(started)
		<-strm.Context().Done()
		close(ended)
		return true, strm.Context().Err()
	}))
	server := NewServer(logrus.NewEntry(logrus.New()), mux)
	port, err := server.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := server.GetPort(); got != port {
		t.Fatalf("port = %d, want %d", got, port)
	}

	// Open a browser session and start the call.
	ws, _, err := websocket.Dial(t.Context(), "ws://127.0.0.1:"+strconv.Itoa(port)+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	conn, err := srpc.NewWebSocketConn(t.Context(), ws, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	strm, err := srpc.NewClientWithMuxedConn(conn).NewStream(t.Context(), "test", "Wait", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer strm.Close()
	<-started

	// Stopping the server ends the call and forgets the port.
	if err := server.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("session outlived the server")
	}
	if got := server.GetPort(); got != 0 {
		t.Errorf("port after stop = %d, want 0", got)
	}
}
