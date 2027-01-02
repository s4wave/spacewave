package wifiaware_test

import (
	"bytes"
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/sirupsen/logrus"
)

// floodDriver is a radio on which one device advertises many pairing peers.
type floodDriver struct {
	*wifiaware.SimDriver

	// infos holds the service info of each advertised peer.
	infos [][]byte
	// opened is the number of data paths requested.
	opened atomic.Int32
	// delivered is closed once every advertisement was delivered.
	delivered chan struct{}
}

// Subscribe delivers the advertisements one at a time.
func (d *floodDriver) Subscribe(ctx context.Context, _ string, onMatch func(wifiaware.DiscoveredPeer)) (func(), error) {
	go func() {
		defer close(d.delivered)
		for _, info := range d.infos {
			onMatch(wifiaware.DiscoveredPeer{PeerHandle: "flood", ServiceInfo: info})
			time.Sleep(time.Millisecond)
		}
	}()
	return func() {}, nil
}

// OpenDataPath counts the request and fails.
func (d *floodDriver) OpenDataPath(context.Context, string) (net.Addr, error) {
	d.opened.Add(1)
	return nil, errors.New("unreachable")
}

// TestPairingBeaconBoundsDials checks that a nearby device cannot make the
// joining side dial an unlimited number of advertised peers.
func TestPairingBeaconBoundsDials(t *testing.T) {
	// Advertise 300 offering peers.
	drv := &floodDriver{SimDriver: wifiaware.NewSimRadio().NewDriver("joiner"), delivered: make(chan struct{})}
	defer drv.Close()
	for range 300 {
		_, id := newTestKeyAndPeer(t)
		info, err := wifiaware.EncodePairingServiceInfo(wifiaware.PairingAdvertisement{Role: wifiaware.PairingRoleOffer, Port: 1, PeerID: id})
		if err != nil {
			t.Fatal(err)
		}
		drv.infos = append(drv.infos, info)
	}

	// Join until all of them were seen.
	priv, _ := newTestKeyAndPeer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-drv.delivered
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	if _, err := wifiaware.RunPairingBeacon(ctx, logrus.NewEntry(logrus.New()), wifiaware.PairingBeaconConfig{
		Driver: drv, PrivKey: priv, Role: wifiaware.PairingRoleJoin,
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunPairingBeacon() = %v, want context.Canceled", err)
	}
	if n := drv.opened.Load(); n == 0 || n > 64 {
		t.Fatalf("one beacon opened %d data paths, want 1 to 64", n)
	}
}

// publishHookDriver runs a hook during the first publication.
type publishHookDriver struct {
	*wifiaware.SimDriver

	// once guards hook.
	once sync.Once
	// hook runs before the first publication.
	hook func()
}

// Publish runs the hook and publishes spec.
func (d *publishHookDriver) Publish(ctx context.Context, spec wifiaware.ServiceSpec) (func(), error) {
	d.once.Do(d.hook)
	return d.SimDriver.Publish(ctx, spec)
}

// TestDiscoveryPublishesChangeDuringPublication checks that a Space mounted
// while the controller publishes its beacons is advertised without waiting for
// the next epoch tick.
func TestDiscoveryPublishesChangeDuringPublication(t *testing.T) {
	// Start with one Space and mount a second during the first publication.
	first := rendezvous.Entry{Scope: rendezvous.ScopeSpace, ID: "first", Key: bytes.Repeat([]byte{1}, 32)}
	second := rendezvous.Entry{Scope: rendezvous.ScopeSpace, ID: "second", Key: bytes.Repeat([]byte{2}, 32)}
	set := rendezvous.NewSet()
	set.Rebuild(time.Now(), []rendezvous.Entry{first})
	drv := &publishHookDriver{
		SimDriver: wifiaware.NewSimRadio().NewDriver("local"),
		hook:      func() { set.Rebuild(time.Now(), []rendezvous.Entry{first, second}) },
	}
	defer drv.Close()

	// Run discovery until both are advertised.
	_, local := newTestKeyAndPeer(t)
	ctrl := wifiaware.NewDiscoveryController(logrus.NewEntry(logrus.New()), drv, set, local, 1, nil, nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ctrl.Execute(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	for deadline := time.Now().Add(5 * time.Second); drv.ActivePublications(wifiaware.ServiceName) != 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d beacons are published, want 2", drv.ActivePublications(wifiaware.ServiceName))
		}
	}
}
