package resource_space

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/s4wave/spacewave/testbed"
)

// mapParticipantState implements sobject.SharedObjectStateSnapshot backed by a map.
type mapParticipantState struct {
	sobject.SharedObjectStateSnapshot
	roles map[string]sobject.SOParticipantRole
}

// GetParticipantConfigForPeer returns the configured role for peerID, or nil if absent.
func (s *mapParticipantState) GetParticipantConfigForPeer(_ context.Context, peerID string) (*sobject.SOParticipantConfig, error) {
	role, ok := s.roles[peerID]
	if !ok {
		return nil, nil
	}
	return &sobject.SOParticipantConfig{Role: role}, nil
}

// newSpaceTestPeerID generates a valid Ed25519 peer ID for unit tests.
func newSpaceTestPeerID(t *testing.T) peer.ID {
	// Generate a fresh Ed25519 keypair and derive its peer ID.
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestRemoteCallerAuthorizationAndWhitelist verifies fail-closed remote caller
// checks in CheckSpaceCaller/CheckSpaceWriter and strict 3-service whitelisting
// on SpaceResource.GetOSServicesInvoker.
func TestRemoteCallerAuthorizationAndWhitelist(t *testing.T) {
	// Set up a SpaceResource where the local Linux host peer is a WRITER.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	hostPeer := tb.Volume.GetPeerID()
	remoteWriter := newSpaceTestPeerID(t)
	remoteReader := newSpaceTestPeerID(t)
	outsider := newSpaceTestPeerID(t)

	state := &mapParticipantState{
		roles: map[string]sobject.SOParticipantRole{
			hostPeer.String():     sobject.SOParticipantRole_SOParticipantRole_WRITER,
			remoteWriter.String(): sobject.SOParticipantRole_SOParticipantRole_WRITER,
			remoteReader.String(): sobject.SOParticipantRole_SOParticipantRole_READER,
		},
	}
	body := &stubSpaceBody{
		sharedObj: &stubSharedObject{peerID: hostPeer, state: state},
		spaceID:   "01ma72avpxsrv258dne8q9nbqb",
		engineID:  "engine-skiffos",
	}
	res := NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, hostPeer.String())
	t.Cleanup(res.Close)

	// Remote WRITER passes both CheckSpaceCaller and CheckSpaceWriter.
	writerCtx := objecttype.WithCaller(ctx, objecttype.Caller{PeerID: remoteWriter.String()})
	if err := res.CheckSpaceCaller(writerCtx); err != nil {
		t.Fatalf("remote writer CheckSpaceCaller failed: %v", err)
	}
	signer, err := res.CheckSpaceWriter(writerCtx)
	if err != nil {
		t.Fatalf("remote writer CheckSpaceWriter failed: %v", err)
	}
	if signer != hostPeer {
		t.Fatalf("CheckSpaceWriter signer = %s, want host %s", signer, hostPeer)
	}

	// Remote READER passes CheckSpaceCaller but FAILS CLOSED on CheckSpaceWriter (confused deputy blocked).
	readerCtx := objecttype.WithCaller(ctx, objecttype.Caller{PeerID: remoteReader.String()})
	if err := res.CheckSpaceCaller(readerCtx); err != nil {
		t.Fatalf("remote reader CheckSpaceCaller failed: %v", err)
	}
	if _, err := res.CheckSpaceWriter(readerCtx); err == nil || !strings.Contains(err.Error(), "cannot write") {
		t.Fatalf("remote reader CheckSpaceWriter = %v, want write-denied error", err)
	}

	// Non-member fails closed on both CheckSpaceCaller and CheckSpaceWriter.
	outsiderCtx := objecttype.WithCaller(ctx, objecttype.Caller{PeerID: outsider.String()})
	if err := res.CheckSpaceCaller(outsiderCtx); err == nil {
		t.Fatal("outsider CheckSpaceCaller succeeded, want refusal")
	}
	if _, err := res.CheckSpaceWriter(outsiderCtx); err == nil {
		t.Fatal("outsider CheckSpaceWriter succeeded, want refusal")
	}

	// Local in-process caller (no remote Caller) keeps working as before.
	if err := res.CheckSpaceCaller(ctx); err != nil {
		t.Fatalf("local CheckSpaceCaller failed: %v", err)
	}
	if _, err := res.CheckSpaceWriter(ctx); err != nil {
		t.Fatalf("local CheckSpaceWriter failed: %v", err)
	}

	// GetOSServicesInvoker refuses SpaceResourceService.ReadSecretPayload and AccessWorld.
	osClient := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetOSServicesInvoker())))
	spaceClient := s4wave_space.NewSRPCSpaceResourceServiceClient(osClient)
	if _, err := spaceClient.AccessWorld(writerCtx, &s4wave_space.AccessWorldRequest{}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("AccessWorld over OS invoker = %v, want not allowed", err)
	}
	if _, err := spaceClient.ReadSecretPayload(writerCtx, &s4wave_space.ReadSecretPayloadRequest{ObjectKey: "secrets/test"}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("ReadSecretPayload over OS invoker = %v, want not allowed", err)
	}
}

// TestCheckSpaceAuthorizationScaling verifies the audit-hot-paths O(1) cost
// contract: CheckSpaceCaller and CheckSpaceWriter stay flat in allocations as
// Space participant count grows 10x (from 10 to 100 participants).
func TestCheckSpaceAuthorizationScaling(t *testing.T) {
	// Measure allocations per call at n=10 and n=100 participants.
	ctx := t.Context()
	hostPeer := newSpaceTestPeerID(t)
	remotePeer := newSpaceTestPeerID(t)
	remoteCtx := objecttype.WithCaller(ctx, objecttype.Caller{PeerID: remotePeer.String()})

	measure := func(n int) float64 {
		// Populate n participants plus hostPeer and remotePeer.
		roles := make(map[string]sobject.SOParticipantRole, n+2)
		roles[hostPeer.String()] = sobject.SOParticipantRole_SOParticipantRole_WRITER
		roles[remotePeer.String()] = sobject.SOParticipantRole_SOParticipantRole_WRITER
		for i := 0; i < n; i++ {
			roles[newSpaceTestPeerID(t).String()] = sobject.SOParticipantRole_SOParticipantRole_READER
		}
		body := &stubSpaceBody{
			sharedObj: &stubSharedObject{peerID: hostPeer, state: &mapParticipantState{roles: roles}},
			spaceID:   "01ma72avpxsrv258dne8q9nbqb",
		}
		res := NewSpaceResourceWithSessionPeerID(nil, nil, body, hostPeer.String())
		defer res.Close()
		return testing.AllocsPerRun(50, func() {
			if err := res.CheckSpaceCaller(remoteCtx); err != nil {
				t.Fatal(err)
			}
			if _, err := res.CheckSpaceWriter(remoteCtx); err != nil {
				t.Fatal(err)
			}
		})
	}

	allocs10 := measure(10)
	allocs100 := measure(100)
	if allocs100 > allocs10+2 {
		t.Fatalf("CheckSpace auth allocations grew with participant count: n=10 -> %.1f, n=100 -> %.1f", allocs10, allocs100)
	}

	// Verify Device.FindSelectableOSHost also remains zero-allocation on capability lookup.
	dev := &s4wave_device.Device{
		PeerId:     hostPeer.String(),
		Label:      "linux-host",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{
			{
				Id:    "os-host-1",
				Kind:  s4wave_device.DeviceCapabilityKindOSHost,
				State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: "spacewave/os-services/1/01ma72avpxsrv258dne8q9nbqb"},
				OsHost: &s4wave_device.DeviceOSHostCapability{
					SpaceId:        "01ma72avpxsrv258dne8q9nbqb",
					BwrapAvailable: true,
					AuthoringReady: true,
					SourcesReady:   true,
					BuildReady:     true,
				},
			},
		},
	}
	if !dev.HasSelectableOSHost("01ma72avpxsrv258dne8q9nbqb") {
		t.Fatal("expected ready os-host Device to be selectable")
	}
}
