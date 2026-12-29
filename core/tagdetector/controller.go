// Package core_tagdetector runs AprilTag detector nodes: each finds the
// Space's tags in a camera's pictures and serves the poses of the
// SpatialFrames its node moves.
package core_tagdetector

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/media/apriltag"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	track_server "github.com/s4wave/spacewave/media/track/server"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "spacewave/scene/tag-detector"

const (
	// retryDelay is how long the detector waits before subscribing to the
	// camera again after its track ends or fails.
	retryDelay = time.Second
	// pictureWindow keeps one picture in flight, since each JPEG picture is
	// a keyframe and the detector wants the newest.
	pictureWindow = 1
	// poseWindow leaves room for pose deltas behind a keyframe in flight.
	poseWindow = 4
)

// Controller runs one detector node. It serves the pose track for as long as
// it runs, follows the Space's layout through World changes, and turns each
// picture from the connected camera into poses.
type Controller struct {
	// le is the logger.
	le *logrus.Entry
	// b is the Session bus serving the track and reaching the World.
	b bus.Bus
	// conf is the config.
	conf *s4wave_tagdetector.Config
	// engine is the World engine holding the Flowgraph and the Scene.
	engine *world.BusEngine
	// layout is the newest layout, or nil before the first read.
	layout atomic.Pointer[layout]
}

// NewController constructs a detector controller.
func NewController(le *logrus.Entry, b bus.Bus, conf *s4wave_tagdetector.Config) *Controller {
	return &Controller{le: le, b: b, conf: conf, engine: world.NewBusEngine(nil, b, conf.GetEngineId())}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "AprilTag detector controller")
}

// Execute serves the pose track, follows the layout, and detects tags in the
// camera's pictures until ctx ends or one of them fails.
func (c *Controller) Execute(ctx context.Context) error {
	// Bind the World engine to the controller context.
	c.engine.SetContext(ctx)
	ws := world.NewEngineWorldState(c.engine, true)
	poses := posetrack.NewSource(posetrack.KeyframeInterval)
	defer poses.Close()

	// Serve the poses to every reader of the Space, watch and detect together.
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		admit := transport.SpaceReaders(c.conf.GetSpaceId())
		return track_server.Serve(ctx, c.le, c.b, admit, protocol.ID(c.conf.GetProtocolId()), poses, poseWindow, nil)
	})
	g.Go(func() error { return c.watchLayout(ctx, ws) })
	if c.conf.GetInput().SizeVT() != 0 {
		g.Go(func() error { return c.detect(ctx, poses) })
	}
	return g.Wait()
}

// watchLayout reads the layout, stores it, and reads it again after each
// World change to what it read.
func (c *Controller) watchLayout(ctx context.Context, ws world.WorldState) error {
	for {
		set, seqno, err := c.readLayout(ctx)
		if err != nil {
			return err
		}
		if _, err := set.WaitChange(ctx, ws, seqno); err != nil {
			return err
		}
	}
}

// readLayout reads and stores the layout in one read transaction, and returns
// the reads and the seqno they observed.
func (c *Controller) readLayout(ctx context.Context) (*world.ReadSet, uint64, error) {
	// Open a read transaction and record its reads.
	tx, err := c.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Discard()
	seqno, err := tx.GetSeqno(ctx)
	if err != nil {
		return nil, 0, err
	}
	set := world.NewReadSet()

	// Read the layout and publish it to the detection loop.
	l, err := readLayout(ctx, c.le, set.Track(tx), c.conf.GetFlowgraphKey(), c.conf.GetNodeId())
	if err != nil {
		return nil, 0, err
	}
	c.le.WithFields(logrus.Fields{
		"anchors": len(l.anchors),
		"cameras": len(l.cameras),
		"tags":    len(l.tags),
		"seqno":   seqno,
	}).Info("read the tag layout")
	c.layout.Store(l)
	return set, seqno, nil
}

// detect subscribes to the camera's pictures and publishes the poses of
// each, subscribing again after the track ends or fails.
func (c *Controller) detect(ctx context.Context, poses *posetrack.Source) error {
	// Address the camera's track.
	in := c.conf.GetInput()
	local, err := peer.IDB58Decode(c.conf.GetLocalPeerId())
	if err != nil {
		return err
	}
	remote, err := peer.IDB58Decode(in.GetRemotePeerId())
	if err != nil {
		return err
	}

	// Load the detector once for the controller's run.
	det, err := apriltag.NewDetector(ctx, c.conf.GetDecimate())
	if err != nil {
		return err
	}
	defer det.Close(context.WithoutCancel(ctx))
	p := &pictureDetector{le: c.le, det: det, poses: poses, layout: &c.layout, cam: apriltag.Camera{
		Fx: c.conf.GetCamera().GetFx(),
		Fy: c.conf.GetCamera().GetFy(),
		Cx: c.conf.GetCamera().GetCx(),
		Cy: c.conf.GetCamera().GetCy(),
	}}

	// Hold one subscription at a time, each with its own group state.
	for {
		p.reset()
		err := track_client.Subscribe(ctx, c.b, local, remote, protocol.ID(in.GetProtocolId()), pictureWindow,
			func(stream.Stream) error { return nil },
			func(packet *track.Packet) error { return p.handle(ctx, packet) })
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		c.le.WithError(err).Debug("camera track ended, subscribing again")
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return context.Cause(ctx)
		case <-timer.C:
		}
	}
}

// pictureOutcome is what became of one picture.
type pictureOutcome int

const (
	// pictureNone is the outcome before the first picture.
	pictureNone pictureOutcome = iota
	// pictureNoLayout skips a picture before the first layout read.
	pictureNoLayout
	// pictureNotJPEG skips a picture in a codec the detector cannot read.
	pictureNotJPEG
	// pictureUndecodable skips a JPEG picture that did not decode.
	pictureUndecodable
	// pictureNoLuma skips a decoded picture with no luma plane.
	pictureNoLuma
	// pictureNoPose detected no placed tag that implies a pose.
	pictureNoPose
	// picturePosed published the poses the picture implies.
	picturePosed
)

// String names the outcome for the log.
func (o pictureOutcome) String() string {
	switch o {
	case pictureNoLayout:
		return "skipping pictures until the layout is read"
	case pictureNotJPEG:
		return "skipping pictures that are not JPEG"
	case pictureUndecodable:
		return "skipping pictures that do not decode"
	case pictureNoLuma:
		return "skipping pictures with no luma plane"
	case pictureNoPose:
		return "seeing no placed tag that implies a pose"
	case picturePosed:
		return "publishing poses"
	case pictureNone:
		return "waiting for a picture"
	default:
		return "unknown picture outcome"
	}
}

// pictureDetector turns the pictures of one subscription into poses.
type pictureDetector struct {
	// le logs each change of outcome.
	le *logrus.Entry
	// outcome is the latest picture's outcome.
	outcome pictureOutcome
	// count is the number of pictures in a row with outcome.
	count int
	// det finds the tags.
	det *apriltag.Detector
	// poses receives each picture's poses.
	poses *posetrack.Source
	// layout is the controller's newest layout.
	layout *atomic.Pointer[layout]
	// cam is the camera model.
	cam apriltag.Camera
	// pictures tracks the subscription's groups.
	pictures frametrack.Pictures
	// codec is the codec of the current group.
	codec frametrack.Codec
	// gray holds a picture's luma rows packed, when the decoder pads them.
	gray []byte
}

// reset forgets the previous subscription's groups.
func (p *pictureDetector) reset() {
	p.pictures, p.codec = frametrack.Pictures{}, frametrack.Codec(0)
}

// record counts a picture's outcome, and logs when it differs from the
// previous picture's, with how many pictures in a row had the previous one.
func (p *pictureDetector) record(outcome pictureOutcome) {
	if outcome == p.outcome {
		p.count++
		return
	}
	p.le.WithFields(logrus.Fields{
		"previous":          p.outcome.String(),
		"previous-pictures": p.count,
	}).Info(outcome.String())
	p.outcome, p.count = outcome, 1
}

// handle detects the tags in one picture and publishes the poses they imply.
// It skips a picture it cannot read, such as an H.264 one, since the next
// picture may succeed; only a detector failure ends the subscription.
func (p *pictureDetector) handle(ctx context.Context, packet *track.Packet) error {
	// Follow the group's codec from its opening keyframe.
	picture := p.pictures.Packet(packet)
	if picture == nil {
		return nil
	}
	if f := picture.GetFormat(); f.SizeVT() != 0 {
		p.codec = f.GetCodec()
	}

	// Decode a JPEG picture once a layout says what to look for.
	l := p.layout.Load()
	if l == nil {
		p.record(pictureNoLayout)
		return nil
	}
	if p.codec != frametrack.Codec_CODEC_JPEG {
		p.record(pictureNotJPEG)
		return nil
	}
	img, err := jpeg.Decode(bytes.NewReader(picture.GetFrame().GetData()))
	if err != nil {
		p.record(pictureUndecodable)
		return nil
	}
	gray, w, h, ok := p.luma(img)
	if !ok {
		p.record(pictureNoLuma)
		return nil
	}

	// Detect at tag size one; the solve scales each tag by its size.
	detections, err := p.det.Detect(ctx, gray, w, h, 1, p.cam)
	if err != nil {
		return err
	}
	poses := l.solve(detections, picture.GetFrame().GetCapturedAt())
	if len(poses) == 0 {
		p.record(pictureNoPose)
		return nil
	}
	p.record(picturePosed)
	p.poses.Publish(poses...)
	return nil
}

// luma returns the picture's luma plane with packed rows, and its size.
func (p *pictureDetector) luma(img image.Image) ([]byte, int, int, bool) {
	// Find the plane the decoder produced.
	var pix []byte
	var stride int
	switch m := img.(type) {
	case *image.Gray:
		pix, stride = m.Pix, m.Stride
	case *image.YCbCr:
		pix, stride = m.Y, m.YStride
	default:
		return nil, 0, 0, false
	}

	// Pack the rows when the decoder pads them.
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if stride == w {
		return pix[:w*h], w, h, true
	}
	p.gray = p.gray[:0]
	for y := range h {
		p.gray = append(p.gray, pix[y*stride:y*stride+w]...)
	}
	return p.gray, w, h, true
}

// HandleDirective handles no directives.
func (c *Controller) HandleDirective(context.Context, directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases the controller.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
