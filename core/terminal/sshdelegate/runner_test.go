//go:build !js

package sshdelegate

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_sshhost "github.com/s4wave/spacewave/sdk/sshhost"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	"github.com/sirupsen/logrus"
)

// openTxCountEngine counts the World transactions its callers hold open.
type openTxCountEngine struct {
	world.Engine
	open atomic.Int32
}

// NewTransaction opens a counted transaction.
func (e *openTxCountEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	e.open.Add(1)
	return &openTxCountTx{Tx: tx, engine: e}, nil
}

// openTxCountTx is a transaction that leaves the count once it ends.
type openTxCountTx struct {
	world.Tx
	engine *openTxCountEngine
	ended  atomic.Bool
}

// Commit commits the transaction and ends it.
func (t *openTxCountTx) Commit(ctx context.Context) error {
	defer t.end()
	return t.Tx.Commit(ctx)
}

// Discard discards the transaction and ends it.
func (t *openTxCountTx) Discard() {
	defer t.end()
	t.Tx.Discard()
}

// end removes the transaction from the open count once.
func (t *openTxCountTx) end() {
	if !t.ended.Swap(true) {
		t.engine.open.Add(-1)
	}
}

// TestBusSessionRunnerHoldsNoTransactionDuringSession requires a delegated SSH
// session to hold no World transaction while it waits on the viewer.
func TestBusSessionRunnerHoldsNoTransactionDuringSession(t *testing.T) {
	// Start the SSH server and a World that holds one unpinned SshHost.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	host, port, closeSSH := startInMemorySSHServer(t, "ok\n")
	defer closeSSH()
	tb := world_testbed.MustDefault(t, ctx)
	obj, _, err := world.CreateWorldObject(ctx, tb.WorldState, "ssh-host/held", func(bcs *block.Cursor) error {
		bcs.SetBlock(&s4wave_sshhost.SshHost{
			Label: "Test Box",
			Endpoint: &s4wave_sshhost.SshHostEndpoint{
				Host:     host,
				Port:     uint32(port),
				Username: "tester",
			},
		}, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tb.WorldState, "ssh-host/held", s4wave_sshhost.SshHostTypeID); err != nil {
		t.Fatal(err)
	}

	// Serve the World through a counting engine on a bus of its own.
	engine := &openTxCountEngine{Engine: tb.Engine}
	b, _, err := controllerbus_core.NewCoreBus(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	relEngine, err := b.AddController(ctx, world.NewEngineController("", engine), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relEngine()

	// Open a delegated session and wait for its host key challenge.
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	clientSess := stream_packet.NewSession(clientConn, sshDelegateFrameMaxBytes)
	serverSess := stream_packet.NewSession(serverConn, sshDelegateFrameMaxBytes)
	done := make(chan error, 1)
	go func() { done <- runDelegatedSshSession(ctx, serverSess, NewBusSessionRunner(b)) }()
	if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
		Kind:             s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
		SshHostObjectKey: "ssh-host/held",
	}); err != nil {
		t.Fatal(err)
	}
	challenge := &s4wave_terminal.TerminalFrame{}
	if err := clientSess.RecvMsg(challenge); err != nil {
		t.Fatal(err)
	}
	if challenge.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_CHALLENGE {
		t.Fatalf("got frame %v (%s), want SSH_HOST_KEY_TRUST_CHALLENGE", challenge.GetKind(), challenge.GetError())
	}

	// Count the transactions still open while the session waits on the viewer.
	if open := engine.open.Load(); open != 0 {
		t.Errorf("delegated session holds %d World transactions open", open)
	}

	// End the session by closing the viewer's side.
	_ = clientConn.Close()
	<-done
}

// TestRunDelegatedSshSessionStopsBeforeOpen requires cancellation to end a
// session whose peer never sends OPEN.
func TestRunDelegatedSshSessionStopsBeforeOpen(t *testing.T) {
	// Start a delegated session over a silent peer.
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runDelegatedSshSession(ctx, stream_packet.NewSession(serverConn, sshDelegateFrameMaxBytes), nil)
	}()

	// Cancel the session and require it to return.
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("session error = %v, want context canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session kept waiting for OPEN after cancellation")
	}
}
