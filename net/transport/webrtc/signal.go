package webrtc

import (
	jsoniter "github.com/aperturerobotics/json-iterator-lite"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// SignalingCryptContext is the encryption context to use for the signaling messages.
var SignalingCryptContext = "github.com/s4wave/spacewave/net 2024-01-15 17:58:55 webrtc signaling"

// EncodeWebRtcSignal marshals and encrypts the WebRtcSignal message to a legacy Ed25519 peer.
func EncodeWebRtcSignal(s *WebRtcSignal, dstPeer crypto.PubKey) ([]byte, error) {
	// Marshal the signal before encrypting its serialized bytes.
	msgSrc, err := s.MarshalVT()
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(msgSrc)

	// Encrypt the serialized signal for the destination peer.
	return peer.EncryptToPubKey(dstPeer, SignalingCryptContext, msgSrc)
}

// EncodeWebRtcSignalWithKem marshals and seals the WebRtcSignal message with
// hybrid PQ KEM encapsulation (X-Wing) to dstKem.
func EncodeWebRtcSignalWithKem(s *WebRtcSignal, dstKem crypto.KemPubKey) ([]byte, error) {
	// Marshal the signal before sealing its serialized bytes.
	msgSrc, err := s.MarshalVT()
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(msgSrc)

	// Seal the serialized signal with hybrid PQ KEM encapsulation.
	return peer.SealToKey(dstKem, SignalingCryptContext, msgSrc)
}

// DecodeWebRtcSignal decrypts and unmarshals a legacy WebRtcSignal message.
func DecodeWebRtcSignal(msg []byte, privKey crypto.PrivKey) (*WebRtcSignal, error) {
	return DecodeWebRtcSignalWithKem(msg, privKey, nil)
}

// DecodeWebRtcSignalWithKem decrypts and unmarshals a WebRtcSignal message,
// using kemPriv for X-Wing KEM-sealed signals and privKey for legacy signals.
func DecodeWebRtcSignalWithKem(msg []byte, privKey crypto.PrivKey, kemPriv crypto.KemPrivKey) (*WebRtcSignal, error) {
	// Unwrap the KEM private key from a wrapped PQ identity when not supplied.
	if kemPriv == nil {
		if bpk, ok := privKey.(peer.BundlePrivKey); ok {
			kemPriv = bpk.GetKemPrivKey()
		}
	}

	// Decrypt the signal by dispatching on its self-describing KEM header.
	var (
		msgDec []byte
		err    error
	)
	if peer.IsSealedKem(msg) {
		msgDec, err = peer.OpenWithKey(kemPriv, SignalingCryptContext, msg)
	} else {
		msgDec, err = peer.DecryptWithPrivKey(privKey, SignalingCryptContext, msg)
	}
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(msgDec)

	// Unmarshal the decrypted signal.
	out := &WebRtcSignal{}
	if err := out.UnmarshalVT(msgDec); err != nil {
		return nil, err
	}
	return out, nil
}

// Validate validates the WebRtcSignal message.
func (m *WebRtcSignal) Validate() error {
	// Validate the concrete signal body variant.
	switch b := m.GetBody().(type) {
	case *WebRtcSignal_RequestOffer:
	case *WebRtcSignal_Sdp:
		if err := b.Sdp.Validate(); err != nil {
			return err
		}
	case *WebRtcSignal_Ice:
		if err := b.Ice.Validate(); err != nil {
			return err
		}
	default:
		return errors.New("unknown webrtc signal message type")
	}

	return nil
}

// NewWebRtcSdp constructs a new WebRtcSdp from a SessionDescription.
func NewWebRtcSdp(txSeqno uint64, desc *webrtc.SessionDescription) *WebRtcSdp {
	return &WebRtcSdp{
		TxSeqno: txSeqno,
		SdpType: desc.Type.String(),
		Sdp:     desc.SDP,
	}
}

// Validate validates the WebRtcSdp message.
func (s *WebRtcSdp) Validate() error {
	// Require a non-empty and recognized SDP type.
	if s.GetSdpType() == "" {
		return errors.New("sdp_type: cannot be empty")
	}
	if s.ParseSDPType() == webrtc.SDPTypeUnknown {
		return errors.Errorf("sdp_type: unknown sdp type: %v", s.GetSdpType())
	}

	// Parse the SDP payload to validate its structure.
	if _, err := s.ParseSDP(); err != nil {
		return err
	}
	return nil
}

// ParseSDPType parses the SDP type field.
func (s *WebRtcSdp) ParseSDPType() webrtc.SDPType {
	return webrtc.NewSDPType(s.GetSdpType())
}

// ToSessionDescription converts the sdp into a webrtc session description object.
//
// Returns nil if the message is empty.
func (s *WebRtcSdp) ToSessionDescription() *webrtc.SessionDescription {
	if s.GetSdpType() == "" {
		return nil
	}
	return &webrtc.SessionDescription{
		Type: s.ParseSDPType(),
		SDP:  s.GetSdp(),
	}
}

// ParseSDP parses the SDP from the type and sdp fields.
//
// Returns nil, nil if the message is empty.
func (s *WebRtcSdp) ParseSDP() (*sdp.SessionDescription, error) {
	desc := s.ToSessionDescription()
	if desc == nil {
		return nil, nil
	}
	return desc.Unmarshal()
}

// replacesRemotePeerConnection reports whether offer comes from a different
// remote PeerConnection than the applied remote description current. A
// PeerConnection keeps its SDP origin session id across renegotiations, so a
// changed id means the remote peer started over, for example after a restart.
// An unparsable description reports false and is left to negotiation.
func replacesRemotePeerConnection(current *webrtc.SessionDescription, offer *WebRtcSdp) bool {
	// Report no replacement while no description is applied.
	if current == nil {
		return false
	}

	// Parse the applied description from a copy: Unmarshal stores its result in
	// the description it is called on, and the PeerConnection owns the applied
	// one.
	appliedCopy := webrtc.SessionDescription{Type: current.Type, SDP: current.SDP}
	prev, err := appliedCopy.Unmarshal()
	if err != nil {
		return false
	}

	// Parse the new offer and compare the origin session ids.
	next, err := offer.ParseSDP()
	if err != nil || next == nil {
		return false
	}
	return prev.Origin.SessionID != next.Origin.SessionID
}

// Validate validates the WebRtcIce message.
func (s *WebRtcIce) Validate() error {
	if _, err := s.ParseICECandidateInit(); err != nil {
		return err
	}
	return nil
}

// NewWebRtcIce constructs a new WebRtcIce from a ICECandidateInit.
func NewWebRtcIce(candidate *webrtc.ICECandidateInit) (*WebRtcIce, error) {
	// Marshal the ICE candidate before storing its JSON representation.
	data, err := marshalICECandidateInit(candidate)
	if err != nil {
		return nil, err
	}

	// Return the encoded ICE candidate message.
	return &WebRtcIce{Candidate: string(data)}, nil
}

// ParseICECandidateInit parses the ICECandidate from the JSON encoded body.
func (s *WebRtcIce) ParseICECandidateInit() (*webrtc.ICECandidateInit, error) {
	msg, err := unmarshalICECandidateInit([]byte(s.GetCandidate()))
	if err != nil {
		return nil, errors.Wrap(err, "invalid ice candidate json")
	}
	return msg, nil
}

func marshalICECandidateInit(candidate *webrtc.ICECandidateInit) ([]byte, error) {
	// Prepare the ICE candidate JSON stream and encode an absent candidate.
	s := jsoniter.NewStream(nil, 128, 0)
	if candidate == nil {
		s.WriteNil()
		return s.Buffer(), nil
	}

	// Encode the ICE candidate string and media identifier.
	s.WriteObjectStart()
	s.WriteObjectField("candidate")
	s.WriteString(candidate.Candidate)
	s.WriteMore()
	s.WriteObjectField("sdpMid")
	if candidate.SDPMid == nil {
		s.WriteNil()
	} else {
		s.WriteString(*candidate.SDPMid)
	}

	// Encode the ICE candidate media line index.
	s.WriteMore()
	s.WriteObjectField("sdpMLineIndex")
	if candidate.SDPMLineIndex == nil {
		s.WriteNil()
	} else {
		s.WriteUint32(uint32(*candidate.SDPMLineIndex))
	}

	// Encode the ICE candidate username fragment and finish the JSON object.
	s.WriteMore()
	s.WriteObjectField("usernameFragment")
	if candidate.UsernameFragment == nil {
		s.WriteNil()
	} else {
		s.WriteString(*candidate.UsernameFragment)
	}
	s.WriteObjectEnd()
	if s.Error != nil {
		return nil, s.Error
	}
	return s.Buffer(), nil
}

func unmarshalICECandidateInit(data []byte) (*webrtc.ICECandidateInit, error) {
	// Decode the ICE candidate JSON fields and return parsing failures.
	it := jsoniter.ParseBytes(data)
	msg := &webrtc.ICECandidateInit{}
	for key := it.ReadObject(); key != ""; key = it.ReadObject() {
		switch key {
		case "candidate":
			msg.Candidate = it.ReadString()
		case "sdpMid":
			if it.ReadNil() {
				msg.SDPMid = nil
				continue
			}
			v := it.ReadString()
			msg.SDPMid = &v
		case "sdpMLineIndex":
			if it.ReadNil() {
				msg.SDPMLineIndex = nil
				continue
			}
			v := it.ReadUint16()
			msg.SDPMLineIndex = &v
		case "usernameFragment":
			if it.ReadNil() {
				msg.UsernameFragment = nil
				continue
			}
			v := it.ReadString()
			msg.UsernameFragment = &v
		default:
			it.Skip()
		}
	}
	if err := it.Error; err != nil {
		return nil, err
	}
	return msg, nil
}
