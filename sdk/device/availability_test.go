//go:build !tinygo

package s4wave_device_test

import (
	"context"
	"crypto/rand"
	"io"
	"testing"
	"time"

	"bytes"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// TestDeviceAvailabilityFollowsAuthenticatedTransport runs two authenticated
// peers against one Space World and keeps a watch across loss and reconnect.
func TestDeviceAvailabilityFollowsAuthenticatedTransport(t *testing.T) {
	// Start one Space World with a bounded test lifetime.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Give the observing Session and the Device independent persistent identities.
	observerKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	deviceKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	devicePeer, err := peer.IDFromPrivateKey(deviceKey)
	if err != nil {
		t.Fatal(err)
	}

	// Save the Device once, deliberately retaining a stale Online report.
	const objectKey = "devices/transport-test"
	device := &s4wave_device.Device{
		PeerId: devicePeer.String(), Label: "Build Host",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		LastStatus: &s4wave_device.DeviceStatus{Liveness: s4wave_device.DeviceLiveness_DEVICE_LIVENESS_ONLINE},
	}
	tx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	obj, _, err := world.CreateWorldObject(ctx, tx, objectKey, func(cursor *block.Cursor) error {
		cursor.SetBlock(device, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// A valid Device without an observing identity has unknown reachability.
	err = s4wave_device.WatchDeviceAvailability(ctx, tb.Bus, "", tb.WorldState, objectKey, func(value *s4wave_device.DeviceAvailability) error {
		if value.GetState() != s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_UNKNOWN {
			t.Fatal("missing observing identity reported known reachability")
		}
		if value.GetLinkPathClass() != s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_UNKNOWN {
			t.Fatalf("missing observing identity link path class = %v, want UNKNOWN", value.GetLinkPathClass())
		}
		return io.EOF
	})
	if err != io.EOF {
		t.Fatalf("initial snapshot callback result: %v", err)
	}

	// A Device is online to its own Session, which needs no link to reach it.
	err = s4wave_device.WatchDeviceAvailability(ctx, tb.Bus, devicePeer, tb.WorldState, objectKey, func(value *s4wave_device.DeviceAvailability) error {
		if value.GetState() != s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE {
			t.Fatalf("own Device state = %v, want ONLINE", value.GetState())
		}
		if value.GetLinkPathClass() != s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_DIRECT_NEARBY {
			t.Fatalf("own Device link path class = %v, want DIRECT_NEARBY", value.GetLinkPathClass())
		}
		return io.EOF
	})
	if err != io.EOF {
		t.Fatalf("own Device snapshot callback result: %v", err)
	}

	// Publish availability before the observing transport exists.
	observer, err := transport.NewSessionTransport(tb.Logger, tb.Bus, observerKey, "", "")
	if err != nil {
		t.Fatal(err)
	}
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	updates := make(chan *s4wave_device.DeviceAvailability, 8)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- s4wave_device.WatchDeviceAvailability(watchCtx, tb.Bus, observer.GetPeerID(), tb.WorldState, objectKey, func(value *s4wave_device.DeviceAvailability) error {
			select {
			case updates <- value:
				return nil
			case <-watchCtx.Done():
				return watchCtx.Err()
			}
		})
	}()
	awaitDeviceAvailability(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_OFFLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_OFFLINE)

	// Start the observer and admit only this Device on its authenticated UDP link.
	observerDone := make(chan error, 1)
	go func() { observerDone <- observer.Execute(ctx) }()
	if err := observer.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	// Connect, disconnect and reconnect with the same Device key and World record.
	revision, err := tb.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		// Listen on a transport whose loss the observing Session owns directly.
		linkCtx, dropLink := context.WithCancel(ctx)
		addr, err := observer.StartUDP(linkCtx, transport.UDPConfig{
			ListenAddr: "127.0.0.1:0", NamedOnly: true,
			Peers: map[peer.ID]string{devicePeer: ""},
		})
		if err != nil {
			dropLink()
			t.Fatal(err)
		}

		// Establish a fresh authenticated transport incarnation for the same Device.
		deviceCtx, stopDevice := context.WithCancel(ctx)
		remote, err := transport.NewSessionTransport(tb.Logger, nil, deviceKey, "", "")
		if err != nil {
			stopDevice()
			t.Fatal(err)
		}
		remoteDone := make(chan error, 1)
		go func() { remoteDone <- remote.Execute(deviceCtx) }()
		if err := remote.AwaitReady(ctx); err != nil {
			stopDevice()
			t.Fatal(err)
		}
		_, err = remote.StartUDP(deviceCtx, transport.UDPConfig{
			ListenAddr: "127.0.0.1:0", NamedOnly: true,
			Peers: map[peer.ID]string{observer.GetPeerID(): addr.String()},
		})
		if err != nil {
			stopDevice()
			t.Fatal(err)
		}

		// Demand a link through Bifrost's ordinary authenticated dial path.
		_, linkRef, err := remote.GetChildBus().AddDirective(deviceCtx, link.NewEstablishLinkWithPeer(devicePeer, observer.GetPeerID()), nil)
		if err != nil {
			stopDevice()
			t.Fatal(err)
		}
		awaitDeviceAvailability(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_LAN)

		// Drop the live transport and demand Offline without a status write.
		dropLink()
		awaitDeviceAvailability(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_OFFLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_OFFLINE)
		stopDevice()
		<-remoteDone
		linkRef.Release()
		currentRevision, err := tb.Engine.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if currentRevision != revision {
			t.Fatalf("transport transition wrote World revision: %d -> %d", revision, currentRevision)
		}
	}

	// Release the watch while the Space stays open, then stop the observer.
	stopWatch()
	if err := <-watchDone; err != context.Canceled {
		t.Fatalf("watch shutdown: %v", err)
	}
	cancel()
	<-observerDone
}

// TestDeviceLinkPathClassFromLinkPath verifies pure Bifrost link.Path to
// DeviceLinkPathClass mapping across Direct nearby, LAN, and Cloud classes.
func TestDeviceLinkPathClassFromLinkPath(t *testing.T) {
	// Check every Bifrost path value maps to its expected UI path class.
	cases := []struct {
		path link.Path
		want s4wave_device.DeviceLinkPathClass
	}{
		{link.PathLocal, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_DIRECT_NEARBY},
		{link.PathLAN, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_LAN},
		{link.PathDirect, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_CLOUD},
		{link.PathRelay, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_CLOUD},
		{link.PathUnknown, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_CLOUD},
	}
	for _, tc := range cases {
		if got := s4wave_device.DeviceLinkPathClassFromLinkPath(tc.path); got != tc.want {
			t.Fatalf("DeviceLinkPathClassFromLinkPath(%v) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// TestDeviceAvailabilityReportsDirectNearbyAndDowngradesToLAN verifies
// WatchDeviceAvailability reports DIRECT_NEARBY when a simulated Wi-Fi Aware
// PathLocal link is active alongside a LAN UDP link, downgrades to LAN when
// the Wi-Fi Aware link drops, and transitions to OFFLINE when all links drop.
func TestDeviceAvailabilityReportsDirectNearbyAndDowngradesToLAN(t *testing.T) {
	// Set up a World with one Device record and two peer identities.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Generate persistent identities for the observing Session and remote Device.
	observerKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	deviceKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	devicePeer, err := peer.IDFromPrivateKey(deviceKey)
	if err != nil {
		t.Fatal(err)
	}

	// Write the durable Device record once.
	const objectKey = "devices/nearby-path-class"
	device := &s4wave_device.Device{
		PeerId:     devicePeer.String(),
		Label:      "Nearby Steam Deck",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
	}
	tx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	obj, _, err := world.CreateWorldObject(ctx, tx, objectKey, func(cursor *block.Cursor) error {
		cursor.SetBlock(device, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Create shared rendezvous sets and simulated Wi-Fi Aware drivers, starting
	// out of NAN range so the LAN UDP link establishes first.
	radio := wifiaware.NewSimRadio()
	drvObs := radio.NewDriver("obs-dev")
	drvRem := radio.NewDriver("rem-dev")
	radio.SetInRange(drvObs, drvRem, false)
	t.Cleanup(func() {
		_ = drvObs.Close()
		_ = drvRem.Close()
	})
	entries := []rendezvous.Entry{{Scope: rendezvous.ScopeSpace, ID: "space-path-class", Key: bytes.Repeat([]byte{0x42}, 32)}}
	setObs, setRem := rendezvous.NewSet(), rendezvous.NewSet()
	now := time.Now()
	setObs.Rebuild(now, entries)
	setRem.Rebuild(now, entries)

	// Construct both SessionTransports with simulated Wi-Fi Aware enabled. An
	// empty local transport keeps LAN discovery off, so the UDP and Wi-Fi
	// Aware links the test drives are the only links between the peers.
	allowAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	observer, err := transport.NewSessionTransport(
		tb.Logger, tb.Bus, observerKey, "", "",
		allowAll,
		transport.WithRendezvousSet(setObs),
		transport.WithWiFiAwareDriver(drvObs),
		transport.WithWiFiAwareCooldown(50*time.Millisecond),
		transport.WithLocalTransport(noLocalTransport),
	)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := transport.NewSessionTransport(
		tb.Logger, nil, deviceKey, "", "",
		allowAll,
		transport.WithRendezvousSet(setRem),
		transport.WithWiFiAwareDriver(drvRem),
		transport.WithWiFiAwareCooldown(50*time.Millisecond),
		transport.WithLocalTransport(noLocalTransport),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Start WatchDeviceAvailability and assert initial OFFLINE projection.
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	updates := make(chan *s4wave_device.DeviceAvailability, 16)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- s4wave_device.WatchDeviceAvailability(watchCtx, tb.Bus, observer.GetPeerID(), tb.WorldState, objectKey, func(value *s4wave_device.DeviceAvailability) error {
			select {
			case updates <- value:
				return nil
			case <-watchCtx.Done():
				return watchCtx.Err()
			}
		})
	}()
	awaitDeviceAvailability(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_OFFLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_OFFLINE)

	// Start both transports while out of NAN range.
	obsCtx, stopObs := context.WithCancel(ctx)
	obsDone := make(chan error, 1)
	go func() { obsDone <- observer.Execute(obsCtx) }()
	t.Cleanup(func() { stopObs(); <-obsDone })
	if err := observer.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	remCtx, stopRem := context.WithCancel(ctx)
	remDone := make(chan error, 1)
	go func() { remDone <- remote.Execute(remCtx) }()
	t.Cleanup(func() { stopRem(); <-remDone })
	if err := remote.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	// Connect a loopback LAN UDP link first and assert ONLINE + LAN.
	udpCtx, dropUDP := context.WithCancel(ctx)
	defer dropUDP()
	udpAddr, err := observer.StartUDP(udpCtx, transport.UDPConfig{
		ListenAddr: "127.0.0.1:0",
		NamedOnly:  true,
		Peers:      map[peer.ID]string{devicePeer: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.StartUDP(udpCtx, transport.UDPConfig{
		ListenAddr: "127.0.0.1:0",
		NamedOnly:  true,
		Peers:      map[peer.ID]string{observer.GetPeerID(): udpAddr.String()},
	}); err != nil {
		t.Fatal(err)
	}
	_, linkRef, err := remote.GetChildBus().AddDirective(udpCtx, link.NewEstablishLinkWithPeer(devicePeer, observer.GetPeerID()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer linkRef.Release()
	awaitDeviceAvailabilityEventually(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_LAN)

	// Bring both peers into simulated Wi-Fi Aware range and verify reactive upgrade to DIRECT_NEARBY.
	radio.SetInRange(drvObs, drvRem, true)
	awaitDeviceAvailabilityEventually(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_DIRECT_NEARBY)

	// Drop the simulated Wi-Fi Aware radio so only the LAN UDP link remains.
	radio.SetInRange(drvObs, drvRem, false)
	_ = drvObs.Close()
	_ = drvRem.Close()
	awaitDeviceAvailabilityEventually(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_LAN)

	// Drop the LAN UDP link and verify transition to OFFLINE.
	dropUDP()
	awaitDeviceAvailabilityEventually(t, ctx, updates, device, s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_OFFLINE, s4wave_device.DeviceLinkPathClass_DEVICE_LINK_PATH_CLASS_OFFLINE)

	// Stop the watch cleanly.
	stopWatch()
	if err := <-watchDone; err != context.Canceled {
		t.Fatalf("watch shutdown: %v", err)
	}
}

// noLocalTransport attaches no process-local transport, which turns LAN
// discovery off for a SessionTransport with a rendezvous set.
func noLocalTransport(context.Context, *logrus.Entry, bus.Bus, peer.ID) (*transport_controller.Controller, func(), error) {
	return nil, func() {}, nil
}

// awaitDeviceAvailability requires each next emitted projection to preserve the
// durable Device and reach the expected transport state and link path class.
func awaitDeviceAvailability(
	t *testing.T,
	ctx context.Context,
	updates <-chan *s4wave_device.DeviceAvailability,
	device *s4wave_device.Device,
	state s4wave_device.DeviceAvailabilityState,
	pathClass s4wave_device.DeviceLinkPathClass,
) {
	// Bound the observed transition independently from the whole test.
	t.Helper()
	select {
	case update := <-updates:
		if !update.GetDevice().EqualVT(device) {
			t.Fatalf("availability changed the durable Device: %v", update.GetDevice())
		}
		if update.GetState() != state {
			t.Fatalf("availability = %v, want %v", update.GetState(), state)
		}
		if update.GetLinkPathClass() != pathClass {
			t.Fatalf("link path class = %v, want %v", update.GetLinkPathClass(), pathClass)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("availability did not reach %v (%v) promptly", state, pathClass)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

// awaitDeviceAvailabilityEventually drains intermediate availability updates
// until the expected state and link path class are observed.
func awaitDeviceAvailabilityEventually(
	t *testing.T,
	ctx context.Context,
	updates <-chan *s4wave_device.DeviceAvailability,
	device *s4wave_device.Device,
	state s4wave_device.DeviceAvailabilityState,
	pathClass s4wave_device.DeviceLinkPathClass,
) {
	// Wait up to 10s for transport discovery or teardown to settle.
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	var last *s4wave_device.DeviceAvailability
	for {
		select {
		case update := <-updates:
			if !update.GetDevice().EqualVT(device) {
				t.Fatalf("availability changed the durable Device: %v", update.GetDevice())
			}
			last = update
			if update.GetState() == state && update.GetLinkPathClass() == pathClass {
				return
			}
		case <-deadline.C:
			t.Fatalf("availability did not reach %v (%v); last=%v", state, pathClass, last)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
