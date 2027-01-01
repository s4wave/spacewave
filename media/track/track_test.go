package track

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/link"
)

// demandSource is a source that takes a while to stop.
type demandSource struct {
	testEncoder
	// stopping receives a value when the source begins to stop.
	stopping chan struct{}
	// stop lets the source finish stopping.
	stop chan struct{}
	// active is the latest demand that the source has acted on.
	active atomic.Bool
}

// SetActive records the demand, once a stop has taken its time.
func (s *demandSource) SetActive(active bool) {
	if !active {
		s.stopping <- struct{}{}
		<-s.stop
	}
	s.active.Store(active)
	if !active {
		s.stopping <- struct{}{}
	}
}

// testControl is a viewer's control stream that opens no group stream.
type testControl struct{ link.MountedStream }

// GetLink returns no link, as no frame is ever sent.
func (testControl) GetLink() link.MountedLink { return nil }

// TestTrackKeepsSourceActiveForNewViewer has a viewer join while the source
// still stops for the one that left. The source must end up serving it.
func TestTrackKeepsSourceActiveForNewViewer(t *testing.T) {
	// Let the only viewer leave, and hold the source while it stops.
	source := &demandSource{stopping: make(chan struct{}, 1), stop: make(chan struct{})}
	track := NewTrack(source)
	subscription := &Subscription{SubscriptionId: "viewer"}
	release, err := track.Subscribe(t.Context(), testControl{}, subscription, 1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	<-source.stopping

	// Join in the meantime. Joining may or may not wait for the stop.
	joined := make(chan error, 1)
	go func() {
		_, err := track.Subscribe(t.Context(), testControl{}, subscription, 1)
		joined <- err
	}()
	select {
	case err = <-joined:
		joined <- err
	case <-time.After(50 * time.Millisecond):
	}
	close(source.stop)
	<-source.stopping
	if err := <-joined; err != nil {
		t.Fatal(err)
	}

	// The viewer that stays needs the source.
	if !source.active.Load() {
		t.Fatal("the source is stopped while a viewer watches")
	}
}

// _ is a type assertion.
var _ DemandAwareSource = (*demandSource)(nil)
