//go:build !js

package spacewave_cli

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/fastjson"
	core_provider "github.com/s4wave/spacewave/core/provider"
	core_session "github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

func TestDeviceCommandExposesDaemonFlags(t *testing.T) {
	// Check the flags of every device subcommand.
	assertCommandFlags(t, newDeviceCommand(nil), "state-path", "socket-path")
	assertCommandFlags(t, newDeviceSetupCommand(), "state-path", "socket-path", "label", "target-hint", "role", "expires-in", "output")
	assertCommandFlags(t, newDeviceSetupDockerCommand(), "state-path", "socket-path", "label", "output")
	assertCommandFlags(t, newDeviceCompleteCommand(), "state-path", "socket-path", "completion", "output")
	assertCommandFlags(t, newDeviceStatusCommand(), "state-path", "socket-path", "output")
}

func TestDeviceCommandRegistered(t *testing.T) {
	for _, cmd := range NewCliCommands(nil, nil, nil, nil, nil, nil) {
		if cmd.Name == "device" {
			return
		}
	}
	t.Fatal("device command not registered")
}

func TestDeviceSetupDockerUsesGroupStatePath(t *testing.T) {
	// Clear the state and socket path environment.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Run device setup docker through the CLI with a group state path.
	statePath := filepath.Join(t.TempDir(), "device-state")
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(
			t,
			"device",
			"--state-path",
			statePath,
			"setup",
			"docker",
			"--label",
			"build-host",
		)
	})
	if err != nil {
		t.Fatalf("device setup docker: %v", err)
	}

	// Check the setup docker output fields.
	assertContains(t, out, "Label")
	assertContains(t, out, "build-host")
	assertContains(t, out, "State Path")
	assertContains(t, out, statePath)
	assertContains(t, out, filepath.Join(statePath, socketName))

	// Check the socket and completion output fields.
	assertContains(t, out, deviceDockerStatePath)
	assertContains(t, out, "SESSION_TYPE_DEVICE")
	assertContains(t, out, "WRITER")
	assertContains(t, out, "cli-mediated")
	assertContains(t, out, "not started")
	assertContains(t, out, "not generated")
}

func TestDeviceSetupDockerAcceptsLeafSocketFlag(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(t.TempDir(), "device-state")
	socketPath := filepath.Join(t.TempDir(), "device.sock")
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(
			t,
			"device",
			"setup",
			"docker",
			"--state-path",
			statePath,
			"--socket-path",
			socketPath,
			"--label",
			"build-host",
		)
	})
	if err != nil {
		t.Fatalf("device setup docker: %v", err)
	}
	assertContains(t, out, "State Path")
	assertContains(t, out, statePath)
	assertContains(t, out, "Socket")
	assertContains(t, out, socketPath)
}

func TestDeviceSetupUsesResolvedStatePathAndAutostart(t *testing.T) {
	// Clear the state and socket path environment.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Encode a local Space link completion payload.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	var startedStatePath string
	var dialed []string
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		dialed = append(dialed, sockPath)
		if call == 1 {
			return nil, os.ErrNotExist
		}
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		startedStatePath = path
		return nil
	})

	// Apply the local completion and expect the missing-ticket error.
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "setup", "--state-path", statePath)
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	if startedStatePath != statePath {
		t.Fatalf("started state path = %q, want %q", startedStatePath, statePath)
	}
	wantSock := filepath.Join(statePath, socketName)
	if strings.Join(dialed, ",") != wantSock+","+wantSock {
		t.Fatalf("dialed sockets = %v, want two dials of %s", dialed, wantSock)
	}
	if !strings.Contains(out, "Setup:") || !strings.Contains(out, "waiting for completion") {
		t.Fatalf("setup output missing waiting state: %s", out)
	}

	// Apply the local completion and expect the missing-ticket error.
	record, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatalf("read setup record: %v", err)
	}
	if record.SetupState != deviceSetupStateWaiting {
		t.Fatalf("setup state = %q, want %q", record.SetupState, deviceSetupStateWaiting)
	}
}

func TestDeviceSetupUsesGlobalStatePathFlag(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "global")
	var dialed string
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		dialed = sockPath
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup and device complete through the CLI.
	out, err := captureStdout(t, func() error {
		return runDeviceCLIWithGlobalStatePath(t, statePath, "device", "setup", "--output", "json")
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	if dialed != filepath.Join(statePath, socketName) {
		t.Fatalf("dialed socket = %q, want state-path socket", dialed)
	}
	var got deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(out), &got); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, out)
	}
	if got.StatePath != statePath {
		t.Fatalf("state path = %q, want %q", got.StatePath, statePath)
	}
	if _, err := readDeviceSetupRecord(statePath); err != nil {
		t.Fatalf("read global setup record: %v", err)
	}
}

func TestDeviceSetupUsesEnvStatePath(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "env")
	if err := os.Setenv(statePathEnvVars[0], statePath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Unsetenv(statePathEnvVars[0])
	})
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup through the CLI and check the output.
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "setup", "--output", "json")
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	var got deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(out), &got); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, out)
	}
	if got.StatePath != statePath {
		t.Fatalf("state path = %q, want %q", got.StatePath, statePath)
	}
	if _, err := readDeviceSetupRecord(statePath); err != nil {
		t.Fatalf("read env setup record: %v", err)
	}
}

func TestDeviceSetupOutputsSignedDeviceTicketAndReusesIdentity(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup and verify the setup record.
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(
			t,
			"device",
			"setup",
			"--state-path",
			statePath,
			"--label",
			"build host",
			"--target-hint",
			"space-1",
			"--role",
			"writer",
			"--expires-in",
			"10m",
			"--output",
			"json",
		)
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	var first deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(out), &first); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, out)
	}
	if !first.IdentityCreated {
		t.Fatal("first setup did not report identity creation")
	}
	assertDeviceTicket(t, first.Ticket, first.PeerID, "build host", "space-1", sobject.SOParticipantRole_SOParticipantRole_WRITER)

	// Read the setup record and verify its fields.
	record, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatalf("read setup record: %v", err)
	}
	if record.Ticket != first.Ticket {
		t.Fatal("setup record did not persist ticket")
	}
	if record.PeerID != first.PeerID {
		t.Fatal("setup record peer id mismatch")
	}

	// Run device setup twice and verify the reused ticket.
	out, err = captureStdout(t, func() error {
		return runDeviceCLI(
			t,
			"device",
			"setup",
			"--state-path",
			statePath,
			"--label",
			"build host",
			"--output",
			"json",
		)
	})
	if err != nil {
		t.Fatalf("second device setup: %v", err)
	}
	var second deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(out), &second); err != nil {
		t.Fatalf("parse second setup json: %v: %s", err, out)
	}
	if second.IdentityCreated {
		t.Fatal("second setup should reuse the existing identity")
	}
	if second.PeerID != first.PeerID {
		t.Fatalf("second peer id = %q, want %q", second.PeerID, first.PeerID)
	}
}

// TestDeviceIdentityKeepsPostQuantumBundle loads a post-quantum identity file
// and checks that the Device keeps the peer ID of its key bundle and that its
// link ticket carries the bundle.
func TestDeviceIdentityKeepsPostQuantumBundle(t *testing.T) {
	// Write an identity whose peer ID hashes a key bundle.
	sigPriv, kemPriv, bundle, want, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data, err := keypem.MarshalIdentityPem(sigPriv, kemPriv, bundle)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "identity.pem")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	// Load it and build the ticket.
	priv, pid, _, err := loadDeviceIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if pid != want {
		t.Fatalf("device peer id = %s, want %s", pid, want)
	}
	encoded, _, err := buildDeviceSpaceLinkTicket(deviceSpaceLinkTicketArgs{
		priv: priv, agentPeerID: pid, label: "build host", expiresIn: time.Minute, now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// The ticket's bundle must name the same peer.
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	ticket := &s4wave_provider_spacewave.SpaceLinkAuthTicket{}
	if err := ticket.UnmarshalVT(raw); err != nil {
		t.Fatal(err)
	}
	got, err := peer.IDFromBundle(ticket.GetAgentKeyBundle())
	if err != nil || got != want {
		t.Fatalf("ticket bundle peer id = %s (%v), want %s", got, err, want)
	}
}

func TestApplyDeviceCompletionDispatchesLocalPrefixBeforeCloudDecode(t *testing.T) {
	// Encode a local Space link completion payload.
	data, err := (&s4wave_session.LocalSpaceLinkCompletion{}).MarshalVT()
	if err != nil {
		t.Fatalf("marshal local completion: %v", err)
	}
	encoded := deviceLocalCompletionPrefix + base64.StdEncoding.EncodeToString(data)
	_, err = applyDeviceCompletion(&deviceSetupRecord{SetupState: deviceSetupStateWaiting}, encoded, time.Now())
	if err == nil || !strings.Contains(err.Error(), "device setup ticket is missing") {
		t.Fatalf("apply local completion error = %v, want missing setup ticket after local dispatch", err)
	}
}

func TestDeviceCompleteImportsApprovalCompletionIntoSetupState(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup through the CLI.
	setupOut, err := captureStdout(t, func() error {
		return runDeviceCLI(
			t,
			"device",
			"setup",
			"--state-path",
			statePath,
			"--label",
			"build host",
			"--output",
			"json",
		)
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	var setup deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(setupOut), &setup); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, setupOut)
	}
	var mountReq *s4wave_provider_spacewave.MountLinkedDeviceSessionRequest
	var upsertRecord *deviceSetupRecord
	withDeviceMountSessionStub(t, func(
		ctx context.Context,
		client *sdkClient,
		req *s4wave_provider_spacewave.MountLinkedDeviceSessionRequest,
	) (*s4wave_provider_spacewave.MountLinkedDeviceSessionResponse, error) {
		mountReq = req.CloneVT()
		return &s4wave_provider_spacewave.MountLinkedDeviceSessionResponse{
			SessionListEntry: &core_session.SessionListEntry{
				SessionIndex: 7,
				SessionRef: &core_session.SessionRef{
					ProviderResourceRef: &core_provider.ProviderResourceRef{
						Id:                req.GetSessionId(),
						ProviderAccountId: req.GetAccountId(),
						ProviderId:        "spacewave",
					},
				},
			},
		}, nil
	})
	withDeviceObjectUpsertStub(t, func(ctx context.Context, client *sdkClient, record *deviceSetupRecord, onBlocked func(error)) (string, error) {
		upsertRecord = record
		return "devices/build-host", nil
	})

	// Build the approval completion and run device complete.
	completion := buildDeviceCompletion(
		t,
		setup.Ticket,
		s4wave_provider_spacewave.SpaceLinkCallbackStatus_SpaceLinkCallbackStatus_OK,
		"",
	)
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(
			t,
			"device",
			"complete",
			"--state-path",
			statePath,
			"--completion",
			completion,
			"--output",
			"json",
		)
	})
	if err != nil {
		t.Fatalf("device complete: %v", err)
	}

	// Parse the complete output and check the setup state.
	var got deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(out), &got); err != nil {
		t.Fatalf("parse complete json: %v: %s", err, out)
	}
	if got.SetupState != deviceSetupStateSessionReady {
		t.Fatalf("setup state = %q, want %q", got.SetupState, deviceSetupStateSessionReady)
	}

	// Check the completion status and account fields.
	if got.CompletionStatus != "ok" {
		t.Fatalf("completion status = %q, want ok", got.CompletionStatus)
	}
	if got.AccountID != "acct-device" {
		t.Fatalf("account id = %q, want acct-device", got.AccountID)
	}
	if got.ResourceID != base64.StdEncoding.EncodeToString([]byte("space-1")) {
		t.Fatalf("resource id = %q", got.ResourceID)
	}

	// Check the session peer and ID fields.
	if got.SessionPeerID != setup.PeerID {
		t.Fatalf("session peer = %q, want %q", got.SessionPeerID, setup.PeerID)
	}
	if got.SessionID == "" {
		t.Fatal("session id is empty")
	}

	// Check the device object field.
	if got.DeviceObjectKey != "devices/build-host" {
		t.Fatalf("device object key = %q, want devices/build-host", got.DeviceObjectKey)
	}

	// Check the mounted linked session request.
	if mountReq == nil {
		t.Fatal("device completion did not mount linked session")
	}
	if mountReq.GetAccountId() != "acct-device" {
		t.Fatalf("mount account id = %q, want acct-device", mountReq.GetAccountId())
	}
	if mountReq.GetSessionId() != got.SessionID {
		t.Fatalf("mount session id = %q, want %q", mountReq.GetSessionId(), got.SessionID)
	}

	// Check the mount label field.
	// Check the mount label field.
	if mountReq.GetLabel() != "build host" {
		t.Fatalf("mount label = %q, want build host", mountReq.GetLabel())
	}

	// Check the mount peer ID and session key material.
	if mountReq.GetSessionPeerId() != setup.PeerID {
		t.Fatalf("mount peer id = %q, want %q", mountReq.GetSessionPeerId(), setup.PeerID)
	}
	if len(mountReq.GetSessionPemPrivateKey()) == 0 {
		t.Fatal("mount request missing session PEM")
	}
	if upsertRecord == nil {
		t.Fatal("device completion did not create or update the Device object")
	}
	if id, ok := upsertRecord.openedSession(); !ok || id != (sessionIdentity{accountID: "acct-device", sessionID: got.SessionID}) {
		t.Fatalf("upsert session = %+v %v, want the mounted session", id, ok)
	}
	if upsertRecord.ResourceID != base64.StdEncoding.EncodeToString([]byte("space-1")) {
		t.Fatalf("upsert resource id = %q", upsertRecord.ResourceID)
	}

	// Read the setup record and verify the imported state.
	record, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatalf("read setup record: %v", err)
	}
	if record.SetupState != deviceSetupStateSessionReady || record.Completion != completion {
		t.Fatalf("record did not persist imported completion: %#v", record)
	}
	if record.DeviceObjectKey != "devices/build-host" {
		t.Fatalf("record device object key = %q, want devices/build-host", record.DeviceObjectKey)
	}
}

func TestDeviceCompletePersistsCompletionWhenSessionMountFails(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup through the CLI.
	setupOut, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "setup", "--state-path", statePath, "--output", "json")
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}

	// Parse the setup output and stub the session mount failure.
	var setup deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(setupOut), &setup); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, setupOut)
	}
	mountErr := errors.New("session unavailable")
	withDeviceMountSessionStub(t, func(
		ctx context.Context,
		client *sdkClient,
		req *s4wave_provider_spacewave.MountLinkedDeviceSessionRequest,
	) (*s4wave_provider_spacewave.MountLinkedDeviceSessionResponse, error) {
		if mountErr != nil {
			return nil, mountErr
		}
		return &s4wave_provider_spacewave.MountLinkedDeviceSessionResponse{
			SessionListEntry: &core_session.SessionListEntry{SessionIndex: 7},
		}, nil
	})
	upsertCalled := false
	upsertErr := errors.New("Device object must not be created before session readiness")
	withDeviceObjectUpsertStub(t, func(
		ctx context.Context,
		client *sdkClient,
		record *deviceSetupRecord,
		onBlocked func(error),
	) (string, error) {
		upsertCalled = true
		if upsertErr != nil {
			return "", upsertErr
		}
		return deviceObjectKey(record.PeerID)
	})

	// Build the approval completion and run device complete.
	completion := buildDeviceCompletion(
		t,
		setup.Ticket,
		s4wave_provider_spacewave.SpaceLinkCallbackStatus_SpaceLinkCallbackStatus_OK,
		"",
	)
	_, err = captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "complete", "--state-path", statePath, "--completion", completion)
	})
	if err == nil {
		t.Fatal("device complete succeeded despite mount failure")
	}

	// Check the setup record kept the imported completion.
	record, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatalf("read setup record: %v", err)
	}
	if upsertCalled {
		t.Fatal("Device object upsert ran before session readiness")
	}

	// Check the failure reason and preserved completion payload.
	if record.SetupState != deviceSetupStateImported {
		t.Fatalf("setup state = %q, want imported completion after mount failure", record.SetupState)
	}
	if !strings.Contains(record.FailureReason, "mount linked device session") {
		t.Fatalf("failure reason = %q, want mount owner context", record.FailureReason)
	}
	if record.Completion != completion {
		t.Fatal("completion payload was not preserved after mount failure")
	}

	// Stub the mount success and the Device object upsert.
	mountErr = nil
	var upserted *deviceSetupRecord
	withDeviceObjectUpsertStub(t, func(
		ctx context.Context,
		client *sdkClient,
		record *deviceSetupRecord,
		onBlocked func(error),
	) (string, error) {
		upserted = record
		return deviceObjectKey(record.PeerID)
	})

	// Run device complete and check the recorded output.
	_, err = captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "complete", "--state-path", statePath, "--completion", completion)
	})
	if err != nil {
		t.Fatalf("retry device complete after mount recovery: %v", err)
	}
	if upserted == nil {
		t.Fatal("retry did not reach deterministic Device object upsert")
	}
	if upserted.PeerID != setup.PeerID {
		t.Fatalf("retry peer id = %q, want %q", upserted.PeerID, setup.PeerID)
	}
	record, err = readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatalf("read recovered setup record: %v", err)
	}
	if record.SetupState != deviceSetupStateSessionReady {
		t.Fatalf("recovered setup state = %q, want session ready", record.SetupState)
	}
	if want := mustDeviceObjectKey(t, setup.PeerID); record.DeviceObjectKey != want {
		t.Fatalf("recovered Device object key = %q, want %q", record.DeviceObjectKey, want)
	}
}

func TestDeviceCompletePreservesCompletionWhenDeviceObjectUpsertFails(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup through the CLI.
	setupOut, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "setup", "--state-path", statePath, "--output", "json")
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	var setup deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(setupOut), &setup); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, setupOut)
	}
	withDeviceMountSessionStub(t, func(
		ctx context.Context,
		client *sdkClient,
		req *s4wave_provider_spacewave.MountLinkedDeviceSessionRequest,
	) (*s4wave_provider_spacewave.MountLinkedDeviceSessionResponse, error) {
		return &s4wave_provider_spacewave.MountLinkedDeviceSessionResponse{
			SessionListEntry: &core_session.SessionListEntry{SessionIndex: 9},
		}, nil
	})
	withDeviceObjectUpsertStub(t, func(ctx context.Context, client *sdkClient, record *deviceSetupRecord, onBlocked func(error)) (string, error) {
		return "", errors.New("world write rejected")
	})

	// Build the approval completion and run device complete.
	completion := buildDeviceCompletion(
		t,
		setup.Ticket,
		s4wave_provider_spacewave.SpaceLinkCallbackStatus_SpaceLinkCallbackStatus_OK,
		"",
	)
	_, err = captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "complete", "--state-path", statePath, "--completion", completion)
	})
	if err == nil {
		t.Fatal("device complete succeeded despite Device object write failure")
	}

	// Check the setup record kept the imported completion.
	record, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatalf("read setup record: %v", err)
	}
	if record.SetupState != deviceSetupStateImported {
		t.Fatalf("setup state = %q, want imported completion after Device object write failure", record.SetupState)
	}
	if !strings.Contains(record.FailureReason, "create or update device object") {
		t.Fatalf("failure reason = %q, want Device object owner context", record.FailureReason)
	}
	if record.Completion != completion {
		t.Fatal("completion payload was not preserved after object write failure")
	}
	if record.DeviceObjectKey != "" {
		t.Fatalf("device object key = %q, want empty after failed write", record.DeviceObjectKey)
	}
}

func TestDeviceCompleteRecordsRetryableFailureAndSetupCanRegenerateTicket(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup through the CLI.
	setupOut, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "setup", "--state-path", statePath, "--output", "json")
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	var setup deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(setupOut), &setup); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, setupOut)
	}

	// Build the approval completion and run device complete.
	completion := buildDeviceCompletion(
		t,
		setup.Ticket,
		s4wave_provider_spacewave.SpaceLinkCallbackStatus_SpaceLinkCallbackStatus_DENIED,
		"owner denied approval",
	)
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "complete", "--state-path", statePath, "--completion", completion, "--output", "json")
	})
	if err != nil {
		t.Fatalf("device complete denied: %v", err)
	}
	var failed deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(out), &failed); err != nil {
		t.Fatalf("parse failed completion json: %v: %s", err, out)
	}
	if failed.SetupState != deviceSetupStateFailed {
		t.Fatalf("setup state = %q, want %q", failed.SetupState, deviceSetupStateFailed)
	}
	if failed.CompletionStatus != "denied" || failed.FailureReason != "owner denied approval" {
		t.Fatalf("failure = %q/%q, want denied/owner denied approval", failed.CompletionStatus, failed.FailureReason)
	}

	// Rerun device complete with a retry completion.
	retryOut, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "setup", "--state-path", statePath, "--output", "json")
	})
	if err != nil {
		t.Fatalf("retry setup: %v", err)
	}
	var retry deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(retryOut), &retry); err != nil {
		t.Fatalf("parse retry setup json: %v: %s", err, retryOut)
	}
	if retry.SetupState != deviceSetupStateWaiting {
		t.Fatalf("retry setup state = %q, want %q", retry.SetupState, deviceSetupStateWaiting)
	}
	if retry.IdentityCreated {
		t.Fatal("retry setup should reuse the existing device identity")
	}
	if retry.PeerID != setup.PeerID {
		t.Fatalf("retry peer id = %q, want %q", retry.PeerID, setup.PeerID)
	}
	if retry.Ticket == setup.Ticket {
		t.Fatal("retry setup reused the denied ticket")
	}
}

func TestDeviceCompleteRejectsMismatchedNonceWithoutChangingState(t *testing.T) {
	// Clear the state and socket path environment and stub the daemon.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Stub the daemon dial and autostart hooks.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device setup through the CLI.
	setupOut, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "setup", "--state-path", statePath, "--output", "json")
	})
	if err != nil {
		t.Fatalf("device setup: %v", err)
	}
	var setup deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(setupOut), &setup); err != nil {
		t.Fatalf("parse setup json: %v: %s", err, setupOut)
	}

	// Build the approval completion and run device complete.
	completion := buildDeviceCompletion(
		t,
		setup.Ticket,
		s4wave_provider_spacewave.SpaceLinkCallbackStatus_SpaceLinkCallbackStatus_OK,
		"",
	)
	completionBytes, err := base64.StdEncoding.DecodeString(completion)
	if err != nil {
		t.Fatalf("decode completion: %v", err)
	}
	callback := &s4wave_provider_spacewave.SpaceLinkCallback{}
	if err := callback.UnmarshalVT(completionBytes); err != nil {
		t.Fatalf("unmarshal completion: %v", err)
	}
	callback.Nonce = []byte("not-the-ticket-nonce")
	mutated, err := callback.MarshalVT()
	if err != nil {
		t.Fatalf("marshal mutated completion: %v", err)
	}

	// Rerun device complete and expect an error.
	_, err = captureStdout(t, func() error {
		return runDeviceCLI(
			t,
			"device",
			"complete",
			"--state-path",
			statePath,
			"--completion",
			base64.StdEncoding.EncodeToString(mutated),
		)
	})
	if err == nil {
		t.Fatal("device complete accepted mismatched nonce")
	}
	record, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatalf("read setup record: %v", err)
	}
	if record.SetupState != deviceSetupStateWaiting {
		t.Fatalf("setup state changed after rejected completion: %q", record.SetupState)
	}
}

func TestDeviceStatusUsesSocketOverrideWithoutAutostart(t *testing.T) {
	// Clear the state and socket path environment.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Run device status through the CLI and check the output.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	socketPath := filepath.Join(shortSocketTempDir(t), "desktop.sock")
	if err := (&deviceSetupRecord{SetupState: deviceSetupStateLocalReady}).write(statePath); err != nil {
		t.Fatalf("write setup record: %v", err)
	}
	var dialed string
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		dialed = sockPath
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run with --socket-path")
		return nil
	})

	// Run device status through the CLI and check the output.
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "status", "--state-path", statePath, "--socket-path", socketPath, "--output", "json")
	})
	if err != nil {
		t.Fatalf("device status: %v", err)
	}
	if dialed != socketPath {
		t.Fatalf("dialed socket = %q, want %q", dialed, socketPath)
	}
	var got deviceStatusOutput
	if err := parseDeviceStatusOutputJSON([]byte(out), &got); err != nil {
		t.Fatalf("parse status json: %v: %s", err, out)
	}
	if got.SetupState != deviceSetupStateLocalReady {
		t.Fatalf("setup state = %q, want %q", got.SetupState, deviceSetupStateLocalReady)
	}
	if got.Socket != socketPath {
		t.Fatalf("socket = %q, want %q", got.Socket, socketPath)
	}
	if got.StatePath != statePath {
		t.Fatalf("state path = %q, want %q", got.StatePath, statePath)
	}
}

// TestDeviceStatusReportsGoneSetupSession checks that status reports the
// session a session-ready setup opened as gone while the session list lacks
// it, even when another session holds a lower index, and as ready at its
// current index once the list holds it.
func TestDeviceStatusReportsGoneSetupSession(t *testing.T) {
	record := &deviceSetupRecord{SetupState: deviceSetupStateSessionReady, AccountID: "account", SessionID: "session"}
	other := testSessionEntry(4, "other-account", "other-session")

	// A list without the session reports it gone, with no index.
	out := newDeviceStatusOutput(record, "state", "sock")
	setDeviceSessionState(&out, record, []*core_session.SessionListEntry{other})
	if out.SessionState != deviceSessionStateGone || out.SessionIndex != 0 {
		t.Fatalf("gone session status = %q at %d", out.SessionState, out.SessionIndex)
	}
	var got deviceStatusOutput
	if err := parseDeviceStatusOutputJSON(marshalDeviceStatusOutput(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.SessionState != deviceSessionStateGone {
		t.Fatalf("status json session state = %q, want gone", got.SessionState)
	}

	// A list holding the session reports it ready at its index.
	out = newDeviceStatusOutput(record, "state", "sock")
	setDeviceSessionState(&out, record, []*core_session.SessionListEntry{other, testSessionEntry(7, "account", "session")})
	if out.SessionState != deviceSessionStateReady || out.SessionIndex != 7 {
		t.Fatalf("listed session status = %q at %d", out.SessionState, out.SessionIndex)
	}

	// A setup that opened no session reports no session state.
	waiting := &deviceSetupRecord{SetupState: deviceSetupStateImported, AccountID: "account", SessionID: "session"}
	out = newDeviceStatusOutput(waiting, "state", "sock")
	setDeviceSessionState(&out, waiting, nil)
	if out.SessionState != "" {
		t.Fatalf("unopened session status = %q, want none", out.SessionState)
	}
}

func TestDeviceStatusReportsNotConfiguredWhenSetupStateMissing(t *testing.T) {
	// Clear the state and socket path environment.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)

	// Run device status through the CLI and check the output.
	statePath := filepath.Join(shortSocketTempDir(t), "state")
	withDeviceDaemonStub(t, func(sockPath string, call int) (net.Conn, error) {
		return newTestDaemonConn(t), nil
	}, func(_ context.Context, path string) error {
		t.Fatal("autostart must not run after successful dial")
		return nil
	})

	// Run device status through the CLI and check the output.
	out, err := captureStdout(t, func() error {
		return runDeviceCLI(t, "device", "status", "--state-path", statePath)
	})
	if err != nil {
		t.Fatalf("device status: %v", err)
	}
	if !strings.Contains(out, "Setup:") || !strings.Contains(out, "not configured") {
		t.Fatalf("status output missing not configured: %s", out)
	}
}

func runDeviceCLI(t *testing.T, args ...string) error {
	// Run the CLI command with the given arguments.
	t.Helper()

	// Build the CLI app and run the command arguments.
	app := cli.NewApp()
	app.Name = "spacewave"
	app.HideVersion = true
	app.Commands = []*cli.Command{newDeviceCommand(nil)}
	return app.RunContext(context.Background(), append([]string{"spacewave"}, args...))
}

func runDeviceCLIWithGlobalStatePath(t *testing.T, statePath string, args ...string) error {
	// Stub the device object upsert hook.
	t.Helper()

	// Retain the production hook and install the stub.
	var rootStatePath string
	app := cli.NewApp()
	app.Name = "spacewave"
	app.HideVersion = true
	app.Flags = []cli.Flag{statePathFlag(&rootStatePath)}
	app.Commands = []*cli.Command{newDeviceCommand(nil)}
	return app.RunContext(context.Background(), append([]string{"spacewave", "--state-path", statePath}, args...))
}

func buildDeviceCompletion(
	t *testing.T,
	ticket string,
	status s4wave_provider_spacewave.SpaceLinkCallbackStatus,
	message string,
) string {
	// Decode the stored ticket payload.
	t.Helper()

	// Decode the ticket payload from the setup record.
	payload, err := (&deviceSetupRecord{Ticket: ticket}).ticketPayload()
	if err != nil {
		t.Fatalf("decode setup ticket payload: %v", err)
	}
	completion := &s4wave_provider_spacewave.SpaceLinkCallback{
		Status:       status,
		Nonce:        payload.GetNonce(),
		ErrorMessage: message,
	}
	if status == s4wave_provider_spacewave.SpaceLinkCallbackStatus_SpaceLinkCallbackStatus_OK {
		completion.AccountId = "acct-device"
		completion.ResourceId = []byte("space-1")
		completion.SessionPeerId = payload.GetAgentPeerId()
	}
	data, err := completion.MarshalVT()
	if err != nil {
		t.Fatalf("marshal completion: %v", err)
	}
	return base64.StdEncoding.EncodeToString(data)
}

func withDeviceMountSessionStub(
	t *testing.T,
	mount func(context.Context, *sdkClient, *s4wave_provider_spacewave.MountLinkedDeviceSessionRequest) (*s4wave_provider_spacewave.MountLinkedDeviceSessionResponse, error),
) {
	t.Helper()

	oldMount := deviceMountLinkedSession
	t.Cleanup(func() {
		deviceMountLinkedSession = oldMount
	})
	deviceMountLinkedSession = mount
}

// withDeviceObjectUpsertStub replaces the Device World writer for this test.
func withDeviceObjectUpsertStub(
	t *testing.T,
	upsert func(context.Context, *sdkClient, *deviceSetupRecord, func(error)) (string, error),
) {
	t.Helper()

	oldUpsert := deviceUpsertObject
	t.Cleanup(func() {
		deviceUpsertObject = oldUpsert
	})
	deviceUpsertObject = upsert
}

func assertDeviceTicket(
	t *testing.T,
	encoded string,
	wantPeerID string,
	wantLabel string,
	wantTargetHint string,
	wantRole sobject.SOParticipantRole,
) {
	// Decode and verify the device setup ticket payload.
	t.Helper()

	// Decode the base64 ticket payload.
	ticketBytes, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode ticket: %v", err)
	}

	// Unmarshal the ticket and its payload.
	ticket := &s4wave_provider_spacewave.SpaceLinkAuthTicket{}
	if err := ticket.UnmarshalVT(ticketBytes); err != nil {
		t.Fatalf("unmarshal ticket: %v", err)
	}
	payload := &s4wave_provider_spacewave.SpaceLinkAuthRequest{}
	if err := payload.UnmarshalVT(ticket.GetPayload()); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}

	// Check the agent peer ID and payload signature.
	agentPeerID, err := peer.IDFromBytes(payload.GetAgentPeerId())
	if err != nil {
		t.Fatalf("parse peer id: %v", err)
	}
	if agentPeerID.String() != wantPeerID {
		t.Fatalf("ticket peer id = %q, want %q", agentPeerID.String(), wantPeerID)
	}

	// Verify the payload signature with the agent's public key.
	pub, err := agentPeerID.ExtractPublicKey()
	if err != nil {
		t.Fatalf("extract public key: %v", err)
	}
	ok, err := pub.Verify(ticket.GetPayload(), ticket.GetAgentSignature())
	if err != nil {
		t.Fatalf("verify signature: %v", err)
	}
	if !ok {
		t.Fatal("ticket signature did not verify")
	}

	// Check the payload version and requested session fields.
	if payload.GetVersion() != deviceSpaceLinkAuthRequestVersion {
		t.Fatalf("ticket version = %d, want %d", payload.GetVersion(), deviceSpaceLinkAuthRequestVersion)
	}
	if payload.GetSessionType() != core_session.SessionType_SESSION_TYPE_DEVICE {
		t.Fatalf("session type = %v, want DEVICE", payload.GetSessionType())
	}
	if payload.GetLabel() != wantLabel {
		t.Fatalf("label = %q, want %q", payload.GetLabel(), wantLabel)
	}

	// Check the target hint, role, and nonce length.
	if string(payload.GetTargetHint()) != wantTargetHint {
		t.Fatalf("target hint = %q, want %q", string(payload.GetTargetHint()), wantTargetHint)
	}
	if payload.GetRequestedRole() != wantRole {
		t.Fatalf("role = %v, want %v", payload.GetRequestedRole(), wantRole)
	}
	if len(payload.GetNonce()) != deviceSetupNonceLength {
		t.Fatalf("nonce length = %d, want %d", len(payload.GetNonce()), deviceSetupNonceLength)
	}
	if payload.GetCompletionMode() != s4wave_provider_spacewave.SpaceLinkCompletionMode_SpaceLinkCompletionMode_CLI {
		t.Fatalf("completion mode = %v, want CLI", payload.GetCompletionMode())
	}
	if payload.GetCallbackUrl() != "" {
		t.Fatalf("callback url = %q, want empty", payload.GetCallbackUrl())
	}
	if time.Unix(payload.GetExpiresAt(), 0).Before(time.Now()) {
		t.Fatalf("ticket already expired at %d", payload.GetExpiresAt())
	}
}

func parseDeviceStatusOutputJSON(data []byte, out *deviceStatusOutput) error {
	// Parse the JSON document and require an object.
	var parser fastjson.Parser
	v, err := parser.ParseBytes(data)
	if err != nil {
		return err
	}
	if v.Type() != fastjson.TypeObject {
		return errors.New("device status output must be object")
	}

	// Read every output field from the JSON object.
	out.DaemonStatus = string(v.GetStringBytes("daemonStatus"))
	out.SetupState = string(v.GetStringBytes("setupState"))
	out.StatePath = string(v.GetStringBytes("statePath"))
	out.Socket = string(v.GetStringBytes("socket"))
	out.PeerID = string(v.GetStringBytes("peerId"))
	out.Label = string(v.GetStringBytes("label"))
	out.RequestedRole = string(v.GetStringBytes("requestedRole"))
	out.TargetHint = string(v.GetStringBytes("targetHint"))

	// Read the completion and session fields.
	out.CompletionMode = string(v.GetStringBytes("completionMode"))
	out.CompletionAt = v.GetInt64("completionAt")
	out.CompletionStatus = string(v.GetStringBytes("completionStatus"))
	out.AccountID = string(v.GetStringBytes("accountId"))
	out.ResourceID = string(v.GetStringBytes("resourceId"))

	// Read the session and ticket fields.
	out.SessionID = string(v.GetStringBytes("sessionId"))
	out.SessionState = string(v.GetStringBytes("sessionState"))
	out.SessionIndex = uint32(v.GetUint("sessionIndex"))
	out.SessionPeerID = string(v.GetStringBytes("sessionPeerId"))
	out.DeviceObjectKey = string(v.GetStringBytes("deviceObjectKey"))
	out.FailureReason = string(v.GetStringBytes("failureReason"))
	out.ExpiresAt = v.GetInt64("expiresAt")

	// Read the ticket and identity fields.
	out.Ticket = string(v.GetStringBytes("ticket"))
	out.IdentityCreated = v.GetBool("identityCreated")
	return nil
}

func withDeviceDaemonStub(
	t *testing.T,
	dial func(sockPath string, call int) (net.Conn, error),
	start func(context.Context, string) error,
) {
	// Restore the production daemon dial hook after the test.
	t.Helper()

	// Retain the production hook and install the stub.
	oldDial := connectDaemonDial
	oldBuildClient := connectDaemonBuildClient
	oldStart := connectDaemonStart
	t.Cleanup(func() {
		connectDaemonDial = oldDial
		connectDaemonBuildClient = oldBuildClient
		connectDaemonStart = oldStart
	})

	// Count daemon dials and stub each connection.
	var dialCount int
	connectDaemonDial = func(ctx context.Context, sockPath string) (net.Conn, error) {
		dialCount++
		return dial(sockPath, dialCount)
	}
	connectDaemonBuildClient = func(ctx context.Context, conn net.Conn) (*sdkClient, error) {
		return &sdkClient{conn: conn}, nil
	}
	connectDaemonStart = start
}

func newTestDaemonConn(t *testing.T) net.Conn {
	t.Helper()

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		clientConn.Close()
		serverConn.Close()
	})
	return clientConn
}

func TestOpenLocalDeviceSessionPersistsActivationBeforeProjection(t *testing.T) {
	// Seed the state path and stub the session mount hook.
	statePath := t.TempDir()
	record := &deviceSetupRecord{SetupState: deviceSetupStateImported, PeerID: "peer", ResourceID: "resource"}
	oldMount := deviceMountLocalSession
	deviceMountLocalSession = func(context.Context, *sdkClient, string, *deviceSetupRecord) (*deviceSetupRecord, error) {
		// Copy the setup record with a mutated field.
		next := *record
		next.AccountID = "account"
		next.SessionID = "session"
		next.SessionPeerID = "peer"
		next.SetupState = deviceSetupStateSessionReady
		return &next, nil
	}
	t.Cleanup(func() { deviceMountLocalSession = oldMount })

	// Stub the Device object upsert to fail.
	withDeviceObjectUpsertStub(t, func(context.Context, *sdkClient, *deviceSetupRecord, func(error)) (string, error) {
		return "", errors.New("base World root is stale")
	})
	got, err := (*sdkClient)(nil).openLocalDeviceSession(context.Background(), statePath, record)
	if err != nil {
		t.Fatal(err)
	}
	if got.SetupState != deviceSetupStateImported || got.SessionID != "session" || got.AccountID != "account" || got.DeviceObjectKey != "" {
		t.Fatalf("pending activation = %+v", got)
	}
	persisted, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.SessionID != "session" || persisted.SetupState != deviceSetupStateImported || persisted.FailureReason == "" {
		t.Fatalf("persisted pending activation = %+v", persisted)
	}
}

// TestOpenLocalDeviceSessionProjectsReadyDevice checks that the Device object
// is written in the session-ready state the persisted record reaches, so
// Forge can select the Device.
func TestOpenLocalDeviceSessionProjectsReadyDevice(t *testing.T) {
	// Seed the state path and stub the session mount hook.
	statePath := t.TempDir()
	record := &deviceSetupRecord{SetupState: deviceSetupStateImported, PeerID: "peer", ResourceID: "resource"}
	oldMount := deviceMountLocalSession
	deviceMountLocalSession = func(context.Context, *sdkClient, string, *deviceSetupRecord) (*deviceSetupRecord, error) {
		next := *record
		next.AccountID, next.SessionID = "account", "session"
		return &next, nil
	}
	t.Cleanup(func() { deviceMountLocalSession = oldMount })

	// Record the setup state the Device object is projected with.
	var projected string
	withDeviceObjectUpsertStub(t, func(_ context.Context, _ *sdkClient, current *deviceSetupRecord, _ func(error)) (string, error) {
		projected = current.SetupState
		return "devices/key", nil
	})
	got, err := (*sdkClient)(nil).openLocalDeviceSession(context.Background(), statePath, record)
	if err != nil {
		t.Fatal(err)
	}
	if projected != deviceSetupStateSessionReady {
		t.Fatalf("projected setup state = %q, want %q", projected, deviceSetupStateSessionReady)
	}
	persisted, err := readDeviceSetupRecord(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*deviceSetupRecord{got, persisted} {
		if r.SetupState != deviceSetupStateSessionReady || r.DeviceObjectKey != "devices/key" || r.FailureReason != "" {
			t.Fatalf("ready activation = %+v", r)
		}
	}
}

// mustDeviceObjectKey returns the Device object key for peerID.
func mustDeviceObjectKey(t *testing.T, peerID string) string {
	t.Helper()
	key, err := deviceObjectKey(peerID)
	if err != nil {
		t.Fatalf("device object key: %v", err)
	}
	return key
}
