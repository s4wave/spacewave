package identity

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// LookupOrDeriveEntityKeypair tries to resolve peer.Peer from entity keypairs.
//
// - Find all available local private keys which match the entity keypairs.
// - Allow the user to interactively derive keypairs with no local private keys.
func LookupOrDeriveEntityKeypair(
	ctx context.Context,
	b bus.Bus,
	kps []*EntityKeypair,
) ([]peer.Peer, error) {
	// Check if any private keys for the entity keypairs are already loaded.
	var lpeers []peer.Peer
	for _, selEkp := range kps {
		// Derive the keypair.
		selKp := selEkp.GetKeypair()
		peerID, err := selKp.ParsePeerID()
		if err == nil && len(peerID) == 0 {
			err = peer.ErrEmptyPeerID
		}
		if err != nil {
			return nil, errors.Wrap(err, "parse keypair peer id")
		}

		// Check if the private key (peer) is loaded already.
		vals, _, valsRef, err := bus.ExecCollectValues[peer.GetPeerValue](ctx, b, peer.NewGetPeer(peerID), false, nil)
		if err != nil {
			return nil, errors.Wrapf(err, "lookup peer %s", selKp.GetPeerId())
		}
		var lookupErr error
		for _, v := range vals {
			_, err := v.GetPrivKey(ctx)
			if err != nil {
				if err != peer.ErrNoPrivKey {
					lookupErr = err
					break
				}
			} else {
				lpeers = append(lpeers, v)
				break
			}
		}
		valsRef.Release()
		if lookupErr != nil {
			return nil, lookupErr
		}
	}

	// If no matching private keys are loaded already, try to derive at least
	// one.
	if len(lpeers) == 0 {
		kpv, _, kpvRef, err := ExDeriveEntityKeypair(ctx, b, kps, false)
		if err != nil {
			return nil, err
		}
		lpeers = append(lpeers, kpv...)
		// the Peer objects will still be valid
		kpvRef.Release()
	}

	return lpeers, nil
}

// LookupOrDeriveKeypair tries to resolve peer.Peer from keypairs w/o entity
// info.
func LookupOrDeriveKeypair(
	ctx context.Context,
	b bus.Bus,
	kps []*Keypair,
) ([]peer.Peer, error) {
	ekps := make([]*EntityKeypair, len(kps))
	for i, kp := range kps {
		ekps[i] = &EntityKeypair{Keypair: kp}
	}
	return LookupOrDeriveEntityKeypair(ctx, b, ekps)
}
