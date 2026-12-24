package sobject

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
)

// hostedObject is a mounted shared object that only exposes its host.
type hostedObject struct {
	SharedObject
	// host is the object's host.
	host *SOHost
}

// GetSOHost returns the object's host.
func (o *hostedObject) GetSOHost() *SOHost {
	return o.host
}

// TestWatchListedParticipantsReportsChangeDuringMount verifies that the watch
// reports a member removed after the caller authorized them and before the watch
// read the object's config.
func TestWatchListedParticipantsReportsChangeDuringMount(t *testing.T) {
	// Host an object that admits one reader.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	host, _ := newTestSOHost(ctx, &SOState{Config: &SharedObjectConfig{Participants: []*SOParticipantConfig{
		{PeerId: peers[0].GetPeerID().String(), Role: SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: reader.String(), Role: SOParticipantRole_SOParticipantRole_READER},
	}}})
	list := &SharedObjectList{SharedObjects: []*SharedObjectListEntry{{
		Ref: NewSharedObjectRef("test", "account", mockSharedObjectID, "store"),
	}}}
	mount := func(context.Context, *SharedObjectRef, func()) (SharedObject, func(), error) {
		return &hostedObject{host: host}, func() {}, nil
	}
	if err := AuthorizeListedParticipant(ctx, list, mount, reader); err != nil {
		t.Fatal(err)
	}

	// Remove the reader while the watch mounts the object.
	removing := func(ctx context.Context, ref *SharedObjectRef, released func()) (SharedObject, func(), error) {
		if err := host.UpdateSOState(ctx, func(next *SOState) error {
			next.Config.Participants = next.Config.Participants[:1]
			return nil
		}); err != nil {
			return nil, nil, err
		}
		return mount(ctx, ref, released)
	}
	changed, watched := make(chan struct{}, 4), make(chan error, 1)
	go func() {
		watched <- WatchListedParticipants(ctx, ccontainer.NewCContainer(list), removing, func() {
			changed <- struct{}{}
		})
	}()

	// The report must come without another change, and refuse the reader.
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("the removal was not reported")
	}
	if err := AuthorizeListedParticipant(ctx, list, mount, reader); err != ErrNotListedParticipant {
		t.Fatalf("removed reader: %v", err)
	}
	cancel()
	<-watched
}
