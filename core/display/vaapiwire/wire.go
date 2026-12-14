// Package vaapiwire defines the fixed-size binary IPC protocol between the
// pure-Go Spacewave daemon and the standalone Linux VA-API encoder subprocess,
// plus zero-dependency Annex-B to ISO 14496-15 AVCC frame conversion.
package vaapiwire

import (
	"encoding/binary"
	"io"

	"github.com/pkg/errors"
)

const (
	// OpSetDMABUF updates the active zero-copy DRM DMA-BUF scanout descriptor
	// with SCM_RIGHTS file descriptors attached to the seqpacket message.
	OpSetDMABUF uint8 = 1
	// OpEncode encodes the currently active DMA-BUF scanout immediately.
	OpEncode uint8 = 2
	// OpStop asks the encoder subprocess to flush and exit cleanly.
	OpStop uint8 = 3

	// SetDMABUFMsgSize is the exact byte size of a marshaled SetDMABUFMsg.
	SetDMABUFMsgSize = 64
	// EncodeMsgSize is the exact byte size of a marshaled EncodeMsg.
	EncodeMsgSize = 16

	// FrameMagic identifies an encoded video frame packet written to stdout.
	FrameMagic uint32 = 0x53575646 // "SWVF"
	// FrameHeaderSize is the fixed header size preceding avcC + AVCC NAL bytes.
	FrameHeaderSize = 32
	// FrameFlagKeyframe marks an IDR access unit.
	FrameFlagKeyframe uint8 = 1 << 0
	// MaxFramePayloadBytes bounds decoded frame allocation against corrupted IPC.
	MaxFramePayloadBytes = 16 << 20
	// MaxAVCCBytes bounds ISO 14496-15 avcC decoder description size.
	MaxAVCCBytes = 4096
)

// SetDMABUFMsg carries QEMU ScanoutDMABUF2 geometry and DRM layout alongside
// 1..4 DMA-BUF file descriptors passed via SCM_RIGHTS.
type SetDMABUFMsg struct {
	NumPlanes     uint8
	Y0Top         bool
	Width         uint32
	Height        uint32
	FourCC        uint32
	BackingWidth  uint32
	BackingHeight uint32
	Modifier      uint64
	Offsets       [4]uint32
	Strides       [4]uint32
}

// Marshal encodes m into a fixed 64-byte little-endian buffer.
func (m *SetDMABUFMsg) Marshal() [SetDMABUFMsgSize]byte {
	// Encode opcode, flags, and scanout dimensions.
	var buf [SetDMABUFMsgSize]byte
	buf[0] = OpSetDMABUF
	buf[1] = m.NumPlanes
	if m.Y0Top {
		buf[2] = 1
	}
	binary.LittleEndian.PutUint32(buf[4:8], m.Width)
	binary.LittleEndian.PutUint32(buf[8:12], m.Height)

	// Encode DRM format, backing dimensions, and tiling modifier.
	binary.LittleEndian.PutUint32(buf[12:16], m.FourCC)
	binary.LittleEndian.PutUint32(buf[16:20], m.BackingWidth)
	binary.LittleEndian.PutUint32(buf[20:24], m.BackingHeight)
	binary.LittleEndian.PutUint64(buf[24:32], m.Modifier)

	// Encode per-plane byte offsets and row strides.
	for i := range 4 {
		binary.LittleEndian.PutUint32(buf[32+i*4:36+i*4], m.Offsets[i])
		binary.LittleEndian.PutUint32(buf[48+i*4:52+i*4], m.Strides[i])
	}
	return buf
}

// UnmarshalSetDMABUF decodes a 64-byte SetDMABUFMsg payload.
func UnmarshalSetDMABUF(buf []byte) (SetDMABUFMsg, error) {
	if len(buf) < SetDMABUFMsgSize || buf[0] != OpSetDMABUF {
		return SetDMABUFMsg{}, errors.Errorf("invalid SetDMABUF message len=%d", len(buf))
	}
	msg := SetDMABUFMsg{
		NumPlanes:     buf[1],
		Y0Top:         buf[2] != 0,
		Width:         binary.LittleEndian.Uint32(buf[4:8]),
		Height:        binary.LittleEndian.Uint32(buf[8:12]),
		FourCC:        binary.LittleEndian.Uint32(buf[12:16]),
		BackingWidth:  binary.LittleEndian.Uint32(buf[16:20]),
		BackingHeight: binary.LittleEndian.Uint32(buf[20:24]),
		Modifier:      binary.LittleEndian.Uint64(buf[24:32]),
	}
	for i := range 4 {
		msg.Offsets[i] = binary.LittleEndian.Uint32(buf[32+i*4 : 36+i*4])
		msg.Strides[i] = binary.LittleEndian.Uint32(buf[48+i*4 : 52+i*4])
	}
	return msg, nil
}

// EncodeMsg requests one hardware VA-API encode of the current DMA-BUF scanout.
type EncodeMsg struct {
	ForceIDR     bool
	BitrateKbps  uint32
	CapturedAtUs int64
}

// Marshal encodes m into a fixed 16-byte little-endian buffer.
func (m *EncodeMsg) Marshal() [EncodeMsgSize]byte {
	// Pack opcode, IDR flag, bitrate target, and capture timestamp.
	var buf [EncodeMsgSize]byte
	buf[0] = OpEncode
	if m.ForceIDR {
		buf[1] = 1
	}
	binary.LittleEndian.PutUint32(buf[4:8], m.BitrateKbps)
	binary.LittleEndian.PutUint64(buf[8:16], uint64(m.CapturedAtUs)) //nolint:gosec // Unix microsecond timestamp wire encoding
	return buf
}

// UnmarshalEncode decodes a 16-byte EncodeMsg payload.
func UnmarshalEncode(buf []byte) (EncodeMsg, error) {
	if len(buf) < EncodeMsgSize || buf[0] != OpEncode {
		return EncodeMsg{}, errors.Errorf("invalid Encode message len=%d", len(buf))
	}
	return EncodeMsg{
		ForceIDR:     buf[1] != 0,
		BitrateKbps:  binary.LittleEndian.Uint32(buf[4:8]),
		CapturedAtUs: int64(binary.LittleEndian.Uint64(buf[8:16])), //nolint:gosec // Unix microsecond timestamp wire decoding
	}, nil
}

// EncodedFrame holds one encoded H.264 AVCC access unit and its timing stamps.
type EncodedFrame struct {
	Keyframe     bool
	Width        uint32
	Height       uint32
	CapturedAtUs int64
	EncodedAtUs  int64
	AVCCDesc     []byte
	Payload      []byte
}

// WriteEncodedFrame writes header, optional avcC description, and AVCC NALs to w.
func WriteEncodedFrame(w io.Writer, f *EncodedFrame) error {
	// Bound avcC and frame payload sizes before writing the header.
	if len(f.AVCCDesc) > MaxAVCCBytes {
		return errors.Errorf("avcC description too large: %d", len(f.AVCCDesc))
	}
	if len(f.Payload) > MaxFramePayloadBytes {
		return errors.Errorf("frame payload too large: %d", len(f.Payload))
	}

	// Marshal the fixed 32-byte little-endian header fields.
	var hdr [FrameHeaderSize]byte
	binary.LittleEndian.PutUint32(hdr[0:4], FrameMagic)
	if f.Keyframe {
		hdr[4] = FrameFlagKeyframe
	}
	binary.LittleEndian.PutUint16(hdr[6:8], uint16(len(f.AVCCDesc))) //nolint:gosec // checked <= MaxAVCCBytes (4096) above
	binary.LittleEndian.PutUint32(hdr[8:12], f.Width)
	binary.LittleEndian.PutUint32(hdr[12:16], f.Height)
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(len(f.Payload))) //nolint:gosec // checked <= MaxFramePayloadBytes (16 MiB) above

	// Store capture timestamp and microsecond encode delta in the header tail.
	binary.LittleEndian.PutUint64(hdr[20:28], uint64(f.CapturedAtUs)) //nolint:gosec // Unix microsecond timestamp wire encoding
	encodeDelta := f.EncodedAtUs - f.CapturedAtUs
	if encodeDelta < 0 {
		encodeDelta = 0
	}
	binary.LittleEndian.PutUint32(hdr[28:32], uint32(encodeDelta)) //nolint:gosec // bounded encode latency delta in microseconds

	// Write header, optional avcC record, and AVCC NAL payload sequentially.
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(f.AVCCDesc) > 0 {
		if _, err := w.Write(f.AVCCDesc); err != nil {
			return err
		}
	}
	if len(f.Payload) > 0 {
		if _, err := w.Write(f.Payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadEncodedFrame reads one EncodedFrame from r, allocating exact owned slices
// ready to hand off to VirtualDisplaySource.PushOwnedEncodedFrameTimed.
func ReadEncodedFrame(r io.Reader) (*EncodedFrame, error) {
	// Read and validate the 32-byte frame header.
	var hdr [FrameHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	if magic := binary.LittleEndian.Uint32(hdr[0:4]); magic != FrameMagic {
		return nil, errors.Errorf("bad vaapi frame magic 0x%x", magic)
	}
	avccLen := int(binary.LittleEndian.Uint16(hdr[6:8]))
	payloadLen := int(binary.LittleEndian.Uint32(hdr[16:20]))
	if avccLen > MaxAVCCBytes || payloadLen > MaxFramePayloadBytes {
		return nil, errors.Errorf("vaapi frame size out of bounds avcc=%d payload=%d", avccLen, payloadLen)
	}

	// Read optional avcC description and owned AVCC payload bytes.
	var avcc []byte
	if avccLen > 0 {
		avcc = make([]byte, avccLen)
		if _, err := io.ReadFull(r, avcc); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, payloadLen)
	if payloadLen > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil, err
		}
	}
	capturedUs := int64(binary.LittleEndian.Uint64(hdr[20:28])) //nolint:gosec // Unix microsecond timestamp wire decoding
	encodeDelta := int64(binary.LittleEndian.Uint32(hdr[28:32]))
	return &EncodedFrame{
		Keyframe:     hdr[4]&FrameFlagKeyframe != 0,
		Width:        binary.LittleEndian.Uint32(hdr[8:12]),
		Height:       binary.LittleEndian.Uint32(hdr[12:16]),
		CapturedAtUs: capturedUs,
		EncodedAtUs:  capturedUs + encodeDelta,
		AVCCDesc:     avcc,
		Payload:      payload,
	}, nil
}

// AnnexBConverter converts single-frame Annex-B H.264 packets into 4-byte
// length-prefixed AVCC payloads while tracking the latest SPS/PPS avcC record.
type AnnexBConverter struct {
	sps  []byte
	pps  []byte
	avcC []byte
}

// Convert converts one Annex-B encoded access unit into 4-byte length-prefixed
// AVCC bytes, returning whether it is a keyframe and the avcC description when
// keyframe is true.
func (c *AnnexBConverter) Convert(annexB []byte) (payload []byte, avcC []byte, keyframe bool) {
	// Split Annex-B start codes (00 00 01 or 00 00 00 01) into NAL units.
	nals := splitAnnexBNALs(annexB)
	if len(nals) == 0 {
		return nil, nil, false
	}

	// Compute output byte length for VCL + SEI NALs while updating SPS/PPS.
	outLen := 0
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		nalType := nal[0] & 0x1f
		switch nalType {
		case 7: // SPS
			c.sps = append(c.sps[:0], nal...)
			if len(c.pps) > 0 {
				c.avcC = BuildAVCCRecord(c.sps, c.pps)
			}
		case 8: // PPS
			c.pps = append(c.pps[:0], nal...)
			if len(c.sps) > 0 {
				c.avcC = BuildAVCCRecord(c.sps, c.pps)
			}
		case 9: // AUD: drop
		case 5: // IDR slice
			keyframe = true
			outLen += 4 + len(nal)
		default:
			outLen += 4 + len(nal)
		}
	}
	if outLen == 0 {
		return nil, nil, false
	}

	// Pack length-prefixed NALs into one contiguous AVCC payload slice.
	out := make([]byte, 0, outLen)
	var lenBuf [4]byte
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		nalType := nal[0] & 0x1f
		if nalType == 7 || nalType == 8 || nalType == 9 {
			continue
		}
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(nal))) //nolint:gosec // single H.264 NAL slice fits uint32
		out = append(out, lenBuf[:]...)
		out = append(out, nal...)
	}
	if keyframe && len(c.avcC) > 0 {
		avcC = append([]byte(nil), c.avcC...)
	}
	return out, avcC, keyframe
}

// BuildAVCCRecord constructs an ISO 14496-15 AVCDecoderConfigurationRecord
// from raw SPS and PPS NAL units (without start codes).
func BuildAVCCRecord(sps, pps []byte) []byte {
	// Require valid SPS profile/level header bytes and non-empty PPS within 16-bit lengths.
	if len(sps) < 4 || len(pps) == 0 || len(sps) > 0xffff || len(pps) > 0xffff {
		return nil
	}

	// Pack ISO 14496-15 avcC header followed by length-prefixed SPS and PPS.
	rec := make([]byte, 0, 11+len(sps)+len(pps))
	rec = append(rec,
		1,                                      // configurationVersion
		sps[1],                                 // AVCProfileIndication
		sps[2],                                 // profile_compatibility
		sps[3],                                 // AVCLevelIndication
		0xff,                                   // 4-byte lengthSizeMinusOne = 3
		0xe1,                                   // numOfSequenceParameterSets = 1
		byte(len(sps)>>8), byte(len(sps)&0xff), //nolint:gosec // checked <= 0xffff above
	)
	rec = append(rec, sps...)
	rec = append(rec,
		1,                                      // numOfPictureParameterSets = 1
		byte(len(pps)>>8), byte(len(pps)&0xff), //nolint:gosec // checked <= 0xffff above
	)
	rec = append(rec, pps...)
	return rec
}

// splitAnnexBNALs returns sub-slices for every NAL unit in an Annex-B buffer.
func splitAnnexBNALs(data []byte) [][]byte {
	// Scan for 3-byte (00 00 01) and 4-byte (00 00 00 01) start codes.
	var out [][]byte
	n := len(data)
	i := 0
	nalStart := -1
	for i < n {
		scLen := 0
		if i+2 < n && data[i] == 0 && data[i+1] == 0 {
			if data[i+2] == 1 {
				scLen = 3
			} else if i+3 < n && data[i+2] == 0 && data[i+3] == 1 {
				scLen = 4
			}
		}
		if scLen > 0 {
			if nalStart >= 0 && i > nalStart {
				out = append(out, data[nalStart:i])
			}
			i += scLen
			nalStart = i
			continue
		}
		i++
	}

	// Append the trailing NAL unit after the final start code.
	if nalStart >= 0 && nalStart < n {
		out = append(out, data[nalStart:n])
	}
	return out
}
