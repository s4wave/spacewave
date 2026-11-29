package frametrack

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/track"
)

// ReadFormat decodes and checks a picture group's format.
func ReadFormat(header *track.GroupHeader) (*PictureFormat, error) {
	format := new(PictureFormat)
	if err := format.UnmarshalVT(header.GetFormat()); err != nil {
		return nil, err
	}
	return format, format.Validate()
}

// Validate checks that the format gives what a decoder needs for the group.
func (f *PictureFormat) Validate() error {
	if f.GetWidth() == 0 || f.GetHeight() == 0 {
		return errors.New("picture group is missing its size")
	}
	switch f.GetCodec() {
	case Codec_CODEC_JPEG:
		return nil
	case Codec_CODEC_H264_AVC:
		if len(f.GetDecoderDescription()) == 0 {
			return errors.New("H.264 picture group is missing its decoder description")
		}
		return nil
	default:
		return errors.New("unsupported picture group codec")
	}
}

// Pictures turns a relay's frames, in delivery order, into a viewer's picture
// packets. It drops a group whose format fails its checks and any delta in a
// JPEG group, whose pictures are each a keyframe.
type Pictures struct {
	// codec is the current group's codec, unknown while no valid group is open.
	codec Codec
}

// Packet returns the picture packet for the relay's next frame, or nil to drop
// the frame.
func (p *Pictures) Packet(packet *track.Packet) *FramePacket {
	// A delta belongs to the last keyframe's group, if that group is valid.
	if !packet.Frame.GetKeyframe() {
		if p.codec != Codec_CODEC_H264_AVC {
			return nil
		}
		return &FramePacket{Frame: packet.Frame}
	}

	// A keyframe opens a group whose format the viewer decodes by.
	format, err := ReadFormat(packet.Header)
	if err != nil {
		p.codec = Codec_CODEC_UNKNOWN
		return nil
	}
	p.codec = format.GetCodec()
	return &FramePacket{
		Format:        format,
		Frame:         packet.Frame,
		GroupSequence: packet.Header.GetGroupSequence(),
	}
}
