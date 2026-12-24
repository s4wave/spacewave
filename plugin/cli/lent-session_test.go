package cli_plugin_test

import (
	"context"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	cli_plugin "github.com/s4wave/spacewave/plugin/cli"
	s4wave_cli_terminal "github.com/s4wave/spacewave/sdk/cli/terminal"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
)

// lentSessionReads serves the Session identity of one Session, as the terminal
// page does. Every other Session method is unimplemented.
type lentSessionReads struct {
	s4wave_session.SRPCSessionResourceServiceServer
	// info identifies the lent Session.
	info *s4wave_session.GetSessionInfoResponse
}

// GetSessionInfo returns the lent Session's identity.
func (s *lentSessionReads) GetSessionInfo(context.Context, *s4wave_session.GetSessionInfoRequest) (*s4wave_session.GetSessionInfoResponse, error) {
	return s.info, nil
}

// WatchLockState reports an unlocked Session.
func (s *lentSessionReads) WatchLockState(_ *s4wave_session.WatchLockStateRequest, strm s4wave_session.SRPCSessionResourceService_WatchLockStateStream) error {
	return strm.Send(&s4wave_session.WatchLockStateResponse{})
}

// TestRunCliReadsTheAttachedSession runs a command over the resource service
// the plugin serves, against a Session that only the caller can reach.
func TestRunCliReadsTheAttachedSession(t *testing.T) {
	// Serve the terminal on a resource root, as the plugin controller does.
	root := resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return s4wave_cli_terminal.SRPCRegisterCliTerminalService(mux, cli_plugin.NewTerminalService(cli_plugin.OpenLentSession))
	})
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root, "").Register(mux); err != nil {
		t.Fatal(err)
	}
	pipe := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))
	client, err := resource_client.NewClient(t.Context(), resource.NewSRPCResourceServiceClient(pipe))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()

	// Lend a Session.
	sessionMux := srpc.NewMux()
	reads := &lentSessionReads{info: terminalFakeSessionWithSpace("space-1", "Alpha").info}
	if err := s4wave_session.SRPCRegisterSessionResourceService(sessionMux, reads); err != nil {
		t.Fatal(err)
	}
	sessionID, err := client.AttachResource(t.Context(), "cli-session", sessionMux)
	if err != nil {
		t.Fatal(err)
	}

	// Open the terminal over it.
	ref := client.AccessRootResource()
	defer ref.Release()
	rpc, err := ref.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	strm, err := s4wave_cli_terminal.NewSRPCCliTerminalServiceClient(rpc).RunCli(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer strm.Close()
	err = strm.Send(&s4wave_cli_terminal.RunCliRequest{Body: &s4wave_cli_terminal.RunCliRequest_Init{
		Init: &s4wave_cli_terminal.RunCliInit{SessionResourceId: sessionID, SessionIndex: 7},
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Ask who the Session is, then leave.
	for _, line := range []string{"whoami\n", "exit\n"} {
		err := strm.Send(&s4wave_cli_terminal.RunCliRequest{Body: &s4wave_cli_terminal.RunCliRequest_Frame{Frame: terminalInput(line)}})
		if err != nil {
			t.Fatal(err)
		}
		if line == "whoami\n" {
			readTerminalUntil(t, strm, "session-1")
			readTerminalUntil(t, strm, "spacewave> ")
		}
	}
}

// readTerminalUntil reads frames until one carries want.
func readTerminalUntil(t *testing.T, strm s4wave_cli_terminal.SRPCCliTerminalService_RunCliClient, want string) {
	// Collect the output so a failure shows what arrived.
	t.Helper()
	var out string
	for {
		frame, err := strm.Recv()
		if err != nil {
			t.Fatalf("terminal ended before %q: %v; output %q", want, err, out)
		}
		if frame.GetKind() == s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR {
			t.Fatalf("terminal error %q", frame.GetError())
		}
		out += string(frame.GetData())
		if strings.Contains(out, want) {
			return
		}
	}
}
