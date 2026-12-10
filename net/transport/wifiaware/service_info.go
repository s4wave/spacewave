package wifiaware

import (
	"encoding/binary"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// serviceInfoVersion is the wire format version for NAN service info.
	serviceInfoVersion byte = 1
	// serviceInfoKindRendezvous marks a rotating-HMAC rendezvous beacon.
	serviceInfoKindRendezvous byte = 1
	// serviceInfoKindPairing marks an explicit user-gated pairing beacon.
	serviceInfoKindPairing byte = 2
)

// PairingRole identifies whether a nearby pairing participant offers an
// account or joins an offered account.
type PairingRole byte

const (
	// PairingRoleOffer indicates this device is offering its account.
	PairingRoleOffer PairingRole = 1
	// PairingRoleJoin indicates this device is joining an offered account.
	PairingRoleJoin PairingRole = 2
)

// PairingAdvertisement is the wire payload of an explicit user-gated nearby
// pairing beacon.
type PairingAdvertisement struct {
	// Role is whether the advertising device is offering or joining.
	Role PairingRole
	// Port is the UDP port of the advertiser's temporary pairing transport.
	Port uint16
	// PeerID is the advertiser's peer identity.
	PeerID peer.ID
}

// EncodeRendezvousPayload encodes the authenticated UDP port and peer ID that
// get sealed inside a token-bound rendezvous hint.
func EncodeRendezvousPayload(port uint16, id peer.ID) []byte {
	// Pack the 2-byte big-endian port ahead of the raw peer ID bytes.
	raw := []byte(id)
	out := make([]byte, 2+len(raw))
	binary.BigEndian.PutUint16(out[:2], port)
	copy(out[2:], raw)
	return out
}

// DecodeRendezvousPayload decodes the authenticated UDP port and peer ID from
// an opened rendezvous hint.
func DecodeRendezvousPayload(payload []byte) (uint16, peer.ID, error) {
	// Parse and validate the authenticated UDP port.
	if len(payload) < 3 {
		return 0, "", errors.New("rendezvous payload too short")
	}
	port := binary.BigEndian.Uint16(payload[:2])
	if port == 0 {
		return 0, "", errors.New("rendezvous payload missing port")
	}

	// Parse and validate the remote peer identity.
	id := peer.ID(payload[2:])
	if err := id.Validate(); err != nil {
		return 0, "", errors.Wrap(err, "validate peer id in rendezvous payload")
	}
	return port, id, nil
}

// EncodeRendezvousServiceInfo encodes one rotating-HMAC rendezvous beacon into
// a NAN service-specific info slice: [version, kind, token(8), hint...].
func EncodeRendezvousServiceInfo(b rendezvous.Beacon) ([]byte, error) {
	// Check that the encoded beacon fits inside the NAN service info limit.
	total := 2 + rendezvous.TokenSize + len(b.Hint)
	if total > MaxServiceInfoSize {
		return nil, errors.Errorf("rendezvous service info size %d exceeds %d", total, MaxServiceInfoSize)
	}

	// Serialize version, kind, rotating token, and sealed hint.
	out := make([]byte, total)
	out[0] = serviceInfoVersion
	out[1] = serviceInfoKindRendezvous
	copy(out[2:2+rendezvous.TokenSize], b.Token[:])
	copy(out[2+rendezvous.TokenSize:], b.Hint)
	return out, nil
}

// DecodeRendezvousServiceInfo parses a NAN rendezvous service info slice into
// its rotating token and sealed hint without allocating.
func DecodeRendezvousServiceInfo(data []byte) (rendezvous.Token, []byte, error) {
	// Validate the framing header and minimum payload length.
	var token rendezvous.Token
	if len(data) <= 2+rendezvous.TokenSize {
		return token, nil, errors.New("rendezvous service info too short")
	}
	if data[0] != serviceInfoVersion || data[1] != serviceInfoKindRendezvous {
		return token, nil, errors.New("unexpected rendezvous service info header")
	}

	// Copy the rotating token onto the stack and slice the sealed hint.
	copy(token[:], data[2:2+rendezvous.TokenSize])
	return token, data[2+rendezvous.TokenSize:], nil
}

// EncodePairingServiceInfo encodes an explicit nearby pairing beacon into a
// NAN service-specific info slice: [version, kind, role, port(2), peerID...].
func EncodePairingServiceInfo(adv PairingAdvertisement) ([]byte, error) {
	// Validate the advertisement fields before encoding.
	if adv.Role != PairingRoleOffer && adv.Role != PairingRoleJoin {
		return nil, errors.New("invalid pairing role")
	}
	if adv.Port == 0 {
		return nil, errors.New("pairing advertisement requires a non-zero port")
	}
	if err := adv.PeerID.Validate(); err != nil {
		return nil, errors.Wrap(err, "validate pairing peer id")
	}

	// Check that the encoded pairing beacon fits within the NAN limit.
	raw := []byte(adv.PeerID)
	total := 5 + len(raw)
	if total > MaxServiceInfoSize {
		return nil, errors.Errorf("pairing service info size %d exceeds %d", total, MaxServiceInfoSize)
	}

	// Serialize header, pairing role, UDP port, and raw peer ID bytes.
	out := make([]byte, total)
	out[0] = serviceInfoVersion
	out[1] = serviceInfoKindPairing
	out[2] = byte(adv.Role)
	binary.BigEndian.PutUint16(out[3:5], adv.Port)
	copy(out[5:], raw)
	return out, nil
}

// DecodePairingServiceInfo parses a NAN nearby pairing beacon payload.
func DecodePairingServiceInfo(data []byte) (PairingAdvertisement, error) {
	// Validate header length and framing.
	if len(data) < 6 {
		return PairingAdvertisement{}, errors.New("pairing service info too short")
	}
	if data[0] != serviceInfoVersion || data[1] != serviceInfoKindPairing {
		return PairingAdvertisement{}, errors.New("unexpected pairing service info header")
	}

	// Extract and validate role, port, and peer ID.
	role := PairingRole(data[2])
	if role != PairingRoleOffer && role != PairingRoleJoin {
		return PairingAdvertisement{}, errors.New("invalid pairing role")
	}
	port := binary.BigEndian.Uint16(data[3:5])
	if port == 0 {
		return PairingAdvertisement{}, errors.New("pairing service info missing port")
	}
	id := peer.ID(data[5:])
	if err := id.Validate(); err != nil {
		return PairingAdvertisement{}, errors.Wrap(err, "validate peer id in pairing service info")
	}
	return PairingAdvertisement{
		Role:   role,
		Port:   port,
		PeerID: id,
	}, nil
}
