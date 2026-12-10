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
