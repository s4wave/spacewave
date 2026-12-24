package s4wave_git_world_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	git_testbed "github.com/s4wave/spacewave/sdk/git/testbed"
	s4wave_git_world "github.com/s4wave/spacewave/sdk/git/world"
)

// TestWorktreeRPCScope checks that a sandbox reaches the Git RPCs of its own
// worktree through the socket and nothing else.
func TestWorktreeRPCScope(t *testing.T) {
	// Serve a worktree on a socket with a short path.
	tb := git_testbed.New(t, map[string]string{"a.txt": "a\n"})
	dir, err := os.MkdirTemp("", "sg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "git.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	rpc := s4wave_git_world.NewWorktreeRPC(tb.Logger, tb.Bus, tb.Engine, tb.WS, git_testbed.WorktreeKey)
	server := guestbridge_host.NewSpaceServer(guestbridge.NewSpaceScope("space-1", nil, rpc.Call))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- server.ServeListener(ctx, ln) }()

	// The server names the Space and offers only Space RPCs.
	client, err := guestbridge_host.DialUnix(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	pong, err := client.Ping(ctx, "nonce")
	if err != nil {
		t.Fatal(err)
	}
	if pong.GetSpaceId() != "space-1" || strings.Join(pong.GetCapabilities(), " ") != guestbridge.CapabilitySpaceRPC {
		t.Fatalf("unexpected ping response %v", pong)
	}

	// It runs no command on the host.
	marker := filepath.Join(dir, "marker")
	if _, err := client.Exec(ctx, &guestbridge.ExecRequest{Argv: []string{"touch", marker}}, nil, nil); err == nil || !strings.Contains(err.Error(), srpc.ErrUnimplemented.Error()) {
		t.Fatalf("Exec returned %v, want unimplemented", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("Exec ran a command on the host: %v", err)
	}
	if _, err := client.AttachTerminal(ctx, &guestbridge.TerminalOpen{Command: []string{"touch", marker}}); err == nil {
		t.Fatal("AttachTerminal opened a terminal on the host")
	}

	// It forwards the listed methods.
	forward := func(space, service, method string) ([]byte, string) {
		t.Helper()
		resp, err := client.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{SpaceId: space, ServiceId: service, MethodId: method})
		if err != nil {
			return nil, err.Error()
		}
		return resp.GetPayload(), resp.GetErrorMessage()
	}
	payload, message := forward("space-1", s4wave_git.SRPCGitWorktreeResourceServiceServiceID, "GetWorktreeInfo")
	info := &s4wave_git.GetWorktreeInfoResponse{}
	if err := info.UnmarshalVT(payload); err != nil || message != "" {
		t.Fatalf("GetWorktreeInfo: %v %s", err, message)
	}
	if info.GetHeadRef() != "refs/heads/"+git_testbed.Branch || info.GetHeadCommitHash() != tb.Head.String() {
		t.Fatalf("unexpected worktree info %v", info)
	}
	if payload, message := forward("space-1", s4wave_git.SRPCGitRepoResourceServiceServiceID, "ListRefs"); len(payload) == 0 || message != "" {
		t.Fatalf("ListRefs returned %d bytes and %q", len(payload), message)
	}

	// It refuses another Space, another service and any other method.
	for _, call := range [][3]string{
		{"space-2", s4wave_git.SRPCGitWorktreeResourceServiceServiceID, "GetWorktreeInfo"},
		{"space-1", "s4wave.space.SpaceResourceService", "AccessWorld"},
		{"space-1", s4wave_git.SRPCGitWorktreeResourceServiceServiceID, "GetWorkdirResource"},
		{"space-1", s4wave_git.SRPCGitRepoResourceServiceServiceID, "GetRepoFilesystemResource"},
	} {
		if payload, message := forward(call[0], call[1], call[2]); len(payload) != 0 || message == "" {
			t.Fatalf("%v returned %d bytes and %q", call, len(payload), message)
		}
	}

	// Ending the server closes the open connection.
	cancel()
	if err := <-served; err == nil {
		t.Fatal("the server ended without a reason")
	}
}
