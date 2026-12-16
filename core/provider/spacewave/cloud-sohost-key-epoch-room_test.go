package provider_spacewave

import (
	"context"
	"errors"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	provider_spacewave_api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
)

// TestCheckKeyEpochRoom checks that the host refuses an epoch that takes the
// key epochs past sobject.MaxKeyEpochsBytes before it is posted, and accepts
// one that fits.
func TestCheckKeyEpochRoom(t *testing.T) {
	// Hold an epoch that takes most of the limit.
	h := &cloudSOHost{keyEpochs: []*sobject.SOKeyEpoch{
		{Epoch: 1, Grants: []*sobject.SOGrant{{InnerData: make([]byte, sobject.MaxKeyEpochsBytes-4096)}}},
	}}

	// A small epoch fits beside it and a large one does not.
	small := &sobject.SOKeyEpoch{Epoch: 2, Grants: []*sobject.SOGrant{{InnerData: make([]byte, 1024)}}}
	if err := h.checkKeyEpochRoom(small); err != nil {
		t.Fatalf("a small epoch: %v", err)
	}
	big := &sobject.SOKeyEpoch{Epoch: 2, Grants: []*sobject.SOGrant{{InnerData: make([]byte, 8192)}}}
	if err := h.checkKeyEpochRoom(big); !errors.Is(err, sobject.ErrMaxSizeExceeded) {
		t.Fatalf("a large epoch: got %v, want ErrMaxSizeExceeded", err)
	}
}

// fullKeyEpochs returns one held epoch that takes nearly all of the limit, and
// an epoch of the next number too large to fit beside it.
func fullKeyEpochs() ([]*sobject.SOKeyEpoch, *sobject.SOKeyEpoch) {
	held := []*sobject.SOKeyEpoch{{Epoch: 1, Grants: []*sobject.SOGrant{{InnerData: make([]byte, sobject.MaxKeyEpochsBytes-4096)}}}}
	return held, &sobject.SOKeyEpoch{Epoch: 2, Grants: []*sobject.SOGrant{{InnerData: make([]byte, 8192)}}}
}

// TestCheckKeyEpochRoomColdSeed checks that a host that has verified no key
// epochs yet counts the epochs of its accepted state.
func TestCheckKeyEpochRoomColdSeed(t *testing.T) {
	// Hold the full epochs in the accepted state only.
	held, big := fullKeyEpochs()
	h := &cloudSOHost{stateCtr: ccontainer.NewCContainer(&sobject.SOState{KeyEpochs: held})}

	// An epoch that does not fit beside them is refused.
	if err := h.checkKeyEpochRoom(big); !errors.Is(err, sobject.ErrMaxSizeExceeded) {
		t.Fatalf("a cold seed: got %v, want ErrMaxSizeExceeded", err)
	}
}

// TestPostConfigStateRequestRefusesOversizedEpoch checks that the client
// refuses a config state request whose key epoch outgrows the limit before it
// posts anything.
func TestPostConfigStateRequestRefusesOversizedEpoch(t *testing.T) {
	// Post an epoch of more than MaxKeyEpochsBytes through a client that
	// would fail on any request.
	big := &sobject.SOKeyEpoch{Epoch: 1, Grants: []*sobject.SOGrant{{InnerData: make([]byte, sobject.MaxKeyEpochsBytes)}}}
	req := &provider_spacewave_api.PostConfigStateRequest{KeyEpochPresence: &provider_spacewave_api.PostConfigStateRequest_KeyEpoch{KeyEpoch: big}}
	err := (&SessionClient{}).PostConfigStateRequest(context.Background(), "so", req)
	if !errors.Is(err, sobject.ErrMaxSizeExceeded) {
		t.Fatalf("an oversized epoch: got %v, want ErrMaxSizeExceeded", err)
	}
}

// TestCommitConfigStateRefusesOversizedEpoch checks that committing a config
// change with an epoch that outgrows the key epochs a state holds fails before
// anything is posted, on and off the config lane.
func TestCommitConfigStateRefusesOversizedEpoch(t *testing.T) {
	// Hold the full epochs in the host.
	held, big := fullKeyEpochs()
	h := &cloudSOHost{keyEpochs: held}

	// A commit refuses the epoch.
	err := h.commitConfigState(context.Background(), &SessionClient{}, &sobject.SOConfigChange{}, nil, big, nil)
	if !errors.Is(err, sobject.ErrMaxSizeExceeded) {
		t.Fatalf("commit: got %v, want ErrMaxSizeExceeded", err)
	}

	// So does the submission of a change whose next state carries it, on the
	// config lane.
	h.syncer = &syncController{conf: &SyncConfig{ConfigLane: true}}
	base := &sobject.SOState{KeyEpochs: []*sobject.SOKeyEpoch{{Epoch: 1}}}
	next := &sobject.SOState{KeyEpochs: []*sobject.SOKeyEpoch{big}}
	if _, err := h.submitConfig(context.Background(), "so", base, next, &sobject.SOConfigChange{}); !errors.Is(err, sobject.ErrMaxSizeExceeded) {
		t.Fatalf("submit: got %v, want ErrMaxSizeExceeded", err)
	}

	// And a publication off the lane.
	h.syncer = nil
	if err := h.publishConfigChange(context.Background(), base, next, &sobject.SOConfigChange{}); !errors.Is(err, sobject.ErrMaxSizeExceeded) {
		t.Fatalf("publish: got %v, want ErrMaxSizeExceeded", err)
	}
}
