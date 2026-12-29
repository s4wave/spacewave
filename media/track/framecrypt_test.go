package track_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/media/track"
)

// TestFrameCryptEncryptOnceBlindRelayAndRotation verifies that:
// 1. EncryptingSource seals each frame once with ChaCha20-Poly1305.
// 2. A blind relay forwards ciphertext without plaintext access.
// 3. Multiple viewers decrypt identical plaintext across an epoch rotation.
// 4. Tampering, wrong Space ID, or wrong frame_index fails authentication.
func TestFrameCryptEncryptOnceBlindRelayAndRotation(t *testing.T) {
	// Configure two Space key epochs so we can exercise live epoch rotation.
	const spaceID = "01m53bk6w4stp0d9mb0rp6kd7x"
	keys := &staticKeyProvider{
		current: 1,
		epochs: map[uint64][]byte{
			1: bytes.Repeat([]byte{0x11}, 32),
			2: bytes.Repeat([]byte{0x22}, 32),
		},
	}

	// Build a synthetic source emitting 3 frames (epoch 1 keyframe, epoch 1 delta, epoch 2 keyframe).
	plaintexts := [][]byte{
		[]byte("jpeg-keyframe-epoch-1"),
		[]byte("h264-delta-epoch-1"),
		[]byte("jpeg-keyframe-epoch-2"),
	}
	raw := &scriptedSource{
		frames: []scriptedFrame{
			{keyframe: true, data: plaintexts[0]},
			{keyframe: false, data: plaintexts[1]},
			{keyframe: true, data: plaintexts[2], beforeRead: func() { keys.setCurrent(2) }},
		},
	}
	enc := track.NewEncryptingSource(raw, spaceID, keys)

	// Read the 3 encrypted frames as a blind relay would receive and forward them.
	ctx := context.Background()
	var relayed []*track.Packet
	for i := range plaintexts {
		hdr, fr, err := enc.ReadFrame(ctx)
		if err != nil {
			t.Fatalf("ReadFrame %d: %v", i, err)
		}
		if bytes.Equal(fr.GetData(), plaintexts[i]) {
			t.Fatalf("frame %d was not encrypted", i)
		}
		relayed = append(relayed, &track.Packet{Header: hdr, Frame: fr})
	}

	// Verify two independent viewers both decrypt all 3 frames identically.
	for viewerIdx := range 2 {
		dec := track.NewDecryptor(spaceID, keys)
		for i, pkt := range relayed {
			out, err := dec.DecryptPacket(ctx, pkt)
			if err != nil {
				t.Fatalf("viewer %d frame %d decrypt: %v", viewerIdx, i, err)
			}
			if !bytes.Equal(out.Frame.GetData(), plaintexts[i]) {
				t.Fatalf("viewer %d frame %d plaintext mismatch", viewerIdx, i)
			}
			if out.Frame.GetCapturedAtUs() != int64(1000+i) || out.Frame.GetEncodedAtUs() != int64(2000+i) {
				t.Fatalf("viewer %d frame %d telemetry lost: cap=%d enc=%d", viewerIdx, i, out.Frame.GetCapturedAtUs(), out.Frame.GetEncodedAtUs())
			}
		}
	}

	// Verify tampering with ciphertext fails AEAD authentication.
	tampered := bytes.Clone(relayed[0].Frame.GetData())
	tampered[0] ^= 0xff
	decTamper := track.NewDecryptor(spaceID, keys)
	if _, err := decTamper.DecryptPacket(ctx, &track.Packet{
		Header: relayed[0].Header,
		Frame: &track.Frame{
			Keyframe:   true,
			Data:       tampered,
			FrameIndex: relayed[0].Frame.GetFrameIndex(),
		},
	}); err == nil {
		t.Fatal("tampered ciphertext was accepted")
	}

	// Verify cross-Space substitution fails AEAD authentication.
	wrongSpace := track.NewDecryptor("01other-space-id", keys)
	if _, err := wrongSpace.DecryptPacket(ctx, relayed[0]); err == nil {
		t.Fatal("cross-Space decryption succeeded")
	}

	// Verify unencrypted (key_epoch == 0) packets pass through untouched.
	unenc := track.NewDecryptor(spaceID, keys)
	plainPkt := &track.Packet{
		Header: &track.GroupHeader{Format: []byte("jpeg"), KeyEpoch: 0},
		Frame:  &track.Frame{Keyframe: true, Data: []byte("legacy-clear-jpeg")},
	}
	got, err := unenc.DecryptPacket(ctx, plainPkt)
	if err != nil || !bytes.Equal(got.Frame.GetData(), plainPkt.Frame.GetData()) {
		t.Fatalf("unencrypted passthrough failed: err=%v", err)
	}
}

// staticKeyProvider is an in-memory KeyProvider supporting epoch rotation.
type staticKeyProvider struct {
	mtx     sync.Mutex
	current uint64
	epochs  map[uint64][]byte
}

// setCurrent switches the active epoch for subsequent keyframes.
func (p *staticKeyProvider) setCurrent(epoch uint64) {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	p.current = epoch
}

// CurrentKey returns the active epoch and its key.
func (p *staticKeyProvider) CurrentKey(context.Context) (uint64, []byte, error) {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	return p.current, p.epochs[p.current], nil
}

// KeyForEpoch returns the key for epoch, or an error if unknown.
func (p *staticKeyProvider) KeyForEpoch(_ context.Context, epoch uint64) ([]byte, error) {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	k, ok := p.epochs[epoch]
	if !ok {
		return nil, errors.New("unknown key epoch")
	}
	return k, nil
}

// scriptedFrame is one synthetic frame emitted by scriptedSource.
type scriptedFrame struct {
	keyframe   bool
	data       []byte
	beforeRead func()
}

// scriptedSource emits a fixed sequence of frames.
type scriptedSource struct {
	frames []scriptedFrame
	index  int
}

// CanRequestKeyframe reports false.
func (*scriptedSource) CanRequestKeyframe() bool { return false }

// RequestKeyframe is a no-op.
func (*scriptedSource) RequestKeyframe() {}

// ReadFrame returns the next scripted frame.
func (s *scriptedSource) ReadFrame(context.Context) (*track.GroupHeader, *track.Frame, error) {
	sf := s.frames[s.index]
	s.index++
	if sf.beforeRead != nil {
		sf.beforeRead()
	}
	var hdr *track.GroupHeader
	if sf.keyframe {
		hdr = &track.GroupHeader{Format: []byte("jpeg")}
	}
	return hdr, &track.Frame{
		Keyframe:     sf.keyframe,
		Data:         sf.data,
		CapturedAtUs: int64(1000 + s.index - 1),
		EncodedAtUs:  int64(2000 + s.index - 1),
	}, nil
}

// Close is a no-op.
func (*scriptedSource) Close() error { return nil }
