package track_spacekeys_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	track_spacekeys "github.com/s4wave/spacewave/core/space/trackkeys"
)

func TestWatchAdvancesCurrentEpochWhenReaderRevoked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	owner, reader := newKey(t), newKey(t)
	fullParticipants := []*sobject.SOParticipantConfig{
		{PeerId: peerID(t, owner).String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: peerID(t, reader).String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER},
	}
	ownerOnly := []*sobject.SOParticipantConfig{
		{PeerId: peerID(t, owner).String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER},
	}

	states := ccontainer.NewCContainer[*sobject.SOState](nil)
	ring, stop, err := track_spacekeys.Start(ctx, newKeyHost(ctx, t, states, reader))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	// Epoch 1 grants the reader access.
	conf1, epoch1, err := sobject.RotateTransformKey(owner, testSOID, fullParticipants, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want1 := (&sobject.SOGrantInner{TransformConf: conf1}).BlockEncKey()
	states.SetValue(&sobject.SOState{KeyEpochs: []*sobject.SOKeyEpoch{epoch1}})
	waitCurrent(ctx, t, ring.CurrentKey, 1, want1)

	// Epoch 2 omits the reader. The reader's held grants slice is unchanged
	// (still just epoch 1), yet current advanced to 2, so CurrentKey must stop
	// sealing with epoch 1's revoked key.
	_, epoch2, err := sobject.RotateTransformKey(owner, testSOID, ownerOnly, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	states.SetValue(&sobject.SOState{KeyEpochs: slices.Clone([]*sobject.SOKeyEpoch{epoch1, epoch2})})

	// Wait briefly for the watcher to observe epoch 2, then require CurrentKey to block.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		waitCtx, waitCancel := context.WithTimeout(ctx, 50*time.Millisecond)
		ep, _, err := ring.CurrentKey(waitCtx)
		waitCancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return
		}
		if err != nil {
			t.Fatalf("unexpected CurrentKey error: %v", err)
		}
		if ep != 1 {
			t.Fatalf("unexpected epoch %d after revocation", ep)
		}
	}
	t.Fatal("CurrentKey kept returning revoked epoch 1 after current advanced to epoch 2 without reader grant")
}
