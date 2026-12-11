package s4wave_timeline_lighting

import (
	"context"
	"image"
	"math"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_displaywall "github.com/s4wave/spacewave/sdk/timeline/displaywall"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_sacn "github.com/s4wave/spacewave/sdk/timeline/sacn"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// Scene layout shared by the handoff tests.
var (
	// wallCenter is the display wall's SpatialFrame origin; it faces +Z.
	wallCenter = s4wave_timeline_safety.Vec3{X: 0, Y: 2, Z: 0}
	// fixturePos is the moving head's SpatialFrame origin, hung above the
	// stage with its rest beam along -Z.
	fixturePos = s4wave_timeline_safety.Vec3{X: 0, Y: 5, Z: 3}
	// performerStart is the tracked performer's first live position and the
	// orb trajectory's authored landing point.
	performerStart = s4wave_timeline_safety.Vec3{X: 1, Y: 1.5, Z: 4}
)

const (
	// performerFrame is the tracked performer's SpatialFrame key.
	performerFrame = "frame/performer"
	// fixtureFrame is the moving head's SpatialFrame key.
	fixtureFrame = "frame/spot-1"
	// orbTrack is the spatial track handed from the wall to the light.
	orbTrack = "orb"
	// fixtureUniverse is the moving head's sACN universe.
	fixtureUniverse = 7
	// fixtureAddress is the moving head's DMX512 start slot.
	fixtureAddress = 17
)

// buildHandoffTimeline authors a 1 s orb trajectory that leaves the wall
// plane and lands on the tracked performer over its last 300 ms.
func buildHandoffTimeline() *s4wave_timeline.Timeline {
	// Author a straight move from the wall center to the performer's start.
	kf := func(offsetNs uint64, p s4wave_timeline_safety.Vec3) *s4wave_timeline.MotionKeyframe3D {
		return &s4wave_timeline.MotionKeyframe3D{
			OffsetNs:      offsetNs,
			Transform:     &s4wave_scene.Transform{Position: p.ToProto(), Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
		}
	}
	orb := &s4wave_timeline.Track{
		Id:              orbTrack,
		Name:            "Orb",
		Kind:            s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
		TargetObjectKey: "frame/orb",
		Clips: []*s4wave_timeline.Clip{{
			Id:         "orb-flight",
			DurationNs: 1e9,
			Body: &s4wave_timeline.Clip_Spatial{Spatial: &s4wave_timeline.SpatialClip{
				FrameKey:       "frame/orb",
				Curve:          &s4wave_timeline.MotionCurve3D{Keyframes: []*s4wave_timeline.MotionKeyframe3D{kf(0, wallCenter), kf(1e9, performerStart)}},
				FollowFrameKey: performerFrame,
				FollowBlendNs:  3e8,
			}},
		}},
	}

	// Bound the stage generously around the move.
	return &s4wave_timeline.Timeline{
		Name:     "Wall To Light Handoff",
		Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		SafetyBounds: &s4wave_timeline.SafetyBounds{
			MinPosition:        &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
			MaxPosition:        &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
			MaxLinearSpeedMps:  6,
			MaxLinearAccelMps2: 12,
		},
		Tracks: []*s4wave_timeline.Track{orb},
	}
}

// handoffScene bundles the wall renderer and lighting bridge sharing one live
// pose registry.
type handoffScene struct {
	// tl is the authored Timeline.
	tl *s4wave_timeline.Timeline
	// live holds the performer's live poses.
	live *s4wave_posetrack.Live
	// renderer renders the orb on the display wall.
	renderer *s4wave_timeline_displaywall.Renderer
	// bridge aims the moving head at the orb.
	bridge *Bridge
	// profile is the moving head's slot profile.
	profile *FixtureProfile
}

// newHandoffScene builds the wall renderer and a lighting bridge that sends
// on transport, with the wall as the bridge's crossfade surface.
func newHandoffScene(t *testing.T, transport s4wave_timeline_sacn.Transport) *handoffScene {
	// Place the wall and its orb cue.
	t.Helper()
	tl := buildHandoffTimeline()
	live := s4wave_posetrack.NewLive()
	wall, err := s4wave_timeline_displaywall.NewWall(&s4wave_timeline_displaywall.WallGeometry{
		WidthM: 4, HeightM: 2, TileCols: 4, TileRows: 2, TileWidthPx: 64, TileHeightPx: 64,
	}, &s4wave_scene.Transform{Position: wallCenter.ToProto(), Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1})
	assert.NilError(t, err)
	renderer, err := s4wave_timeline_displaywall.NewRenderer(s4wave_timeline_displaywall.RendererConfig{
		Timeline:      tl,
		Wall:          wall,
		FrameKey:      "frame/wall",
		Cues:          []*s4wave_timeline_displaywall.WallCue{{TrackId: orbTrack, RadiusM: 0.3, Color: &s4wave_timeline.ColorRGB{R: 1, G: 0.5}}},
		Live:          live,
		FrameInterval: 10 * time.Millisecond,
	})
	assert.NilError(t, err)

	// Patch the moving head on its SpatialFrame and share the wall surface.
	sender, err := s4wave_timeline_sacn.NewSender(transport, [16]byte{0x5a, 1}, "handoff-test", 0)
	assert.NilError(t, err)
	bridge, err := NewBridge(BridgeConfig{
		Timeline: tl,
		Patch: &Patch{Fixtures: []*FixturePatch{{
			FrameKey: fixtureFrame,
			Universe: fixtureUniverse,
			Address:  fixtureAddress,
			TrackId:  orbTrack,
			Color:    &s4wave_timeline.ColorRGB{R: 1, G: 0.5},
		}}},
		Sender: sender,
		FramePoses: map[string]*s4wave_scene.Transform{
			fixtureFrame: {Position: fixturePos.ToProto(), Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		},
		Surfaces:        []Surface{renderer},
		Live:            live,
		RefreshInterval: 25 * time.Millisecond,
	})
	assert.NilError(t, err)
	return &handoffScene{tl: tl, live: live, renderer: renderer, bridge: bridge, profile: DefaultFixtureProfile()}
}

// performerPose builds a live performer pose at p captured now.
func performerPose(p s4wave_timeline_safety.Vec3) *s4wave_posetrack.Pose {
	return &s4wave_posetrack.Pose{
		FrameKey:   performerFrame,
		Transform:  &s4wave_scene.Transform{Position: p.ToProto(), Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt: timestamppb.New(time.Now()),
	}
}

// litPixels counts canvas pixels with any red.
func litPixels(canvas *image.RGBA) int {
	n := 0
	for i := 0; i < len(canvas.Pix); i += 4 {
		if canvas.Pix[i] != 0 {
			n++
		}
	}
	return n
}

// TestWallToLightCrossfade verifies that the orb starts on the wall with the
// light dark, crossfades so wall coverage and dimmer sum to one off the wall,
// and lands the beam on the tracked performer.
func TestWallToLightCrossfade(t *testing.T) {
	// Build the scene with the performer tracked at the landing point.
	sc := newHandoffScene(t, s4wave_timeline_sacn.NewLoopbackTransport(1))
	sc.live.Apply(performerPose(performerStart))
	canvas := sc.renderer.Wall().NewCanvas()

	// Render the orb on the wall at the start while the light stays dark.
	hits := sc.renderer.RenderAt(canvas, 0)
	assert.Equal(t, hits[0].Coverage, 1.0)
	assert.Assert(t, hits[0].Pixel.Inside)
	assert.Assert(t, litPixels(canvas) > 100)
	out := sc.bridge.Solve(0, true)[0]
	assert.Equal(t, out.State.Dimmer, 0.0)
	assert.Assert(t, RayDistance(fixturePos, BeamDirection(out.Orientation, out.State.PanDeg, out.State.TiltDeg), wallCenter) < 1e-9)

	// Share the orb between wall and light while it leaves the wall plane.
	var sawShared bool
	for timeNs := uint64(0); timeNs <= 2e8; timeNs += 1e7 {
		hits = sc.renderer.RenderAt(canvas, timeNs)
		out = sc.bridge.Solve(timeNs, true)[0]
		assert.Assert(t, math.Abs(hits[0].Coverage+out.State.Dimmer-1) < 1e-12, "t=%d coverage %v dimmer %v", timeNs, hits[0].Coverage, out.State.Dimmer)
		if hits[0].Coverage > 0.1 && hits[0].Coverage < 0.9 {
			sawShared = true
			assert.Assert(t, litPixels(canvas) > 0)
		}
	}
	assert.Assert(t, sawShared)

	// Land the beam on the moved performer at the clip end and after it.
	moved := s4wave_timeline_safety.Vec3{X: -0.5, Y: 1.6, Z: 3.5}
	sc.live.Apply(performerPose(moved))
	for _, timeNs := range []uint64{1e9, 3e9} {
		hits = sc.renderer.RenderAt(canvas, timeNs)
		out = sc.bridge.Solve(timeNs, true)[0]
		assert.Equal(t, hits[0].Coverage, 0.0)
		assert.Equal(t, litPixels(canvas), 0)
		assert.Equal(t, out.State.Dimmer, 1.0)
		assert.Assert(t, RayDistance(fixturePos, BeamDirection(out.Orientation, out.State.PanDeg, out.State.TiltDeg), moved) < 1e-9)
	}

	// Keep the light dark but pre-positioned when the runner is not showing.
	out = sc.bridge.Solve(3e9, false)[0]
	assert.Equal(t, out.State.Dimmer, 0.0)
	assert.Assert(t, RayDistance(fixturePos, BeamDirection(out.Orientation, out.State.PanDeg, out.State.TiltDeg), moved) < 1e-9)
}

// countingSink records the lit pixel count of each presented wall frame.
type countingSink struct {
	// frames counts presented frames.
	frames atomic.Int64
	// lit is the lit pixel count of the newest frame.
	lit atomic.Int64
}

// PresentFrame records the frame's lit pixel count.
func (s *countingSink) PresentFrame(_ context.Context, canvas *image.RGBA, _ uint64) error {
	s.lit.Store(int64(litPixels(canvas)))
	s.frames.Add(1)
	return nil
}

// sacnReceiver decodes the moving head's state from E1.31 packets on a UDP
// socket.
type sacnReceiver struct {
	// conn is the receiving socket.
	conn net.PacketConn
	// profile decodes the fixture slots.
	profile *FixtureProfile
	// buf is the packet read buffer.
	buf []byte
}

// waitState reads packets until one carries a fixture state matching cond,
// returning that state and its arrival time.
func (r *sacnReceiver) waitState(t *testing.T, timeout time.Duration, desc string, cond func(FixtureState) bool) (FixtureState, time.Time) {
	// Read until the deadline, decoding the fixture slots of each packet.
	t.Helper()
	assert.NilError(t, r.conn.SetReadDeadline(time.Now().Add(timeout)))
	for {
		n, _, err := r.conn.ReadFrom(r.buf)
		if err != nil {
			t.Fatalf("waiting for %s: %v", desc, err)
		}
		at := time.Now()
		var pkt s4wave_timeline_sacn.DataPacket
		assert.NilError(t, pkt.UnmarshalBinary(r.buf[:n]))
		if pkt.Universe != fixtureUniverse {
			continue
		}
		st := r.profile.Decode(pkt.Slots[fixtureAddress-1:])
		if cond(st) {
			return st, at
		}
	}
}

// aimedAt reports whether st points the moving head within tolM of p after
// DMX quantization.
func aimedAt(st FixtureState, p s4wave_timeline_safety.Vec3, tolM float64) bool {
	return RayDistance(fixturePos, BeamDirection(s4wave_timeline_safety.IdentityQuat(), st.PanDeg, st.TiltDeg), p) < tolM
}

// TestTrackedHandoffLatency runs a live TimelineRun over track/clock pipes,
// renders the orb on the wall, hands it to the moving head over real sACN
// UDP on 127.0.0.1, and verifies the beam follows the tracked performer with
// tracking-to-light latency under 50 ms.
func TestTrackedHandoffLatency(t *testing.T) {
	// Listen for sACN and build the scene sending to that socket.
	rx, err := net.ListenPacket("udp4", "127.0.0.1:0")
	assert.NilError(t, err)
	defer rx.Close()
	tx, err := s4wave_timeline_sacn.ListenUDPTransport(rx.LocalAddr().String())
	assert.NilError(t, err)
	defer tx.Close()
	sc := newHandoffScene(t, tx)
	recv := &sacnReceiver{conn: rx, profile: sc.profile, buf: make([]byte, 1500)}

	// Arm the run and serve track/clock to the wall and the bridge.
	ctx, cancel := context.WithCancel(t.Context())
	run := s4wave_timeline_runner.NewTimelineRun(sc.tl)
	assert.NilError(t, run.Arm())
	wallSrv, wallCli := net.Pipe()
	lightSrv, lightCli := net.Pipe()
	done := make(chan struct{}, 4)
	for _, srv := range []net.Conn{wallSrv, lightSrv} {
		go func() {
			_ = s4wave_timeline_runner.ServeClockSyncStream(ctx, srv, run, nil)
			done <- struct{}{}
		}()
	}

	// Run the wall and the bridge, with the bridge following performer poses.
	poses := s4wave_posetrack.NewSource(s4wave_posetrack.KeyframeInterval)
	poses.Publish(performerPose(performerStart))
	sink := &countingSink{}
	go func() {
		_ = sc.renderer.Run(ctx, wallCli, nil, 5*time.Millisecond, sink)
		done <- struct{}{}
	}()
	go func() {
		_ = sc.bridge.Run(ctx, lightCli, poses, 5*time.Millisecond)
		done <- struct{}{}
	}()
	defer func() {
		// Cancel the loops, close their pipes and pose source, and wait for them.
		cancel()
		for _, c := range []net.Conn{wallSrv, wallCli, lightSrv, lightCli} {
			_ = c.Close()
		}
		_ = poses.Close()
		for range 4 {
			<-done
		}
	}()

	// Start the show: the orb lights the wall and the light stays dark on it.
	assert.NilError(t, run.Start())
	_, err = run.Advance(0)
	assert.NilError(t, err)
	recv.waitState(t, 2*time.Second, "dark light aimed at the wall", func(st FixtureState) bool {
		return st.Dimmer == 0 && aimedAt(st, wallCenter, 0.02)
	})
	waitFor(t, 2*time.Second, "orb on the wall", func() bool { return sink.lit.Load() > 100 })

	// Land the orb: the wall goes dark and the light takes it on the performer.
	_, err = run.Advance(12e8)
	assert.NilError(t, err)
	recv.waitState(t, 2*time.Second, "full light on the performer", func(st FixtureState) bool {
		return st.Dimmer == 1 && aimedAt(st, performerStart, 0.02)
	})
	waitFor(t, 2*time.Second, "dark wall", func() bool { return sink.lit.Load() == 0 })

	// Move the tracked performer and time each move until the beam follows.
	var worst time.Duration
	for i := range 20 {
		angle := float64(i) * 2 * math.Pi / 20
		target := performerStart.Add(s4wave_timeline_safety.Vec3{X: 0.8 * math.Cos(angle), Z: 0.8 * math.Sin(angle)})
		publishedAt := time.Now()
		poses.Publish(performerPose(target))
		_, arrivedAt := recv.waitState(t, time.Second, "beam on the moved performer", func(st FixtureState) bool {
			return st.Dimmer == 1 && aimedAt(st, target, 0.02)
		})
		latency := arrivedAt.Sub(publishedAt)
		worst = max(worst, latency)
		assert.Assert(t, latency < 50*time.Millisecond, "move %d tracking-to-light latency %v", i, latency)
	}
	t.Logf("worst tracking-to-light latency over 20 moves: %v", worst)
}

// waitFor polls cond every 5 ms until it returns true or timeout expires.
func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	// Poll cond on a ticker until the deadline.
	t.Helper()
	//gostyle:timer external
	deadline := time.After(timeout)
	//gostyle:timer external
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for !cond() {
		select {
		case <-deadline:
			t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
		case <-ticker.C:
		}
	}
}
