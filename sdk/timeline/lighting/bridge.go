package s4wave_timeline_lighting

import (
	"context"
	"io"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_sacn "github.com/s4wave/spacewave/sdk/timeline/sacn"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// DefaultRefreshInterval is the default keep-alive refresh period (40 Hz).
const DefaultRefreshInterval = 25 * time.Millisecond

// Surface is a pixel surface that renders spatial cues near it, such as a
// display wall. Coverage reports the share of a cue at p the surface renders,
// from 0 to 1; the bridge lights the remainder.
type Surface interface {
	// Coverage returns the surface's share of a cue at world position p.
	Coverage(p s4wave_timeline_safety.Vec3) float64
}

// BridgeConfig configures a spatial-lighting Bridge.
type BridgeConfig struct {
	// Timeline supplies the spatial tracks the fixtures follow.
	Timeline *s4wave_timeline.Timeline
	// Patch lists the driven fixtures.
	Patch *Patch
	// Sender emits the DMX512 universes as sACN.
	Sender *s4wave_timeline_sacn.Sender
	// FramePoses are the fixtures' SpatialFrame placements by frame key. A
	// live pose of the same frame overrides its placement.
	FramePoses map[string]*s4wave_scene.Transform
	// Surfaces are the pixel surfaces sharing cues with the fixtures.
	Surfaces []Surface
	// Live supplies live SpatialFrame poses. Nil builds a private registry.
	Live *s4wave_posetrack.Live
	// RefreshInterval is the keep-alive refresh period. Zero uses
	// DefaultRefreshInterval.
	RefreshInterval time.Duration
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
}

// FixtureOutput is one fixture's solved output for a frame.
type FixtureOutput struct {
	// FrameKey is the fixture's SpatialFrame key.
	FrameKey string
	// Universe is the fixture's sACN universe.
	Universe uint16
	// Address is the fixture's 1-based start slot.
	Address uint32
	// Position is the fixture's world position.
	Position s4wave_timeline_safety.Vec3
	// Orientation is the fixture's world orientation.
	Orientation s4wave_timeline_safety.Quat
	// Target is the evaluated cue position the fixture aims at.
	Target s4wave_timeline_safety.Vec3
	// HasTarget reports whether the followed track had a position.
	HasTarget bool
	// Coverage is the largest share of the target a surface renders.
	Coverage float64
	// State is the solved attribute state.
	State FixtureState
}

// fixture is a patched fixture resolved against its track and placement.
type fixture struct {
	// patch is the fixture's patch entry.
	patch *FixturePatch
	// universe is the fixture's sACN universe.
	universe uint16
	// profile is the fixture's resolved slot profile.
	profile *FixtureProfile
	// track is the followed spatial track.
	track *s4wave_timeline.Track
	// placement is the configured placement, or nil without one.
	placement *s4wave_scene.Transform
	// rgb is the beam color.
	rgb [3]float64
	// intensity scales the dimmer.
	intensity float64
	// last is the most recent aim, held while the track has no position.
	last FixtureState
}

// Bridge aims patched fixtures at Timeline spatial tracks and emits their
// DMX512 universes as sACN. A fixture's dimmer carries the share of its cue
// that no Surface renders, so a cue crossfades from a display wall onto the
// lights as it leaves the wall.
type Bridge struct {
	// fixtures are the resolved fixtures in patch order.
	fixtures []*fixture
	// sender emits the universes.
	sender *s4wave_timeline_sacn.Sender
	// surfaces share cues with the fixtures.
	surfaces []Surface
	// live holds live SpatialFrame poses.
	live *s4wave_posetrack.Live
	// livePos adapts live for spatial track evaluation.
	livePos s4wave_timeline_safety.LivePositionFunc
	// refresh is the keep-alive refresh period.
	refresh time.Duration
	// nowFunc reads the local clock.
	nowFunc func() int64

	// timelineNs is the newest track/clock playhead.
	timelineNs atomic.Uint64
	// showing reports whether the runner state lights cues.
	showing atomic.Bool

	// mtx serializes solving and emission.
	mtx sync.Mutex
	// universes are the DMX512 slot buffers by universe.
	universes map[uint16][]byte
	// order lists the universes in ascending order.
	order []uint16
}

// NewBridge validates cfg's patch against its Timeline and builds a Bridge.
func NewBridge(cfg BridgeConfig) (*Bridge, error) {
	// Require a sender and validate the patch.
	if cfg.Sender == nil {
		return nil, errors.New("spatial lighting bridge requires an sACN sender")
	}
	if err := cfg.Patch.Validate(); err != nil {
		return nil, err
	}

	// Resolve each fixture and allocate its universe buffer.
	universes := make(map[uint16][]byte)
	fixtures := make([]*fixture, 0, len(cfg.Patch.GetFixtures()))
	for _, fp := range cfg.Patch.GetFixtures() {
		fx, err := resolveFixture(cfg.Timeline, fp, cfg.FramePoses[fp.GetFrameKey()])
		if err != nil {
			return nil, err
		}
		fixtures = append(fixtures, fx)
		if _, ok := universes[fx.universe]; !ok {
			universes[fx.universe] = make([]byte, s4wave_timeline.DMXUniverseSize)
		}
	}

	// Default the live registry, refresh period, and clock.
	live := cfg.Live
	if live == nil {
		live = s4wave_posetrack.NewLive()
	}
	refresh := cfg.RefreshInterval
	if refresh <= 0 {
		refresh = DefaultRefreshInterval
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = s4wave_timeline_runner.DefaultClock
	}

	return &Bridge{
		fixtures:  fixtures,
		sender:    cfg.Sender,
		surfaces:  cfg.Surfaces,
		live:      live,
		livePos:   s4wave_timeline_safety.LivePositions(live),
		refresh:   refresh,
		nowFunc:   nowFn,
		universes: universes,
		order:     slices.Sorted(maps.Keys(universes)),
	}, nil
}

// resolveFixture binds fp to its spatial track on tl and its placement.
func resolveFixture(tl *s4wave_timeline.Timeline, fp *FixturePatch, placement *s4wave_scene.Transform) (*fixture, error) {
	// Find the followed spatial track.
	var trk *s4wave_timeline.Track
	for _, t := range tl.GetTracks() {
		if t.GetId() == fp.GetTrackId() && t.GetKind() == s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL {
			trk = t
		}
	}
	if trk == nil {
		return nil, errors.Errorf("fixture %q: spatial track %q not found", fp.GetFrameKey(), fp.GetTrackId())
	}

	// Default the color and intensity.
	rgb := [3]float64{1, 1, 1}
	if c := fp.GetColor(); c.SizeVT() != 0 {
		rgb = [3]float64{c.GetR(), c.GetG(), c.GetB()}
	}
	intensity := fp.GetIntensity()
	if intensity == 0 {
		intensity = 1
	}
	return &fixture{
		patch:     fp,
		universe:  uint16(fp.GetUniverse()), //nolint:gosec // patch validation caps the universe at 63999.
		profile:   fp.ResolvedProfile(),
		track:     trk,
		placement: placement,
		rgb:       rgb,
		intensity: intensity,
	}, nil
}

// Live returns the live SpatialFrame pose registry.
func (b *Bridge) Live() *s4wave_posetrack.Live {
	return b.live
}

// ApplyClockSample records the track/clock playhead and whether the runner
// state lights cues (running, simulating, or holding).
func (b *Bridge) ApplyClockSample(sample s4wave_timeline_runner.ClockSyncSample) {
	b.timelineNs.Store(sample.TimelineNs)
	switch sample.RunState {
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		b.showing.Store(true)
	default:
		b.showing.Store(false)
	}
}

// Solve computes every fixture's output at timeNs without emitting it. When
// showing is false the fixtures stay dark but still pre-position on their
// targets.
func (b *Bridge) Solve(timeNs uint64, showing bool) []FixtureOutput {
	b.mtx.Lock()
	defer b.mtx.Unlock()
	return b.solveLocked(timeNs, showing)
}

// solveLocked computes every fixture's output at timeNs; mtx must be held.
func (b *Bridge) solveLocked(timeNs uint64, showing bool) []FixtureOutput {
	outs := make([]FixtureOutput, 0, len(b.fixtures))
	for _, fx := range b.fixtures {
		outs = append(outs, b.solveFixtureLocked(fx, timeNs, showing))
	}
	return outs
}

// solveFixtureLocked aims fx at its track position at timeNs and derives its
// dimmer from the surfaces' coverage; mtx must be held.
func (b *Bridge) solveFixtureLocked(fx *fixture, timeNs uint64, showing bool) FixtureOutput {
	// Resolve the fixture placement, preferring a live pose.
	out := FixtureOutput{
		FrameKey: fx.patch.GetFrameKey(),
		Universe: fx.universe,
		Address:  fx.patch.GetAddress(),
	}
	placement := fx.placement
	if pose := b.live.Pose(out.FrameKey); pose.GetTransform().SizeVT() != 0 {
		placement = pose.GetTransform()
	}
	out.Position = s4wave_timeline_safety.Vec3FromProto(placement.GetPosition())
	out.Orientation = s4wave_timeline_safety.QuatFromProto(placement.GetOrientation())

	// Aim at the track position, holding the previous aim without one.
	st := FixtureState{PanDeg: fx.last.PanDeg, TiltDeg: fx.last.TiltDeg, R: fx.rgb[0], G: fx.rgb[1], B: fx.rgb[2]}
	sample, ok := s4wave_timeline_safety.EvaluateTrackLive(fx.track, timeNs, b.livePos)
	if ok && placement != nil {
		out.Target, out.HasTarget = sample.Position, true
		st.PanDeg, st.TiltDeg = Aim(out.Position, out.Orientation, out.Target)
	}

	// Light the share of the cue no surface renders.
	if out.HasTarget {
		for _, s := range b.surfaces {
			out.Coverage = max(out.Coverage, clamp01(s.Coverage(out.Target)))
		}
		if showing {
			st.Dimmer = fx.intensity * (1 - out.Coverage)
		}
	}
	fx.last, out.State = st, st
	return out
}

// Emit solves every fixture at the newest playhead and sends each universe.
func (b *Bridge) Emit(ctx context.Context) ([]FixtureOutput, error) {
	// Solve and encode the fixtures into their universes.
	b.mtx.Lock()
	defer b.mtx.Unlock()
	outs := b.solveLocked(b.timelineNs.Load(), b.showing.Load())
	for i, fx := range b.fixtures {
		slots := b.universes[outs[i].Universe][outs[i].Address-1:]
		fx.profile.Encode(slots, outs[i].State)
	}

	// Send every universe in ascending order.
	for _, u := range b.order {
		if err := b.sender.Send(ctx, u, b.universes[u], 0); err != nil {
			return outs, errors.Wrapf(err, "send sacn universe %d", u)
		}
	}
	return outs, nil
}

// Run follows clockRW on track/clock and poseSrc on track/pose, emitting at
// once on every clock sample and live pose change and every refresh period
// otherwise, until ctx is canceled or an input or emission fails. A nil
// clockRW or poseSrc leaves that input unconnected.
func (b *Bridge) Run(ctx context.Context, clockRW io.ReadWriter, poseSrc *s4wave_posetrack.Source, probeInterval time.Duration) error {
	// Collect the first failure from the input followers.
	subCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	emit := func() {
		if _, err := b.Emit(subCtx); err != nil {
			cancel(err)
		}
	}

	// Start the track/clock and track/pose followers.
	if clockRW != nil {
		if probeInterval <= 0 {
			probeInterval = b.refresh
		}
		go func() {
			err := s4wave_timeline_runner.FollowClock(subCtx, clockRW, probeInterval, b.nowFunc, func(s s4wave_timeline_runner.ClockSyncSample) {
				b.ApplyClockSample(s)
				emit()
			})
			cancel(errors.Wrap(err, "follow track/clock"))
		}()
	}
	if poseSrc != nil {
		go func() {
			_ = b.live.Follow(subCtx, poseSrc, func([]*s4wave_posetrack.Pose) { emit() })
		}()
	}

	// Refresh every universe on each tick until canceled.
	//gostyle:timer external
	ticker := time.NewTicker(b.refresh)
	defer ticker.Stop()
	for {
		select {
		case <-subCtx.Done():
			return context.Cause(subCtx)
		case <-ticker.C:
		}
		emit()
	}
}
