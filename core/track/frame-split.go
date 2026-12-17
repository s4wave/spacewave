package track

import (
	"slices"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// dataFieldNumber is the field number of Frame.data.
const dataFieldNumber protowire.Number = 3

// PayloadVT returns the coded unit, aliasing the frame's own storage, so a
// packet session can write it without copying.
func (m *Frame) PayloadVT() []byte {
	return m.GetData()
}

// AppendSplitVT appends the frame's encoding without its data bytes: the head
// (the fields before data, then data's tag and length) and the tail (the fields
// after data and any unknown fields). The head, the data and the tail
// concatenate to exactly MarshalVT. A frame without data has an empty payload.
func (m *Frame) AppendSplitVT(dst []byte) ([]byte, int, error) {
	// A nil frame encodes to nothing.
	if m == nil {
		return dst, 0, nil
	}

	// Encode the fields that come before data.
	start := len(dst)
	lead := Frame{CapturedAt: m.CapturedAt, Keyframe: m.Keyframe}
	leadSize := lead.SizeVT()
	dst = slices.Grow(dst, leadSize)[:start+leadSize]
	if _, err := lead.MarshalToSizedBufferVT(dst[start:]); err != nil {
		return nil, 0, err
	}

	// Add the tag and length that precede the data bytes.
	if len(m.Data) != 0 {
		dst = protowire.AppendVarint(protowire.AppendTag(dst, dataFieldNumber, protowire.BytesType), uint64(len(m.Data)))
	}
	headLen := len(dst) - start

	// Encode the fields that come after data, then the unknown fields.
	tail := Frame{FrameIndex: m.FrameIndex, CapturedAtUs: m.CapturedAtUs, EncodedAtUs: m.EncodedAtUs, unknownFields: m.unknownFields}
	tailSize := tail.SizeVT()
	tailStart := len(dst)
	dst = slices.Grow(dst, tailSize)[:tailStart+tailSize]
	if _, err := tail.MarshalToSizedBufferVT(dst[tailStart:]); err != nil {
		return nil, 0, err
	}
	return dst, headLen, nil
}

// _ is a type assertion
var _ stream_packet.SplitMessage = (*Frame)(nil)
