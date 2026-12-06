//go:build !js

package sshdelegate

import (
	"context"
	"net"
	"testing"
	"time"

	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
)

// TestRunDelegatedSshSession validates OPEN framing, missing host-key rejection,
// and runner delegation including TOFU challenge forwarding.
func TestRunDelegatedSshSession(t *testing.T) {
	t.Run("rejects missing ssh_host_object_key", func(t *testing.T) {
		// Connect a pair of in-memory packet sessions.
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()
		clientSess := stream_packet.NewSession(clientConn, sshDelegateFrameMaxBytes)
		serverSess := stream_packet.NewSession(serverConn, sshDelegateFrameMaxBytes)

		// Run the delegate handler in the background.
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- runDelegatedSshSession(ctx, serverSess, nil)
		}()

		// Send an OPEN frame without an ssh_host_object_key.
		if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
			Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
		}); err != nil {
			t.Fatal(err)
		}

		// Expect a typed ERROR frame from the delegate.
		reply := &s4wave_terminal.TerminalFrame{}
		if err := clientSess.RecvMsg(reply); err != nil {
			t.Fatal(err)
		}
		if reply.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR {
			t.Fatalf("got frame kind %v, want ERROR", reply.GetKind())
		}
		if err := <-done; err != nil {
			t.Fatalf("runDelegatedSshSession() error = %v", err)
		}
	})

	t.Run("invokes runner with host key and forwards TOFU frames", func(t *testing.T) {
		// Connect a pair of in-memory packet sessions.
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()
		clientSess := stream_packet.NewSession(clientConn, sshDelegateFrameMaxBytes)
		serverSess := stream_packet.NewSession(serverConn, sshDelegateFrameMaxBytes)

		// Attach a test runner that issues a TOFU challenge and waits for acceptance.
		var gotHostKey string
		runner := func(_ context.Context, openFrame *s4wave_terminal.TerminalFrame, session *stream_packet.Session) error {
			gotHostKey = openFrame.GetSshHostObjectKey()
			if err := session.SendMsg(&s4wave_terminal.TerminalFrame{
				Kind:                      s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_CHALLENGE,
				SshTrustHost:              "lab.example.com:22",
				SshTrustAlgorithm:         "ssh-ed25519",
				SshTrustSha256Fingerprint: "SHA256:test",
			}); err != nil {
				return err
			}
			resp := &s4wave_terminal.TerminalFrame{}
			if err := session.RecvMsg(resp); err != nil {
				return err
			}
			if !resp.GetSshTrustAccepted() {
				return sendTerminalError(session, "host key rejected")
			}
			return session.SendMsg(&s4wave_terminal.TerminalFrame{
				Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_READY,
			})
		}

		// Run the delegate handler in the background.
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- runDelegatedSshSession(ctx, serverSess, runner)
		}()

		// Send OPEN with the target SshHost object key.
		if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
			Kind:             s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
			SshHostObjectKey: "ssh-host/lab",
		}); err != nil {
			t.Fatal(err)
		}

		// Receive the TOFU challenge and respond with explicit acceptance.
		challenge := &s4wave_terminal.TerminalFrame{}
		if err := clientSess.RecvMsg(challenge); err != nil {
			t.Fatal(err)
		}
		if challenge.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_CHALLENGE {
			t.Fatalf("got frame kind %v, want SSH_HOST_KEY_TRUST_CHALLENGE", challenge.GetKind())
		}
		if err := clientSess.SendMsg(&s4wave_terminal.TerminalFrame{
			Kind:             s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_SSH_HOST_KEY_TRUST_RESPONSE,
			SshTrustAccepted: true,
		}); err != nil {
			t.Fatal(err)
		}

		// Expect READY after human TOFU acceptance.
		ready := &s4wave_terminal.TerminalFrame{}
		if err := clientSess.RecvMsg(ready); err != nil {
			t.Fatal(err)
		}
		if ready.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_READY {
			t.Fatalf("got frame kind %v, want READY", ready.GetKind())
		}
		if err := <-done; err != nil {
			t.Fatalf("runDelegatedSshSession() error = %v", err)
		}
		if gotHostKey != "ssh-host/lab" {
			t.Fatalf("got host key %q, want %q", gotHostKey, "ssh-host/lab")
		}
	})
}
