package envelope

import (
	"io"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// BuildEnvelopeWithBundles creates a sealed Envelope whose grant shares are
// wrapped with hybrid post-quantum KEM encapsulation (X-Wing) to each
// verified PeerKeyBundle's KEM public key.
func BuildEnvelopeWithBundles(
	rnd io.Reader,
	context string,
	payload []byte,
	bundles []*peer.PeerKeyBundle,
	config *EnvelopeConfig,
) (*Envelope, error) {
	// Verify every recipient bundle and extract its KEM encapsulation key.
	kemKeys := make([]crypto.KemPubKey, len(bundles))
	envKeypairs := make([]*EnvelopeKeypair, len(bundles))
	for i, bundle := range bundles {
		_, kemPub, err := bundle.Verify()
		if err != nil {
			return nil, errors.Wrapf(err, "bundle[%d]: verify", i)
		}
		if kemPub == nil {
			return nil, errors.Errorf("bundle[%d]: missing kem key", i)
		}
		kemKeys[i] = kemPub
		envKeypairs[i] = &EnvelopeKeypair{KeyBundle: bundle.CloneVT()}
	}

	// Seal each grant to the KEM keys of its recipients.
	return sealEnvelope(rnd, context, payload, envKeypairs, config, func(idx uint32, encCtx string, data []byte) ([]byte, error) {
		return peer.SealToKey(kemKeys[idx], encCtx, data)
	})
}
