package track_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/media/track"
)

// TestEpochKeyringRotation verifies that CurrentKey waits for the first epoch,
// follows a rotation, keeps retained epochs, fails a dropped epoch at once, and
// waits for a newer epoch to arrive.
func TestEpochKeyringRotation(t *testing.T) {
	// Start an empty keyring and a CurrentKey waiting for the first epoch.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ring := track.NewEpochKeyring()
	key1, key2, key3 := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	type current struct {
		epoch uint64
		key   []byte
		err   error
	}
	first := make(chan current, 1)
	go func() {
		epoch, key, err := ring.CurrentKey(ctx)
		first <- current{epoch: epoch, key: key, err: err}
	}()

	// Publish epoch 1 and confirm the waiting CurrentKey receives it.
	ring.SetEpochs(1, map[uint64][]byte{1: key1})
	got := <-first
	if got.err != nil || got.epoch != 1 || !bytes.Equal(got.key, key1) {
		t.Fatalf("first current key = %d %x %v, want epoch 1", got.epoch, got.key, got.err)
	}

	// Request epoch 2 before it arrives, as a viewer behind a rotation does.
	future := make(chan error, 1)
	go func() {
		key, err := ring.KeyForEpoch(ctx, 2)
		if err == nil && !bytes.Equal(key, key2) {
			err = errors.New("epoch 2 key mismatch")
		}
		future <- err
	}()

	// Rotate to epoch 2 while retaining epoch 1.
	ring.SetEpochs(2, map[uint64][]byte{1: key1, 2: key2})
	if err := <-future; err != nil {
		t.Fatalf("waiting KeyForEpoch(2): %v", err)
	}
	if epoch, key, err := ring.CurrentKey(ctx); err != nil || epoch != 2 || !bytes.Equal(key, key2) {
		t.Fatalf("current key after rotation = %d %x %v, want epoch 2", epoch, key, err)
	}
	if key, err := ring.KeyForEpoch(ctx, 1); err != nil || !bytes.Equal(key, key1) {
		t.Fatalf("retained epoch 1 = %x %v", key, err)
	}

	// Rotate to epoch 3 dropping epoch 1, which then fails without waiting.
	ring.SetEpochs(3, map[uint64][]byte{2: key2, 3: key3})
	if _, err := ring.KeyForEpoch(ctx, 1); !errors.Is(err, track.ErrKeyEpochUnavailable) {
		t.Fatalf("dropped epoch 1 err = %v, want ErrKeyEpochUnavailable", err)
	}
	if held := ring.HeldEpochs(); !slices.Equal(held, []uint64{2, 3}) {
		t.Fatalf("held epochs = %v, want [2 3]", held)
	}

	// Close the keyring and confirm lookups report the cause.
	cause := errors.New("space unmounted")
	ring.Close(cause)
	if _, _, err := ring.CurrentKey(ctx); !errors.Is(err, cause) {
		t.Fatalf("current key after close = %v, want %v", err, cause)
	}
	if _, err := ring.KeyForEpoch(ctx, 4); !errors.Is(err, cause) {
		t.Fatalf("future epoch after close = %v, want %v", err, cause)
	}
}

// TestDecryptorRequireEncryptedAndNoKeys verifies that a decryptor without
// keys rejects encrypted frames and one requiring encryption rejects
// plaintext, while the default decryptor passes plaintext through.
func TestDecryptorRequireEncryptedAndNoKeys(t *testing.T) {
	// Hold epoch 1 of a Space in a keyring.
	ctx := context.Background()
	const spaceID = "01m53bk6w4stp0d9mb0rp6kd7x"
	ring := track.NewEpochKeyring()
	ring.SetEpochs(1, map[uint64][]byte{1: bytes.Repeat([]byte{7}, 32)})

	// Seal one JPEG keyframe from a scripted source under that keyring.
	raw := &scriptedSource{frames: []scriptedFrame{{keyframe: true, data: []byte("jpeg")}}}
	hdr, fr, err := track.NewEncryptingSource(raw, spaceID, ring).ReadFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sealed := &track.Packet{Header: hdr, Frame: fr}
	plain := &track.Packet{Header: &track.GroupHeader{Format: []byte("jpeg")}, Frame: &track.Frame{Keyframe: true, Data: []byte("jpeg")}}

	// A decryptor without keys passes plaintext and rejects ciphertext.
	if out, err := track.NewDecryptor("", nil).DecryptPacket(ctx, plain); err != nil || out != plain {
		t.Fatalf("keyless plaintext = %v %v", out, err)
	}
	if _, err := track.NewDecryptor("", nil).DecryptPacket(ctx, sealed); !errors.Is(err, track.ErrNoFrameKeys) {
		t.Fatalf("keyless ciphertext err = %v, want ErrNoFrameKeys", err)
	}

	// A decryptor requiring encryption opens ciphertext and rejects plaintext.
	strict := track.NewDecryptor(spaceID, ring).RequireEncrypted()
	if out, err := strict.DecryptPacket(ctx, sealed); err != nil || !bytes.Equal(out.Frame.GetData(), []byte("jpeg")) {
		t.Fatalf("strict ciphertext = %v %v", out, err)
	}
	if _, err := strict.DecryptPacket(ctx, plain); !errors.Is(err, track.ErrUnencryptedFrame) {
		t.Fatalf("strict plaintext err = %v, want ErrUnencryptedFrame", err)
	}
}
