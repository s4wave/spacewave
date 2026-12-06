//go:build !js

package sshdelegate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_sshhost "github.com/s4wave/spacewave/sdk/sshhost"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	"golang.org/x/crypto/ssh"
)

// startInMemorySSHServer starts a localhost SSH server that accepts no-auth
// connections, grants a PTY, and echoes a fixed greeting before exiting 0.
func startInMemorySSHServer(t *testing.T, replyText string) (string, int, func()) {
	// Generate an ephemeral ed25519 host key for the test SSH server.
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)

	// Listen on an ephemeral localhost port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	// Accept SSH connections and handle PTY + shell requests.
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveInMemorySSHConn(conn, cfg, replyText)
		}
	}()
	return host, port, func() { _ = ln.Close() }
}

// serveInMemorySSHConn handles one test SSH connection with PTY and shell.
func serveInMemorySSHConn(conn net.Conn, cfg *ssh.ServerConfig, replyText string) {
	// Complete the SSH server handshake and discard global requests.
	defer conn.Close()
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)

	// Handle session channels by replying to pty-req and shell/exec.
	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "unsupported channel")
			continue
		}
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range requests {
				switch req.Type {
				case "pty-req", "window-change":
					_ = req.Reply(true, nil)
				case "shell", "exec":
					_ = req.Reply(true, nil)
					_, _ = ch.Write([]byte(replyText))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{Status: 0}))
					return
				default:
					_ = req.Reply(false, nil)
				}
			}
		}()
	}
}

// TestDelegatedSshEndToEnd proves that NewWorldSessionRunner connects to a real
// in-memory SSH server, forwards TOFU challenges over the framed stream,
// persists accepted host-key pins to SshHost, and refuses rejected keys.
func TestDelegatedSshEndToEnd(t *testing.T) {
	// Start the in-memory SSH server and World testbed.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	host, port, closeSSH := startInMemorySSHServer(t, "delegated-ssh-ok\n")
	defer closeSSH()
	tb := world_testbed.MustDefault(t, ctx)

	// Seed two unpinned SshHost objects: one to accept and one to reject.
	seedHost := func(key string) {
		err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
			obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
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
				return err
			}
			return world_types.SetObjectType(ctx, ws, key, s4wave_sshhost.SshHostTypeID)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	seedHost("ssh-host/accept")
	seedHost("ssh-host/reject")

	// Open a read-only WorldState view for the runner.
	rtx, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	runner := NewWorldSessionRunner(tb.Bus, rtx, tb.Engine)

	t.Run("accepts TOFU challenge, streams output, and persists host key pin", func(t *testing.T) {
		// Connect a pair of in-memory packet sessions and start the delegate.
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()
		clientSess := stream_packet.NewSession(clientConn, sshDelegateFrameMaxBytes)
		serverSess := stream_packet.NewSession(serverConn, sshDelegateFrameMaxBytes)
		done := make(chan error, 1)
		go func() {
			done <- runDelegatedSshSession(ctx, serverSess, runner)
		}()

		// Send OPEN targeting the unpinned SshHost.
		if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
			Kind:             s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
			SshHostObjectKey: "ssh-host/accept",
			Cols:             80,
			Rows:             24,
		}); err != nil {
			t.Fatal(err)
		}

		// Receive the TOFU challenge and accept the presented host key.
		challenge := &s4wave_terminal.TerminalFrame{}
		if err := clientSess.RecvMsg(challenge); err != nil {
			t.Fatal(err)
		}
		if challenge.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_CHALLENGE {
			t.Fatalf("got frame %v, want SSH_HOST_KEY_TRUST_CHALLENGE", challenge.GetKind())
		}
		if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
			Kind:             s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_RESPONSE,
			SshTrustAccepted: true,
		}); err != nil {
			t.Fatal(err)
		}

		// Collect READY, OUTPUT, and EXIT frames from the delegated SSH session.
		var out bytes.Buffer
		var sawReady, sawExit bool
		for !sawExit {
			frame := &s4wave_terminal.TerminalFrame{}
			if err := clientSess.RecvMsg(frame); err != nil {
				t.Fatalf("RecvMsg() error = %v", err)
			}
			switch frame.GetKind() {
			case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_READY:
				sawReady = true
			case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OUTPUT:
				out.Write(frame.GetData())
			case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_EXIT:
				sawExit = true
			case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR:
				t.Fatalf("unexpected ERROR frame: %s", frame.GetError())
			}
		}
		if err := <-done; err != nil {
			t.Fatalf("runDelegatedSshSession() error = %v", err)
		}
		if !sawReady || !strings.Contains(out.String(), "delegated-ssh-ok") {
			t.Fatalf("sawReady=%v output=%q", sawReady, out.String())
		}

		// Confirm the accepted host key pin was persisted on the SshHost object.
		var saved *s4wave_sshhost.SshHost
		if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
			var err error
			saved, err = world.LookupObjectBody[s4wave_sshhost.SshHost](ctx, ws, "ssh-host/accept")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(saved.GetHostKeyPins()) != 1 {
			t.Fatalf("persisted host key pins = %d, want 1", len(saved.GetHostKeyPins()))
		}
	})

	t.Run("rejects TOFU challenge without persisting host key pin", func(t *testing.T) {
		// Connect a pair of in-memory packet sessions and start the delegate.
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()
		clientSess := stream_packet.NewSession(clientConn, sshDelegateFrameMaxBytes)
		serverSess := stream_packet.NewSession(serverConn, sshDelegateFrameMaxBytes)
		done := make(chan error, 1)
		go func() {
			done <- runDelegatedSshSession(ctx, serverSess, runner)
		}()

		// Send OPEN and reject the TOFU host-key challenge.
		if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
			Kind:             s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
			SshHostObjectKey: "ssh-host/reject",
		}); err != nil {
			t.Fatal(err)
		}
		challenge := &s4wave_terminal.TerminalFrame{}
		if err := clientSess.RecvMsg(challenge); err != nil {
			t.Fatal(err)
		}
		if challenge.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_CHALLENGE {
			t.Fatalf("got frame %v, want SSH_HOST_KEY_TRUST_CHALLENGE", challenge.GetKind())
		}
		if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
			Kind:             s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_RESPONSE,
			SshTrustAccepted: false,
		}); err != nil {
			t.Fatal(err)
		}

		// Expect an ERROR frame and zero persisted pins.
		errFrame := &s4wave_terminal.TerminalFrame{}
		if err := clientSess.RecvMsg(errFrame); err != nil {
			t.Fatal(err)
		}
		if errFrame.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR {
			t.Fatalf("got frame %v, want ERROR", errFrame.GetKind())
		}
		<-done
		var saved *s4wave_sshhost.SshHost
		if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
			var err error
			saved, err = world.LookupObjectBody[s4wave_sshhost.SshHost](ctx, ws, "ssh-host/reject")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(saved.GetHostKeyPins()) != 0 {
			t.Fatalf("persisted host key pins = %d, want 0 after reject", len(saved.GetHostKeyPins()))
		}
	})
}
