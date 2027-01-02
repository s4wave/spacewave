package pairing

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
)

// StartNearby runs an explicit, user-gated Wi-Fi Aware pairing beacon (capped
// at wifiaware.PairingBeaconTimeout, 10 minutes), establishes an authenticated
// direct PathLocal link without any cloud relay, and hands that link to
// Engine.StartDirect. The caller must invoke the returned PairingLink.Release
// after the pairing exchange finishes or is canceled.
func (e *Engine) StartNearby(
	ctx context.Context,
	driver wifiaware.Driver,
	offering bool,
	offerCurrent bool,
	timeout time.Duration,
) (*wifiaware.PairingLink, error) {
	// Select the NAN pairing role matching offering vs joining.
	role := wifiaware.PairingRoleJoin
	if offering {
		role = wifiaware.PairingRoleOffer
	}

	// Run the bounded pairing beacon until a complementary nearby peer links.
	pl, err := wifiaware.RunPairingBeacon(ctx, e.le, wifiaware.PairingBeaconConfig{
		Driver:  driver,
		PrivKey: e.key,
		Role:    role,
		Timeout: timeout,
	})
	if err != nil {
		return nil, errors.Wrap(err, "run nearby pairing beacon")
	}

	// Hand the established PathLocal link into Engine.StartDirect.
	e.StartDirect(pl.Link, offering, offerCurrent)
	return pl, nil
}

// StartNearbyAsync verifies driver availability, publishes StatusWaitingForPeer
// immediately, and runs the explicit user-gated Wi-Fi Aware pairing beacon in
// the background. When a complementary nearby peer connects over PathLocal, it
// retains the link's release callback on the active attempt and runs the SAS
// approval and enrollment exchange directly. Calling Engine.Clear cancels the
// beacon and releases all resources cleanly.
func (e *Engine) StartNearbyAsync(
	ctx context.Context,
	driver wifiaware.Driver,
	offering bool,
	offerCurrent bool,
	label string,
	timeout time.Duration,
	releaseDriver func(),
) error {
	// Verify driver availability synchronously so unsupported hosts fail fast.
	if driver == nil {
		if releaseDriver != nil {
			releaseDriver()
		}
		return wifiaware.ErrUnsupported
	}
	if err := driver.Available(ctx); err != nil {
		if releaseDriver != nil {
			releaseDriver()
		}
		return err
	}

	// Select the NAN pairing role matching offering vs joining.
	role := wifiaware.PairingRoleJoin
	if offering {
		role = wifiaware.PairingRoleOffer
	}

	// Publish StatusWaitingForPeer immediately so WatchPairingStatus updates
	// reactively while the beacon listens for a nearby peer.
	attemptCtx, active := e.begin(offering, offerCurrent, label, "", "", StatusWaitingForPeer)
	if releaseDriver != nil {
		if !e.retain(active, releaseDriver) {
			return nil
		}
	}

	// Run the bounded pairing beacon in the background and register its join
	// gate only while active is still current so Clear cannot deadlock waiting
	// for a goroutine that never started.
	beaconDone := make(chan struct{})
	var retained bool
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if e.active == active {
			previous := active.release
			active.release = func() {
				<-beaconDone
				if previous != nil {
					previous()
				}
			}
			retained = true
		}
	})
	if !retained {
		return nil
	}
	go e.runNearbyAttempt(attemptCtx, active, driver, role, timeout, beaconDone)
	return nil
}

// runNearbyAttempt executes the Wi-Fi Aware pairing beacon and transitions the
// active attempt into the direct SAS pairing stream once a peer links.
func (e *Engine) runNearbyAttempt(
	attemptCtx context.Context,
	active *attempt,
	driver wifiaware.Driver,
	role wifiaware.PairingRole,
	timeout time.Duration,
	beaconDone chan struct{},
) {
	// Run the bounded pairing beacon until a nearby peer links or ctx ends.
	pl, err := wifiaware.RunPairingBeacon(attemptCtx, e.le, wifiaware.PairingBeaconConfig{
		Driver:  driver,
		PrivKey: e.key,
		Role:    role,
		Timeout: timeout,
	})
	close(beaconDone)
	if err != nil {
		if attemptCtx.Err() != nil {
			return
		}
		status := StatusFailed
		if errors.Is(err, context.DeadlineExceeded) {
			status = StatusConnectionTimeout
		}
		e.fail(active, status, err)
		e.releaseResources(active)
		return
	}

	// Retain the PairingLink lifetime on this attempt and publish the peer.
	if !e.retain(active, pl.Release) {
		return
	}
	e.update(active, func(a *attempt) {
		a.snapshot.Status = StatusPeerConnected
		a.snapshot.RemotePeerID = pl.RemotePeerID
	})

	// Run the direct SAS and enrollment exchange, releasing resources on failure.
	e.runDirect(attemptCtx, active, pl.Link)
	if e.attemptStatus(active) != StatusBothConfirmed {
		e.releaseResources(active)
	}
}
