package track

import (
	"bytes"
	"context"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const (
	// testFrameInterval is the time between two captured frames.
	testFrameInterval = 16 * time.Millisecond
	// testFrameSize is the fixed size of every frame, keyframe or delta.
	testFrameSize = 16 << 10
)

// testEncoder is a source that makes one frame per interval, and a keyframe
// only as its first frame or on request.
type testEncoder struct {
	// limit is the number of frames the encoder makes before it ends.
	limit int

	// mtx guards the fields below.
	mtx sync.Mutex
	// wanted records a request for a keyframe.
	wanted bool
	// frames holds every frame made, in capture order.
	frames []*Frame
	// keyframes counts the keyframes made.
	keyframes int
}

// CanRequestKeyframe reports that the encoder makes keyframes on request.
func (e *testEncoder) CanRequestKeyframe() bool { return true }

// RequestKeyframe makes the next frame a keyframe.
func (e *testEncoder) RequestKeyframe() {
	e.mtx.Lock()
	e.wanted = true
	e.mtx.Unlock()
}

// ReadFrame waits one interval and makes the next frame.
func (e *testEncoder) ReadFrame(ctx context.Context) (*GroupHeader, *Frame, error) {
	// Pace the capture on the test's clock.
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-time.After(testFrameInterval):
	}

	// Fill a fresh buffer, so that a later change to it can be seen.
	e.mtx.Lock()
	defer e.mtx.Unlock()
	index := len(e.frames)
	if index == e.limit {
		return nil, nil, io.EOF
	}
	frame := &Frame{FrameIndex: uint64(index) + 1, Keyframe: index == 0 || e.wanted}
	frame.Data = bytes.Repeat([]byte{byte(index)}, testFrameSize)
	e.frames = append(e.frames, frame)
	if !frame.Keyframe {
		return nil, frame, nil
	}
	e.wanted = false
	e.keyframes++
	return &GroupHeader{Format: []byte{1}}, frame, nil
}

// owns reports whether p is the buffer of a frame, and not a copy of it.
func (e *testEncoder) owns(p []byte) bool {
	e.mtx.Lock()
	defer e.mtx.Unlock()
	return slices.ContainsFunc(e.frames, func(frame *Frame) bool { return &frame.Data[0] == &p[0] })
}

// Close ends nothing, as the encoder holds no resource.
func (e *testEncoder) Close() error { return nil }

// testViewer is one subscription whose link and consumer the test controls.
type testViewer struct {
	// frameTime is how long the link takes to carry testFrameSize bytes.
	frameTime time.Duration
	// stall holds every write until it is closed. Nil never holds one.
	stall chan struct{}
	// relay takes the frames in place of got when the consumer is the slow part.
	relay *Relay
	// sender delivers the track to the viewer.
	sender *Sender

	// mtx guards the fields below.
	mtx sync.Mutex
	// newest is the sequence of the newest group that sent a frame.
	newest uint64
	// got holds the whole frames that reached the viewer, in arrival order.
	got []*Frame
	// at holds the arrival time of each frame in got.
	at []time.Time
	// copied counts the frame bytes that were written from another buffer than
	// the one the source filled.
	copied int
}

// testLink is the sending end of one group stream of a viewer.
type testLink struct {
	net.Conn
	// viewer owns the link.
	viewer *testViewer
	// encoder owns the frame buffers.
	encoder *testEncoder
	// closed is closed with the stream.
	closed chan struct{}
	// once closes closed a single time.
	once sync.Once
}

// Write carries p at the speed of the viewer's link.
func (l *testLink) Write(p []byte) (int, error) {
	// Hold the write while the viewer is stalled.
	v := l.viewer
	if len(p) > testFrameSize || (len(p) == testFrameSize && !l.encoder.owns(p)) {
		v.mtx.Lock()
		v.copied += len(p)
		v.mtx.Unlock()
	}
	if v.stall != nil {
		select {
		case <-v.stall:
		case <-l.closed:
			return 0, io.ErrClosedPipe
		}
	}

	// Take the time that a link of this speed needs.
	select {
	case <-time.After(v.frameTime * time.Duration(len(p)) / testFrameSize):
	case <-l.closed:
		return 0, io.ErrClosedPipe
	}
	return l.Conn.Write(p)
}

// Close ends the stream and releases a held write.
func (l *testLink) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Conn.Close()
}

// addTestViewer subscribes a viewer to the encoder's track.
func addTestViewer(t *testing.T, track *Track, viewer *testViewer, window int) *testViewer {
	// Read each group stream as it opens, and keep the whole frames.
	t.Helper()
	open := func(context.Context) (io.ReadWriteCloser, error) {
		send, recv := net.Pipe()
		go func() {
			defer recv.Close()
			group, err := NewGroupReader(recv)
			if err == nil && viewer.relay != nil {
				viewer.relay.ReadGroup(t.Context(), group)
				return
			}
			for err == nil {
				var frame *Frame
				if frame, err = group.ReadFrame(); err == nil {
					viewer.receive(group.Header().GetGroupSequence(), frame)
				}
			}
		}()
		encoder, _ := track.source.(*testEncoder)
		return &testLink{Conn: send, viewer: viewer, encoder: encoder, closed: make(chan struct{})}, nil
	}
	sender, err := NewSender(t.Context(), "viewer", window, WriteStreamGroups(open), track.requestKeyframe)
	if err != nil {
		t.Fatal(err)
	}
	viewer.sender = sender
	track.mtx.Lock()
	track.senders = append(slices.Clone(track.senders), sender)
	track.mtx.Unlock()
	return viewer
}

// receive keeps a frame, unless a newer group was first, as a relay does.
func (v *testViewer) receive(sequence uint64, frame *Frame) {
	v.mtx.Lock()
	defer v.mtx.Unlock()
	if sequence < v.newest {
		return
	}
	v.newest = sequence
	v.got = append(v.got, frame)
	v.at = append(v.at, time.Now())
}

// check requires that every frame holds what the encoder made, in order, and
// follows the frames that it decodes from. It returns the frames' numbers.
func (v *testViewer) check(t *testing.T) []uint64 {
	// Compare each frame with the one before it and with its own number.
	t.Helper()
	indexes := make([]uint64, 0, len(v.got))
	for i, frame := range v.got {
		index := frame.GetFrameIndex()
		if i != 0 && index <= indexes[i-1] {
			t.Fatalf("frame %d arrived after frame %d", index, indexes[i-1])
		}
		if !frame.GetKeyframe() && (i == 0 || indexes[i-1]+1 != index) {
			t.Fatalf("frame %d arrived without the frames it decodes from", index)
		}
		if len(frame.GetData()) != testFrameSize ||
			bytes.Count(frame.GetData(), []byte{byte(index - 1)}) != testFrameSize {
			t.Fatalf("frame %d changed on its way", index)
		}
		indexes = append(indexes, index)
	}
	return indexes
}

// TestTrackDropsOneViewerMidGroup stalls one viewer within a group and releases
// it again. The others get every frame, and it resumes at a keyframe.
func TestTrackDropsOneViewerMidGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Watch one track with three healthy viewers and one that stalls at once.
		encoder := &testEncoder{limit: 100}
		track := NewTrack(encoder)
		stall := make(chan struct{})
		slow := addTestViewer(t, track, &testViewer{stall: stall}, 4)
		healthy := make([]*testViewer, 3)
		for i := range healthy {
			healthy[i] = addTestViewer(t, track, &testViewer{}, 4)
		}

		// Release it after 50 frames, and look at what was held for it until then.
		time.AfterFunc(50*testFrameInterval+testFrameInterval/2, func() {
			held := 0
			locked := slow.sender.bcast.Lock()
			for _, group := range []*sendGroup{slow.sender.finishing, slow.sender.group} {
				for i := 0; group != nil && i < len(group.frames); i++ {
					if group.frames[i] != nil {
						held++
					}
				}
			}
			locked.Unlock()
			if held > 5 {
				t.Errorf("%d frames are held for a stalled viewer, want at most a keyframe and a window of 4", held)
			}
			close(stall)
		})
		if err := track.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		// The healthy viewers miss nothing and see nothing out of order.
		for _, viewer := range healthy {
			if got := viewer.check(t); len(got) != 100 {
				t.Fatalf("a healthy viewer got %d of 100 frames", len(got))
			}
		}

		// The dropped one shows a picture at once and is live again two frames later.
		got := slow.check(t)
		if late := slow.at[0].Sub(healthy[0].at[49]); late > testFrameInterval {
			t.Errorf("the released viewer got its first frame after %s, want one frame interval at most", late)
		}
		live := slices.IndexFunc(got, func(index uint64) bool { return index > 50 })
		if live < 0 || got[live] > 53 || !slow.got[live].GetKeyframe() || got[len(got)-1] != 100 {
			t.Errorf("the released viewer got frames %v, want to resume by frame 53 and to end at 100", got)
		}
		if encoder.keyframes > 4 {
			t.Errorf("the encoder made %d keyframes for one drop, want at most 4", encoder.keyframes)
		}
	})
}

// TestTrackStalledViewersCost stalls more and more viewers at a fixed frame
// size. None of them may cost the healthy viewer a frame, a copy or a wait, nor
// have the shared encoder make keyframes that no one can take.
func TestTrackStalledViewersCost(t *testing.T) {
	const window = 4
	for _, consumer := range []bool{false, true} {
		for _, stalled := range []int{0, 1, 4, 16, 64} {
			synctest.Test(t, func(t *testing.T) {
				// Stall each viewer at its link, or at its consumer behind a relay.
				encoder := &testEncoder{limit: 300}
				track := NewTrack(encoder)
				healthy := addTestViewer(t, track, &testViewer{}, window)
				viewers := []*testViewer{healthy}
				for range stalled {
					viewer := &testViewer{stall: make(chan struct{})}
					if consumer {
						relay, err := NewRelay(t.Context(), window)
						if err != nil {
							t.Fatal(err)
						}
						viewer = &testViewer{relay: relay}
					}
					viewers = append(viewers, addTestViewer(t, track, viewer, window))
				}

				// Count the copies and the longest wait for the next healthy frame.
				if err := track.Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				copied := 0
				for _, viewer := range viewers {
					copied += viewer.copied
				}
				var wait time.Duration
				for i := 1; i < len(healthy.at); i++ {
					wait = max(wait, healthy.at[i].Sub(healthy.at[i-1]))
				}
				t.Logf("stalled at the consumer %t, viewers %d: copies %d, keyframes %d of 300, next healthy frame after %s",
					consumer, stalled, copied/testFrameSize, encoder.keyframes, wait)
				if got := healthy.check(t); len(got) != 300 || wait != testFrameInterval || copied != 0 {
					t.Errorf("the healthy viewer got %d of 300 frames, waited %s and %d bytes were copied", len(got), wait, copied)
				}
				if encoder.keyframes > 2 {
					t.Errorf("%d stalled viewers had the encoder make %d keyframes, want at most 2", stalled, encoder.keyframes)
				}
			})
		}
	}
}

// TestSenderFinishesKeyframeOnSlowLink gives a viewer a link that carries one
// frame while the source makes six. It sees fewer pictures, and not none.
func TestSenderFinishesKeyframeOnSlowLink(t *testing.T) {
	for _, window := range []int{1, 2, 4} {
		synctest.Test(t, func(t *testing.T) {
			// Run the slow viewer beside a healthy one.
			encoder := &testEncoder{limit: 300}
			track := NewTrack(encoder)
			healthy := addTestViewer(t, track, &testViewer{}, 4)
			slow := addTestViewer(t, track, &testViewer{frameTime: 6 * testFrameInterval}, window)
			if err := track.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()

			// Its link had time for 50 frames, and each keyframe costs it a little more.
			if got := healthy.check(t); len(got) != 300 {
				t.Errorf("window %d: the healthy viewer got %d of 300 frames", window, len(got))
			}
			if got := slow.check(t); len(got) < 30 {
				t.Errorf("window %d: the viewer on a slow link got %d frames, want 30 or more", window, len(got))
			}
		})
	}
}
