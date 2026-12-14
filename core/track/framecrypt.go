package track

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"strconv"

	"github.com/pkg/errors"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// ErrNoFrameKeys reports an encrypted frame reaching a viewer that holds no
// Space key provider.
var ErrNoFrameKeys = errors.New("track frame is encrypted but no space key provider is attached")

// ErrUnencryptedFrame reports a plaintext frame reaching a viewer that requires
// Space-epoch encryption.
var ErrUnencryptedFrame = errors.New("track frame is not encrypted")

// frameCryptSalt binds derived track frame keys to the Spacewave frame-encryption domain.
var frameCryptSalt = []byte("spacewave/track/frame/v1")

// KeyProvider supplies shared Space-epoch symmetric keys for encrypting and
// decrypting track frame payloads.
type KeyProvider interface {
	// CurrentKey returns the active Space key epoch (> 0) and its raw symmetric key.
	CurrentKey(ctx context.Context) (epoch uint64, key []byte, err error)
	// KeyForEpoch returns the raw symmetric key for the specified Space key epoch.
	KeyForEpoch(ctx context.Context, epoch uint64) ([]byte, error)
}

// FrameCipher seals and opens track frame payloads under one Space key epoch
// using ChaCha20-Poly1305 AEAD.
type FrameCipher struct {
	// spaceID binds every frame's AAD to its owning Space.
	spaceID string
	// keyEpoch is the Space key epoch this cipher serves.
	keyEpoch uint64
	// aead is the derived ChaCha20-Poly1305 AEAD instance.
	aead cipher.AEAD
}

// NewFrameCipher derives a ChaCha20-Poly1305 cipher for (spaceID, keyEpoch)
// from epochKey via HKDF-SHA256.
func NewFrameCipher(spaceID string, keyEpoch uint64, epochKey []byte) (*FrameCipher, error) {
	// Reject empty inputs that would weaken domain separation or key entropy.
	if spaceID == "" {
		return nil, errors.New("frame cipher requires a non-empty space ID")
	}
	if keyEpoch == 0 {
		return nil, errors.New("frame cipher requires key_epoch > 0")
	}
	if len(epochKey) == 0 {
		return nil, errors.New("frame cipher requires a non-empty epoch key")
	}

	// Derive a 32-byte ChaCha20-Poly1305 key bound to (spaceID, keyEpoch).
	info := []byte(spaceID + ":" + strconv.FormatUint(keyEpoch, 10))
	reader := hkdf.New(sha256.New, epochKey, frameCryptSalt, info)
	var derived [chacha20poly1305.KeySize]byte
	if _, err := io.ReadFull(reader, derived[:]); err != nil {
		return nil, errors.Wrap(err, "derive frame key")
	}
	aead, err := chacha20poly1305.New(derived[:])
	if err != nil {
		return nil, err
	}
	return &FrameCipher{spaceID: spaceID, keyEpoch: keyEpoch, aead: aead}, nil
}

// Seal encrypts plaintext once for (senderSalt, frameIndex) with AAD bound to
// (spaceID, keyEpoch, senderSalt, frameIndex).
func (c *FrameCipher) Seal(senderSalt uint32, frameIndex uint64, plaintext []byte) []byte {
	// Build the unique 96-bit nonce and domain-separated AAD.
	var nonce [chacha20poly1305.NonceSize]byte
	binary.BigEndian.PutUint32(nonce[0:4], senderSalt)
	binary.BigEndian.PutUint64(nonce[4:12], frameIndex)
	aad := frameCryptAAD(c.spaceID, c.keyEpoch, senderSalt, frameIndex)

	// Encrypt and authenticate the frame payload into a fresh slice.
	out := make([]byte, 0, len(plaintext)+c.aead.Overhead())
	return c.aead.Seal(out, nonce[:], plaintext, aad)
}

// Open verifies and decrypts ciphertext for (senderSalt, frameIndex).
func (c *FrameCipher) Open(senderSalt uint32, frameIndex uint64, ciphertext []byte) ([]byte, error) {
	// Rebuild the exact nonce and AAD used when sealing.
	var nonce [chacha20poly1305.NonceSize]byte
	binary.BigEndian.PutUint32(nonce[0:4], senderSalt)
	binary.BigEndian.PutUint64(nonce[4:12], frameIndex)
	aad := frameCryptAAD(c.spaceID, c.keyEpoch, senderSalt, frameIndex)

	// Decrypt and authenticate the payload, failing closed on any mismatch.
	plaintext, err := c.aead.Open(nil, nonce[:], ciphertext, aad)
	if err != nil {
		return nil, errors.Wrap(err, "decrypt track frame")
	}
	return plaintext, nil
}

// frameCryptAAD encodes spaceID || keyEpoch || senderSalt || frameIndex.
func frameCryptAAD(spaceID string, keyEpoch uint64, senderSalt uint32, frameIndex uint64) []byte {
	// Pack the Space ID and fixed-width epoch/nonce metadata into one buffer.
	aad := make([]byte, len(spaceID)+20)
	copy(aad, spaceID)
	off := len(spaceID)
	binary.BigEndian.PutUint64(aad[off:off+8], keyEpoch)
	binary.BigEndian.PutUint32(aad[off+8:off+12], senderSalt)
	binary.BigEndian.PutUint64(aad[off+12:off+20], frameIndex)
	return aad
}

// NewEncryptingSource wraps source so each frame payload is encrypted once
// under the Space's current key epoch before Track fans it out to viewers or
// blind relays.
func NewEncryptingSource(source Source, spaceID string, keys KeyProvider) Source {
	// Generate a random 32-bit salt so source restarts never reuse nonces.
	var saltBuf [4]byte
	_, _ = rand.Read(saltBuf[:])
	salt := binary.BigEndian.Uint32(saltBuf[:])
	return &encryptingSource{
		Source:     source,
		spaceID:    spaceID,
		keys:       keys,
		senderSalt: salt,
	}
}

// encryptingSource seals each produced frame once before fan-out.
type encryptingSource struct {
	// Source supplies unencrypted frames, keyframe requests, and Close.
	Source
	// spaceID binds frame AAD to the Space.
	spaceID string
	// keys provides the active Space key epoch.
	keys KeyProvider
	// senderSalt is this source instance's random 32-bit nonce prefix.
	senderSalt uint32

	// cipher caches the derived AEAD for the current epoch.
	cipher *FrameCipher
	// frameIndex increments monotonically per frame within an epoch.
	frameIndex uint64
}

// SetActive forwards viewer demand to the wrapped source when supported.
func (s *encryptingSource) SetActive(active bool) {
	if demand, ok := s.Source.(DemandAwareSource); ok {
		demand.SetActive(active)
	}
}

// ReadFrame reads one frame from the wrapped source, encrypts its payload once,
// and stamps key_epoch, sender_salt, and frame_index.
func (s *encryptingSource) ReadFrame(ctx context.Context) (*GroupHeader, *Frame, error) {
	// Read the next plaintext frame from the underlying source.
	header, frame, err := s.Source.ReadFrame(ctx)
	if err != nil || frame == nil {
		return header, frame, err
	}

	// Refresh the active Space key epoch on keyframes (or before first frame).
	if s.cipher == nil || frame.GetKeyframe() {
		epoch, key, err := s.keys.CurrentKey(ctx)
		if err != nil {
			return nil, nil, err
		}
		if s.cipher == nil || s.cipher.keyEpoch != epoch {
			c, err := NewFrameCipher(s.spaceID, epoch, key)
			if err != nil {
				return nil, nil, err
			}
			s.cipher = c
		}
	}

	// Seal the frame payload once into an immutable Frame copy, keeping
	// frameIndex strictly increasing and aligned with upstream pacer sequences.
	if fi := frame.GetFrameIndex(); fi > s.frameIndex {
		s.frameIndex = fi
	} else {
		s.frameIndex++
	}
	sealed := s.cipher.Seal(s.senderSalt, s.frameIndex, frame.GetData())
	outFrame := &Frame{
		CapturedAt:   frame.GetCapturedAt(),
		Keyframe:     frame.GetKeyframe(),
		Data:         sealed,
		FrameIndex:   s.frameIndex,
		CapturedAtUs: frame.GetCapturedAtUs(),
		EncodedAtUs:  frame.GetEncodedAtUs(),
	}

	// Stamp key_epoch and sender_salt onto a fresh GroupHeader on keyframes.
	var outHeader *GroupHeader
	if header != nil {
		outHeader = &GroupHeader{
			SubscriptionId: header.GetSubscriptionId(),
			GroupSequence:  header.GetGroupSequence(),
			Format:         header.GetFormat(),
			KeyEpoch:       s.cipher.keyEpoch,
			SenderSalt:     s.senderSalt,
		}
	}
	return outHeader, outFrame, nil
}

// Decryptor decrypts incoming track packets in delivery order, caching derived
// epoch ciphers and passing unencrypted (key_epoch == 0) packets through.
type Decryptor struct {
	// spaceID binds frame AAD to the Space.
	spaceID string
	// keys resolves Space epoch keys on demand. Nil rejects encrypted frames.
	keys KeyProvider
	// requireEncrypted rejects frames of groups with key_epoch == 0.
	requireEncrypted bool

	// ciphers caches derived FrameCiphers by key epoch.
	ciphers map[uint64]*FrameCipher
	// activeEpoch is the key_epoch of the current group (0 if unencrypted).
	activeEpoch uint64
	// activeSalt is the sender_salt of the current group.
	activeSalt uint32
}

// NewDecryptor constructs a packet decryptor for spaceID. A nil keys passes
// unencrypted frames through and rejects encrypted ones with ErrNoFrameKeys.
func NewDecryptor(spaceID string, keys KeyProvider) *Decryptor {
	return &Decryptor{
		spaceID: spaceID,
		keys:    keys,
		ciphers: make(map[uint64]*FrameCipher),
	}
}

// RequireEncrypted makes the decryptor reject unencrypted groups with
// ErrUnencryptedFrame, so a relay cannot substitute plaintext frames. It
// returns d.
func (d *Decryptor) RequireEncrypted() *Decryptor {
	d.requireEncrypted = true
	return d
}

// DecryptPacket unwraps pkt's encrypted frame payload when its group uses a
// non-zero key_epoch, returning a new Packet with plaintext frame bytes.
func (d *Decryptor) DecryptPacket(ctx context.Context, pkt *Packet) (*Packet, error) {
	// Update active group encryption metadata on keyframes.
	if pkt.Header != nil {
		d.activeEpoch = pkt.Header.GetKeyEpoch()
		d.activeSalt = pkt.Header.GetSenderSalt()
	}

	// Pass unencrypted legacy/transport-only packets through unless required.
	if d.activeEpoch == 0 {
		if d.requireEncrypted {
			return nil, ErrUnencryptedFrame
		}
		return pkt, nil
	}
	if d.keys == nil {
		return nil, ErrNoFrameKeys
	}

	// Look up or derive the cipher for the active key epoch.
	c, ok := d.ciphers[d.activeEpoch]
	if !ok {
		key, err := d.keys.KeyForEpoch(ctx, d.activeEpoch)
		if err != nil {
			return nil, err
		}
		c, err = NewFrameCipher(d.spaceID, d.activeEpoch, key)
		if err != nil {
			return nil, err
		}
		d.ciphers[d.activeEpoch] = c
	}

	// Authenticate and decrypt the frame payload into a fresh Frame copy.
	plain, err := c.Open(d.activeSalt, pkt.Frame.GetFrameIndex(), pkt.Frame.GetData())
	if err != nil {
		return nil, err
	}
	return &Packet{
		Header: pkt.Header,
		Frame: &Frame{
			CapturedAt:   pkt.Frame.GetCapturedAt(),
			Keyframe:     pkt.Frame.GetKeyframe(),
			Data:         plain,
			FrameIndex:   pkt.Frame.GetFrameIndex(),
			CapturedAtUs: pkt.Frame.GetCapturedAtUs(),
			EncodedAtUs:  pkt.Frame.GetEncodedAtUs(),
		},
	}, nil
}

// _ is a type assertion.
var (
	_ Source            = (*encryptingSource)(nil)
	_ DemandAwareSource = (*encryptingSource)(nil)
)
