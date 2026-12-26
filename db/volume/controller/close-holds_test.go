package volume_controller

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// TestCloseHoldsDrain checks that drain tells the holders the volume closes,
// waits for each of them once, and refuses a hold it would not wait for.
func TestCloseHoldsDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Hold the volume twice, and release the first hold twice.
		h := newCloseHolds()
		closing, releaseFirst, err := h.hold()
		if err != nil {
			t.Fatal(err)
		}
		_, releaseSecond, err := h.hold()
		if err != nil {
			t.Fatal(err)
		}
		releaseFirst()
		releaseFirst()
		select {
		case <-closing:
			t.Fatal("the volume closes before drain")
		default:
		}

		// Drain tells the holders and waits for the second hold.
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			h.drain()
		}()
		<-closing
		synctest.Wait()
		select {
		case <-drained:
			t.Fatal("drain returned while a hold stands")
		default:
		}

		// A volume that started to close takes no new hold.
		if _, _, err := h.hold(); !errors.Is(err, volume.ErrVolumeClosed) {
			t.Fatalf("hold while draining = %v, want %v", err, volume.ErrVolumeClosed)
		}

		// The last release ends the drain, and a second drain changes nothing.
		releaseSecond()
		<-drained
		h.drain()
	})
}

// TestBucketHandleHoldCloseWithoutController checks that a handle on a volume
// no controller closes holds nothing and never reports a close.
func TestBucketHandleHoldCloseWithoutController(t *testing.T) {
	closing, release, err := block.HoldClose(NewBucketStore(nil, nil))
	if err != nil || closing != nil {
		t.Fatalf("HoldClose = %v, %v; want no close to wait for", closing, err)
	}
	release()
}

// TestBucketHandleHoldCloseFailedBucket checks that a handle that records why
// its bucket did not resolve reports that instead of a hold on no volume.
func TestBucketHandleHoldCloseFailedBucket(t *testing.T) {
	failed := errors.New("bucket config unreadable")
	closing, release, err := (&bucketHandle{bucketID: "failed", err: failed}).HoldClose()
	if !errors.Is(err, failed) || closing != nil || release != nil {
		t.Fatalf("HoldClose = %v, release set %v, %v; want only %v", closing, release != nil, err, failed)
	}
}

// closeDelegatingVolume is a volume that views storage closed elsewhere.
type closeDelegatingVolume struct {
	volume.Volume
}

// DelegatesClose marks the volume as a view of storage it does not close.
func (closeDelegatingVolume) DelegatesClose() {}

// TestControllerHoldsOnlyAVolumeItCloses checks that a read and write handle on
// a controller's bucket holds the close of a volume with its own storage, and
// has no close to hold on a view of storage that another controller closes.
func TestControllerHoldsOnlyAVolumeItCloses(t *testing.T) {
	// Name each kind of volume.
	owned := newTestVolume(t)
	for name, tc := range map[string]struct {
		vol   volume.Volume
		holds bool
	}{
		"owned": {vol: owned, holds: true},
		"view":  {vol: closeDelegatingVolume{owned}},
	} {
		t.Run(name, func(t *testing.T) {
			// Run the controller until the volume is ready.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			info := controller.NewInfo("test/holds", controller.MustParseVersion("0.0.1"), "holds test volume")
			conf := &Config{DisablePeer: true, DisableEventBlockRm: true}
			c := NewController(logrus.NewEntry(logrus.New()), conf, nil, info, func(context.Context, *logrus.Entry) (volume.Volume, error) {
				return tc.vol, nil
			})
			exited := make(chan struct{})
			go func() {
				defer close(exited)
				_ = c.Execute(ctx)
			}()

			// Hold the close as a World's cursor does, over its bucket's handle.
			ref, tracker, _ := c.bucketHandles.AddKeyRef("holds")
			defer ref.Release()
			handle, err := tracker.wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			closing, release, err := block.HoldClose(bucket.NewBucketRW(handle, handle))
			if err != nil {
				t.Fatal(err)
			}
			if (closing != nil) != tc.holds {
				t.Fatalf("holds the close = %v, want %v", closing != nil, tc.holds)
			}

			// Stop the controller, which waits for a hold and for nothing else.
			cancel()
			if tc.holds {
				<-closing
				select {
				case <-exited:
					t.Fatal("the controller closed a held volume")
				default:
				}
				release()
			}
			<-exited
		})
	}
}
