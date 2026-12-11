package track_spacekeys_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	track_spacekeys "github.com/s4wave/spacewave/core/track/spacekeys"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// testSOID is the Space SharedObject ID the tests seal grants for.
const testSOID = "01m53bk6w4stp0d9mb0rp6kd7x"

// TestStartFollowsRotation verifies that a reader's keyring holds the newest
// epoch's key after each rotation, retains RetainEpochs epochs, and that a
// peer outside the Space holds none.
func TestStartFollowsRotation(t *testing.T) {
	// Build a Space owned by one peer with one reader and one outsider.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	owner, reader, outsider := newKey(t), newKey(t), newKey(t)
	participants := []*sobject.SOParticipantConfig{
		{PeerId: peerID(t, owner).String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: peerID(t, reader).String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER},
	}
	states := ccontainer.NewCContainer[*sobject.SOState](nil)

	// Follow the Space's epochs as the reader and as the outsider.
	readerRing, stopReader, err := track_spacekeys.Start(ctx, newKeyHost(ctx, t, states, reader))
	if err != nil {
		t.Fatal(err)
	}
	defer stopReader()
	outsiderRing, stopOutsider, err := track_spacekeys.Start(ctx, newKeyHost(ctx, t, states, outsider))
	if err != nil {
		t.Fatal(err)
	}
	defer stopOutsider()

	// Rotate through six epochs, checking the reader's current key each time.
	var epochs []*sobject.SOKeyEpoch
	for epoch := uint64(1); epoch <= 6; epoch++ {
		conf, keyEpoch, err := sobject.RotateTransformKey(owner, testSOID, participants, epoch-1, 0)
		if err != nil {
			t.Fatal(err)
		}
		want := (&sobject.SOGrantInner{TransformConf: conf}).BlockEncKey()
		epochs = append(epochs, keyEpoch)
		states.SetValue(&sobject.SOState{KeyEpochs: slices.Clone(epochs)})
		waitCurrent(ctx, t, readerRing.CurrentKey, epoch, want)
	}

	// Confirm the reader retains only the newest RetainEpochs epochs.
	if held := readerRing.HeldEpochs(); !slices.Equal(held, []uint64{3, 4, 5, 6}) {
		t.Fatalf("reader held epochs = %v, want [3 4 5 6]", held)
	}

	// Confirm the outsider holds no key and its publisher would wait.
	if held := outsiderRing.HeldEpochs(); len(held) != 0 {
		t.Fatalf("outsider held epochs = %v, want none", held)
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer waitCancel()
	if _, _, err := outsiderRing.CurrentKey(waitCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("outsider current key err = %v, want deadline exceeded", err)
	}
}

// TestStartRejectsForeignSharedObject verifies that Start refuses a
// SharedObject that holds no local state host.
func TestStartRejectsForeignSharedObject(t *testing.T) {
	_, _, err := track_spacekeys.Start(context.Background(), &keyHost{})
	if !errors.Is(err, track_spacekeys.ErrNoKeyHost) {
		t.Fatalf("Start err = %v, want ErrNoKeyHost", err)
	}
}

// waitCurrent waits until current reports epoch with key want.
func waitCurrent(ctx context.Context, t *testing.T, current func(context.Context) (uint64, []byte, error), epoch uint64, want []byte) {
	t.Helper()
	for {
		// Read the keyring's current epoch, retrying until the rotation lands.
		got, key, err := current(ctx)
		if err != nil {
			t.Fatalf("current key waiting for epoch %d: %v", epoch, err)
		}
		if got == epoch {
			if !bytes.Equal(key, want) {
				t.Fatalf("epoch %d key = %x, want %x", epoch, key, want)
			}
			return
		}

		// Pause briefly before reading the keyring again.
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for epoch %d, at %d", epoch, got)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// keyHost is a mounted Space SharedObject holding its state in an SOHost.
type keyHost struct {
	sobject.SharedObject
	// host holds the Space state.
	host *sobject.SOHost
	// privKey is the local participant key.
	privKey crypto.PrivKey
}

// newKeyHost builds a keyHost for privKey whose SOHost follows states.
func newKeyHost(ctx context.Context, t *testing.T, states *ccontainer.CContainer[*sobject.SOState], privKey crypto.PrivKey) *keyHost {
	// Serve states to a new SOHost as its state watch.
	t.Helper()
	watch := func(context.Context, string, func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
		return states, func() {}, nil
	}
	return &keyHost{host: sobject.NewSOHost(ctx, watch, nil, testSOID), privKey: privKey}
}

// GetPeerID returns the local participant peer ID.
func (h *keyHost) GetPeerID() peer.ID {
	id, _ := peer.IDFromPrivateKey(h.privKey)
	return id
}

// GetSOHost returns the host holding the Space state.
func (h *keyHost) GetSOHost() *sobject.SOHost { return h.host }

// GetPrivKey returns the local participant key.
func (h *keyHost) GetPrivKey() crypto.PrivKey { return h.privKey }

// newKey generates an Ed25519 participant key.
func newKey(t *testing.T) crypto.PrivKey {
	// Generate the key, failing the test on error.
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// peerID returns the peer ID of key.
func peerID(t *testing.T, key crypto.PrivKey) peer.ID {
	// Derive the ID, failing the test on error.
	t.Helper()
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
