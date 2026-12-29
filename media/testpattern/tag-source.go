package testpattern

import (
	"context"
	"image"
	"image/jpeg"
	"math"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/media/apriltag"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
)

const (
	// AnchorTagID is the tag36h11 number of the tag that stays still.
	AnchorTagID = 0
	// AnchorTagSize is the anchor tag's black square edge in meters.
	AnchorTagSize = 0.16
	// MovingTagID is the tag36h11 number of the tag that moves.
	MovingTagID = 1
	// MovingTagSize is the moving tag's black square edge in meters.
	MovingTagSize = 0.12
	// TagPathPeriod is how long the moving tag takes to go once around.
	TagPathPeriod = 4 * time.Second
	// tagBackground is the gray behind the tags.
	tagBackground = 128
)

// TagCamera is the pinhole camera that sees the tag pattern, with no lens
// distortion, in pixels of the 640 by 360 picture.
var TagCamera = apriltag.Camera{Fx: 500, Fy: 500, Cx: Width / 2, Cy: Height / 2}

// AnchorTagPose returns the anchor tag's pose in the camera frame, in the
// AprilTag convention: 1.2 m ahead, left of center, facing the camera.
func AnchorTagPose() apriltag.Pose {
	return apriltag.Pose{Rotation: [9]float64{1, 0, 0, 0, 1, 0, 0, 0, 1}, Translation: [3]float64{-0.25, 0, 1.2}}
}

// MovingTagPose returns the moving tag's pose in the camera frame at the
// instant at: it circles 8 cm around a point right of center, 1.2 m ahead,
// turning about the camera's axis once per TagPathPeriod.
func MovingTagPose(at time.Time) apriltag.Pose {
	period := TagPathPeriod.Nanoseconds()
	a := 2 * math.Pi * float64(at.UnixNano()%period) / float64(period)
	c, s := math.Cos(a), math.Sin(a)
	return apriltag.Pose{
		Rotation:    [9]float64{c, -s, 0, s, c, 0, 0, 0, 1},
		Translation: [3]float64{0.2 + 0.08*c, 0.08 * s, 1.2},
	}
}

// TagSource produces grayscale JPEG pictures of the anchor tag and the moving
// tag, seen through TagCamera, at the capture time of each picture. One
// caller reads frames in capture order.
type TagSource struct {
	// anchor and moving are the tags' 10x10 cells.
	anchor, moving []byte
	// picture is the reusable grayscale picture the reader draws into.
	picture *image.Gray
	// format holds the codec and dimensions shared by all its frames.
	format *frametrack.PictureFormat
	// frameClock paces capture and stops the reader when the source closes.
	frameClock
}

// NewTagSource renders the two tags' cells and starts the clock.
func NewTagSource(ctx context.Context) (*TagSource, error) {
	// Render the cells with the AprilTag library, then let it go.
	det, err := apriltag.NewDetector(ctx, 1)
	if err != nil {
		return nil, err
	}
	defer det.Close(ctx)
	anchor, err := det.Render(ctx, AnchorTagID)
	if err != nil {
		return nil, err
	}
	moving, err := det.Render(ctx, MovingTagID)
	if err != nil {
		return nil, err
	}

	// Share one format across the pictures.
	return &TagSource{
		anchor:  anchor,
		moving:  moving,
		picture: image.NewGray(image.Rect(0, 0, Width, Height)),
		format: &frametrack.PictureFormat{
			Codec:  frametrack.Codec_CODEC_JPEG,
			Width:  Width,
			Height: Height,
		},
		frameClock: newFrameClock(),
	}, nil
}

// CanRequestKeyframe reports false because every picture is a keyframe.
func (s *TagSource) CanRequestKeyframe() bool {
	return false
}

// ReadFrame waits for the next tick and returns the tags drawn at its time.
func (s *TagSource) ReadFrame(ctx context.Context) (*frametrack.PictureFormat, *track.Frame, error) {
	// Wait for the clock, shutdown, or the reader's cancellation.
	captured, err := s.next(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Draw both tags over the background at the capture time.
	for i := range s.picture.Pix {
		s.picture.Pix[i] = tagBackground
	}
	apriltag.RenderTag(s.picture.Pix, Width, Height, TagCamera, s.anchor, AnchorTagSize, AnchorTagPose())
	apriltag.RenderTag(s.picture.Pix, Width, Height, TagCamera, s.moving, MovingTagSize, MovingTagPose(captured))

	// Encode the picture into bytes owned by this frame.
	var buf jpegBuffer
	if err := jpeg.Encode(&buf, s.picture, &jpeg.Options{Quality: 90}); err != nil {
		return nil, nil, err
	}
	return s.format, &track.Frame{
		CapturedAt: timestamp.New(captured),
		Keyframe:   true,
		Data:       buf.Bytes(),
	}, nil
}

// RequestKeyframe leaves the capture cadence in control of the next keyframe.
func (s *TagSource) RequestKeyframe() {}

// _ is a type assertion
var _ frametrack.Source = (*TagSource)(nil)
