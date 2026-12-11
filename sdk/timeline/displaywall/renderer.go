package s4wave_timeline_displaywall

import (
	"context"
	"image"
	"io"
	"math"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// DefaultFrameInterval is the default render period (about 60 Hz).
const DefaultFrameInterval = 16 * time.Millisecond

// FrameSink presents rendered wall canvases, such as a local display output
// or an encoder. The canvas is reused for the next frame, so the sink copies
// or finishes with it before PresentFrame returns.
type FrameSink interface {
	// PresentFrame presents canvas rendered at timelineNs.
	PresentFrame(ctx context.Context, canvas *image.RGBA, timelineNs uint64) error
}

// CueHit reports where one cue landed during a render.
type CueHit struct {
	// TrackID is the cue's spatial track ID.
	TrackID string
	// Position is the cue's evaluated 3D world position.
	Position s4wave_timeline_safety.Vec3
	// Pixel locates the position on the canvas.
	Pixel PixelHit
	// Coverage is the share of the cue the wall rendered, from 0 to 1.
	Coverage float64
}

// RendererConfig configures a display-wall Renderer.
type RendererConfig struct {
	// Timeline supplies the spatial tracks the cues render.
	Timeline *s4wave_timeline.Timeline
	// Wall is the wall at its SpatialFrame placement.
	Wall *Wall
	// FrameKey is the wall's SpatialFrame key; a live pose of it on track/pose
	// moves the wall.
	FrameKey string
	// Cues are the spatial tracks rendered on the wall.
	Cues []*WallCue
	// Live supplies live SpatialFrame poses. Nil builds a private registry.
	Live *s4wave_posetrack.Live
	// FrameInterval is the render period. Zero uses DefaultFrameInterval.
	FrameInterval time.Duration
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
}

// wallCue is a cue resolved against its spatial track.
type wallCue struct {
	// track is the cue's spatial track.
	track *s4wave_timeline.Track
	// radius is the field radius in meters.
	radius float64
	// rgb is the color scaled by intensity, in 0-255 units.
	rgb [3]float64
}

// Renderer evaluates a Timeline's spatial trajectory cues at the track/clock
// playhead and renders them as radial fields on a Wall's pixel canvas.
type Renderer struct {
	// base is the wall at its configured placement.
	base *Wall
	// frameKey is the wall's SpatialFrame key.
	frameKey string
	// cues are the resolved cues in configuration order.
	cues []wallCue
	// live holds live SpatialFrame poses.
	live *s4wave_posetrack.Live
	// livePos adapts live for spatial track evaluation.
	livePos s4wave_timeline_safety.LivePositionFunc
	// interval is the render period.
	interval time.Duration
	// nowFunc reads the local clock.
	nowFunc func() int64

	// timelineNs is the newest track/clock playhead.
	timelineNs atomic.Uint64
	// showing reports whether the runner state shows cues.
	showing atomic.Bool
}

// NewRenderer resolves cfg's cues against its Timeline and builds a Renderer.
func NewRenderer(cfg RendererConfig) (*Renderer, error) {
	// Require a wall and resolve the live registry and clock.
	if cfg.Wall == nil {
		return nil, errors.New("display wall renderer requires a wall")
	}
	live := cfg.Live
	if live == nil {
		live = s4wave_posetrack.NewLive()
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixNano() }
	}

	// Resolve each cue to its spatial track.
	cues := make([]wallCue, 0, len(cfg.Cues))
	for _, cue := range cfg.Cues {
		wc, err := resolveCue(cfg.Timeline, cue)
		if err != nil {
			return nil, err
		}
		cues = append(cues, wc)
	}

	return &Renderer{
		base:     cfg.Wall,
		frameKey: cfg.FrameKey,
		cues:     cues,
		live:     live,
		livePos:  s4wave_timeline_safety.LivePositions(live),
		interval: cmpOr(cfg.FrameInterval, DefaultFrameInterval),
		nowFunc:  nowFn,
	}, nil
}

// resolveCue validates cue and binds it to its spatial track on tl.
func resolveCue(tl *s4wave_timeline.Timeline, cue *WallCue) (wallCue, error) {
	// Validate the cue and find its spatial track.
	if err := cue.Validate(); err != nil {
		return wallCue{}, err
	}
	var trk *s4wave_timeline.Track
	for _, t := range tl.GetTracks() {
		if t.GetId() == cue.GetTrackId() && t.GetKind() == s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL {
			trk = t
		}
	}
	if trk == nil {
		return wallCue{}, errors.Errorf("display wall cue: spatial track %q not found", cue.GetTrackId())
	}

	// Default the radius, color, and intensity, then premultiply the color.
	intensity := cmpOr(cue.GetIntensity(), 1)
	r, g, b := 1.0, 1.0, 1.0
	if c := cue.GetColor(); c.SizeVT() != 0 {
		r, g, b = c.GetR(), c.GetG(), c.GetB()
	}
	return wallCue{
		track:  trk,
		radius: cmpOr(cue.GetRadiusM(), DefaultCueRadiusM),
		rgb:    [3]float64{r * intensity * 255, g * intensity * 255, b * intensity * 255},
	}, nil
}

// Live returns the live SpatialFrame pose registry.
func (r *Renderer) Live() *s4wave_posetrack.Live {
	return r.live
}

// Wall returns the wall at its live placement when its SpatialFrame has a
// live pose, or at its configured placement.
func (r *Renderer) Wall() *Wall {
	pose := r.live.Pose(r.frameKey)
	if r.frameKey == "" || pose.GetTransform().SizeVT() == 0 {
		return r.base
	}
	return r.base.WithPlacement(
		s4wave_timeline_safety.Vec3FromProto(pose.GetTransform().GetPosition()),
		s4wave_timeline_safety.QuatFromProto(pose.GetTransform().GetOrientation()),
	)
}

// Coverage returns the live wall's share of a cue at world position p, so a
// Renderer can serve as a spatial lighting Surface.
func (r *Renderer) Coverage(p s4wave_timeline_safety.Vec3) float64 {
	return r.Wall().Coverage(p)
}

// ApplyClockSample records the track/clock playhead and whether the runner
// state shows cues (running, simulating, or holding).
func (r *Renderer) ApplyClockSample(sample s4wave_timeline_runner.ClockSyncSample) {
	r.timelineNs.Store(sample.TimelineNs)
	switch sample.RunState {
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		r.showing.Store(true)
	default:
		r.showing.Store(false)
	}
}

// Render renders the cues at the newest playhead into canvas, or clears it
// when the runner state hides cues, and returns the playhead it used.
func (r *Renderer) Render(canvas *image.RGBA) (uint64, []CueHit) {
	// Clear the canvas when the runner is not showing cues.
	timeNs := r.timelineNs.Load()
	if !r.showing.Load() {
		clear(canvas.Pix)
		return timeNs, nil
	}
	return timeNs, r.RenderAt(canvas, timeNs)
}

// RenderAt clears canvas and renders every cue at timeNs. Each cue's field is
// evaluated in 3D around its trajectory position, projected along the wall
// normal, and scaled by the wall's Coverage of that position, so the cue fades
// out as it leaves the wall and lighting takes it over.
func (r *Renderer) RenderAt(canvas *image.RGBA, timeNs uint64) []CueHit {
	// Clear the canvas and resolve the wall placement once for the frame.
	clear(canvas.Pix)
	wall := r.Wall()
	hits := make([]CueHit, 0, len(r.cues))

	// Evaluate and draw each cue whose trajectory is active.
	for _, cue := range r.cues {
		sample, ok := s4wave_timeline_safety.EvaluateTrackLive(cue.track, timeNs, r.livePos)
		if !ok {
			continue
		}
		hit := CueHit{
			TrackID:  cue.track.GetId(),
			Position: sample.Position,
			Pixel:    wall.Locate(sample.Position),
			Coverage: wall.Coverage(sample.Position),
		}
		if hit.Coverage > 0 {
			drawField(canvas, wall, cue, hit)
		}
		hits = append(hits, hit)
	}
	return hits
}

// drawField adds the cue's radial field around hit to the canvas pixels the
// field reaches, saturating each channel.
func drawField(canvas *image.RGBA, wall *Wall, cue wallCue, hit CueHit) {
	// Bound the field to the pixels inside its radius.
	rx, ry := cue.radius/wall.pitchX, cue.radius/wall.pitchY
	bounds := image.Rect(
		int(math.Floor(hit.Pixel.X-rx)), int(math.Floor(hit.Pixel.Y-ry)),
		int(math.Ceil(hit.Pixel.X+rx))+1, int(math.Ceil(hit.Pixel.Y+ry))+1,
	).Intersect(canvas.Rect)

	// Add the smooth field falloff at each pixel center.
	r2 := cue.radius * cue.radius
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		dy := (float64(y) + 0.5 - hit.Pixel.Y) * wall.pitchY
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			dx := (float64(x) + 0.5 - hit.Pixel.X) * wall.pitchX
			d2 := dx*dx + dy*dy
			if d2 >= r2 {
				continue
			}
			f := 1 - d2/r2
			addPixel(canvas, x, y, cue.rgb, f*f*hit.Coverage)
		}
	}
}

// addPixel adds weight times rgb to canvas pixel x, y with saturation and an
// opaque alpha.
func addPixel(canvas *image.RGBA, x, y int, rgb [3]float64, weight float64) {
	i := canvas.PixOffset(x, y)
	for c := range 3 {
		canvas.Pix[i+c] = byte(min(float64(canvas.Pix[i+c])+rgb[c]*weight, 255))
	}
	canvas.Pix[i+3] = 255
}

// Run follows clockRW on track/clock and poseSrc on track/pose, and presents
// a frame to sink every frame interval until ctx is canceled. A nil clockRW
// or poseSrc leaves that input unconnected.
func (r *Renderer) Run(ctx context.Context, clockRW io.ReadWriter, poseSrc *s4wave_posetrack.Source, probeInterval time.Duration, sink FrameSink) error {
	// Start the track/clock and track/pose followers.
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if clockRW != nil {
		go func() {
			_ = s4wave_timeline_runner.FollowClock(subCtx, clockRW, cmpOr(probeInterval, r.interval), r.nowFunc, r.ApplyClockSample)
		}()
	}
	if poseSrc != nil {
		go func() {
			_ = r.live.Follow(subCtx, poseSrc, nil)
		}()
	}

	// Allocate the canvas reused by every frame.
	canvas := r.base.NewCanvas()

	// Render and present a frame on each tick until ctx is canceled.
	//gostyle:timer external
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
		}
		timeNs, _ := r.Render(canvas)
		if err := sink.PresentFrame(ctx, canvas, timeNs); err != nil {
			return errors.Wrap(err, "present display wall frame")
		}
	}
}

// cmpOr returns v when it is positive, else fallback.
func cmpOr[T int64 | float64 | time.Duration](v, fallback T) T {
	if v > 0 {
		return v
	}
	return fallback
}
