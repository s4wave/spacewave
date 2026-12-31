//go:build !js

package resource_root

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/daemon"
	session "github.com/s4wave/spacewave/core/session"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
)

// spaceRootDaemonFixtureEnv makes this test binary serve as a started daemon.
const spaceRootDaemonFixtureEnv = "SPACEWAVE_TEST_SPACE_ROOT_DAEMON"

// TestMain lets the daemon launcher run this binary as the daemon it starts.
func TestMain(m *testing.M) {
	if os.Getenv(spaceRootDaemonFixtureEnv) != "" && len(os.Args) > 5 && os.Args[1] == "--state-path" {
		if err := runSpaceRootDaemonFixture(os.Args[2], os.Args[5]); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// spaceRootDaemonFixture serves one session, as the root of a started daemon.
type spaceRootDaemonFixture struct {
	s4wave_root.SRPCRootResourceServiceServer
}

// WatchSessions sends the session list and holds the stream open.
func (f *spaceRootDaemonFixture) WatchSessions(
	_ *s4wave_root.WatchSessionsRequest,
	strm s4wave_root.SRPCRootResourceService_WatchSessionsStream,
) error {
	if err := strm.Send(&s4wave_root.WatchSessionsResponse{
		Sessions: []*session.SessionListEntry{{SessionIndex: 7}},
	}); err != nil {
		return err
	}
	<-strm.Context().Done()
	return nil
}

// GetSessionMetadata reports a session that has no metadata.
func (f *spaceRootDaemonFixture) GetSessionMetadata(context.Context, *s4wave_root.GetSessionMetadataRequest) (*s4wave_root.GetSessionMetadataResponse, error) {
	return &s4wave_root.GetSessionMetadataResponse{NotFound: true}, nil
}

// MountSessionByIdx reports that the session cannot be mounted.
func (f *spaceRootDaemonFixture) MountSessionByIdx(context.Context, *s4wave_root.MountSessionByIdxRequest) (*s4wave_root.MountSessionByIdxResponse, error) {
	return &s4wave_root.MountSessionByIdxResponse{NotFound: true}, nil
}

// runSpaceRootDaemonFixture binds the daemon socket, reports readiness to the
// launcher as serve does, and serves one client until it disconnects.
func runSpaceRootDaemonFixture(statePath, pipeID string) error {
	// Bind before reporting readiness.
	ctx := context.Background()
	notifier, err := daemon.NewStartupNotifier(ctx, statePath, pipeID)
	if err != nil {
		return err
	}
	defer notifier.Close()
	lis, err := net.Listen("unix", filepath.Join(statePath, spaceRootRuntimeSocketName))
	if err != nil {
		return err
	}
	defer lis.Close()

	// Serve the root resource once the launcher hands the daemon over.
	rootMux, mux := srpc.NewMux(), srpc.NewMux()
	if err := s4wave_root.SRPCRegisterRootResourceService(rootMux, &spaceRootDaemonFixture{}); err != nil {
		return err
	}
	if err := resource_server.NewResourceServer(rootMux, "").Register(mux); err != nil {
		return err
	}
	if err := notifier.Ready(ctx); err != nil {
		return err
	}
	conn, err := lis.Accept()
	if err != nil {
		return err
	}
	mc, err := srpc.NewMuxedConn(conn, false, nil)
	if err != nil {
		return err
	}
	_ = srpc.NewServer(mux).AcceptMuxedConn(ctx, mc)
	return nil
}

// setupSpaceRootRuntime saves a root alias over a short state directory, so its
// socket path fits the platform's limit.
func setupSpaceRootRuntime(t *testing.T) (server *CoreRootServer, statePath string) {
	// Create the state root.
	t.Helper()
	statePath, err := os.MkdirTemp("", "sw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(statePath) })
	if err := os.Mkdir(filepath.Join(statePath, "plugin"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Save its alias.
	server, cancel := setupSpaceRootAliasServer(t.Context(), t)
	t.Cleanup(cancel)
	if _, err := server.UpsertSpaceRootAlias(t.Context(), &s4wave_root.UpsertSpaceRootAliasRequest{
		Record: &s4wave_root.SpaceRootAliasRecord{
			AliasId:  "root",
			Kind:     s4wave_root.SpaceRootKind_SpaceRootKind_NATIVE_DIRECTORY,
			OpenMode: s4wave_root.SpaceRootOpenMode_SpaceRootOpenMode_OPEN_EXISTING,
			Native:   &s4wave_root.NativeSpaceRootMetadata{Path: statePath},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return server, statePath
}

// TestSpaceRootRuntimeAutostartKeepsLiveSocket leaves the socket of a running
// daemon in place when the daemon accepts a client but fails to answer it.
func TestSpaceRootRuntimeAutostartKeepsLiveSocket(t *testing.T) {
	// Run a daemon that drops each client.
	t.Setenv(daemon.StartupTimeoutEnvVar, "2s")
	server, statePath := setupSpaceRootRuntime(t)
	socketPath := filepath.Join(statePath, spaceRootRuntimeSocketName)
	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	// The watch reports the failure without starting a second daemon.
	strm := &testSpaceRootRuntimeStream{ctx: t.Context()}
	if err := server.WatchSpaceRootRuntime(&s4wave_root.WatchSpaceRootRuntimeRequest{AliasId: "root", Autostart: true}, strm); err != nil {
		t.Fatal(err)
	}
	for _, resp := range strm.sent {
		if resp.GetStatus() == s4wave_root.SpaceRootRuntimeStatus_SpaceRootRuntimeStatus_STARTING {
			t.Error("a second daemon was started beside the running one")
		}
	}
	if last := strm.sent[len(strm.sent)-1]; last.GetStatus() != s4wave_root.SpaceRootRuntimeStatus_SpaceRootRuntimeStatus_ERROR {
		t.Errorf("last status = %s, want an error", last.GetStatus())
	}

	// The daemon stays reachable.
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		t.Fatalf("the running daemon lost its socket: %v", err)
	}
	_ = conn.Close()
}

// TestSpaceRootRuntimeAutostartsDaemon starts a daemon for a root that has
// none and streams its sessions.
func TestSpaceRootRuntimeAutostartsDaemon(t *testing.T) {
	// Start this test binary as the daemon.
	t.Setenv(spaceRootDaemonFixtureEnv, "1")
	t.Setenv(daemon.StartupTimeoutEnvVar, "10s")
	server, _ := setupSpaceRootRuntime(t)

	// Watch the root until its sessions arrive.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	strm := &testSpaceRootRuntimeStream{ctx: ctx, onSend: func(resp *s4wave_root.WatchSpaceRootRuntimeResponse) {
		if resp.GetStatus() == s4wave_root.SpaceRootRuntimeStatus_SpaceRootRuntimeStatus_READY {
			cancel()
		}
	}}
	if err := server.WatchSpaceRootRuntime(&s4wave_root.WatchSpaceRootRuntimeRequest{AliasId: "root", Autostart: true}, strm); err != nil {
		t.Fatal(err)
	}
	last := strm.sent[len(strm.sent)-1]
	if last.GetStatus() != s4wave_root.SpaceRootRuntimeStatus_SpaceRootRuntimeStatus_READY || len(last.GetSessions()) != 1 {
		t.Fatalf("last response = %v, want the started daemon's session", last)
	}
}
