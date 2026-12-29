package s4wave_posetrack

import (
	"context"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/media/track"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
)

// TestPoseTrack carries poses from a source through the track's sender, group
// streams and relay to viewers that join late and stall.
func TestPoseTrack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Read the source once and fan its units out, as track.Track does.
		ctx := t.Context()
		source := NewSource(KeyframeInterval)
		senders := make(chan *track.Sender, 2)
		go pumpPoses(ctx, source, senders)

		// The first viewer sees a keyframe of every frame, then one change.
		first := subscribePoses(t, ctx, source, senders)
		source.Publish(testPose("a", 1), testPose("b", 1))
		checkPoses(t, first, true, "a", 1, "b", 1)
		source.Publish(testPose("a", 2))
		checkPoses(t, first, false, "a", 2)

		// A late viewer's first unit is a keyframe that carries every frame. Its
		// group replaces the first viewer's unread change to c.
		late := subscribePoses(t, ctx, source, senders)
		source.Publish(testPose("c", 1))
		checkPoses(t, late, true, "a", 2, "b", 1, "c", 1)
		checkPoses(t, first, true, "a", 2, "b", 1, "c", 1)

		// With no change, a keyframe still opens a group each interval.
		time.Sleep(KeyframeInterval)
		checkPoses(t, late, true, "a", 2, "b", 1, "c", 1)
		checkPoses(t, first, true, "a", 2, "b", 1, "c", 1)

		// A stalled viewer skips the poses it fell behind on and resumes at a
		// newer group with the newest pose of each frame.
		for x := range 20 {
			source.Publish(testPose("a", float64(10+x)))
			synctest.Wait()
		}
		for first.view.Pose("a").GetTransform().GetPosition().GetX() != 29 {
			if _, err := first.next(); err != nil {
				t.Fatal(err)
			}
		}
		if first.sequence <= 3 || first.view.Len() != 3 {
			t.Fatalf("stalled viewer resumed in group %d with %d frames, want a newer group with 3", first.sequence, first.view.Len())
		}
	})
}

// poseViewer is one subscription's relay and the poses it has applied.
type poseViewer struct {
	ctx   context.Context
	relay *track.Relay
	view  View
	// sequence is the group of the last keyframe applied.
	sequence uint64
}

// next applies the relay's next unit and returns whether it was a keyframe.
func (v *poseViewer) next() (bool, error) {
	packet, err := v.relay.ReadFrame(v.ctx)
	if err != nil {
		return false, err
	}
	if _, err := v.view.Apply(packet); err != nil {
		return false, err
	}
	if packet.Frame.GetKeyframe() {
		v.sequence = packet.Header.GetGroupSequence()
	}
	return packet.Frame.GetKeyframe(), nil
}

// pumpPoses reads the source and sends each unit to every subscribed sender.
func pumpPoses(ctx context.Context, source *Source, add <-chan *track.Sender) {
	var senders []*track.Sender
	for {
		header, frame, err := source.ReadFrame(ctx)
		if err != nil {
			return
		}
		for {
			select {
			case sender := <-add:
				senders = append(senders, sender)
				continue
			default:
			}
			break
		}
		for _, sender := range senders {
			sender.Send(header, frame)
		}
	}
}

// subscribePoses adds a viewer whose groups each cross their own pipe.
func subscribePoses(t *testing.T, ctx context.Context, source *Source, senders chan<- *track.Sender) *poseViewer {
	t.Helper()
	relay, err := track.NewRelay(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	open := func(ctx context.Context) (io.ReadWriteCloser, error) {
		local, remote := net.Pipe()
		go func() {
			defer remote.Close()
			group, err := track.NewGroupReader(remote)
			if err == nil {
				relay.ReadGroup(ctx, group)
			}
		}()
		return local, nil
	}
	sender, err := track.NewSender(ctx, "viewer", 2, track.WriteStreamGroups(open), source.RequestKeyframe)
	if err != nil {
		t.Fatal(err)
	}
	senders <- sender
	synctest.Wait()
	return &poseViewer{ctx: ctx, relay: relay}
}

// checkPoses reads one unit and checks its kind and the x of each named frame.
func checkPoses(t *testing.T, v *poseViewer, keyframe bool, want ...any) {
	t.Helper()
	synctest.Wait()
	got, err := v.next()
	if err != nil {
		t.Fatal(err)
	}
	if got != keyframe {
		t.Fatalf("keyframe = %v, want %v", got, keyframe)
	}
	if keyframe && v.view.Len() != len(want)/2 {
		t.Fatalf("keyframe carries %d frames, want %d", v.view.Len(), len(want)/2)
	}
	for i := 0; i < len(want); i += 2 {
		key, x := want[i].(string), float64(want[i+1].(int))
		if got := v.view.Pose(key).GetTransform().GetPosition().GetX(); got != x {
			t.Fatalf("frame %s at x %v, want %v", key, got, x)
		}
	}
}

// testPose places a frame at x, observed now.
func testPose(key string, x float64) *Pose {
	return &Pose{
		FrameKey:   key,
		Transform:  &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: x}},
		CapturedAt: timestamp.New(time.Now()),
	}
}
