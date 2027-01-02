// Package vaapiwire defines the fixed-size binary IPC protocol between the
// pure-Go Spacewave daemon and the standalone Linux VA-API encoder subprocess,
// plus zero-dependency Annex-B to ISO 14496-15 AVCC frame conversion.
package vaapiwire

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"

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

// FrameWriter packs FrameHeaderSize + avcC + payload into a reusable scratch
// buffer so every encoded frame emits in one contiguous write(2) syscall.
type FrameWriter struct {
	buf []byte
}

// WriteEncodedFrame writes header, optional avcC description, and AVCC NALs
// to w in a single contiguous Write call, reusing fw's internal buffer.
func (fw *FrameWriter) WriteEncodedFrame(w io.Writer, f *EncodedFrame) error {
	// Bound avcC and frame payload sizes before packing the packet.
	if len(f.AVCCDesc) > MaxAVCCBytes {
		return errors.Errorf("avcC description too large: %d", len(f.AVCCDesc))
	}
	if len(f.Payload) > MaxFramePayloadBytes {
		return errors.Errorf("frame payload too large: %d", len(f.Payload))
	}

	// Grow scratch capacity as needed for header + avcC + payload.
	total := FrameHeaderSize + len(f.AVCCDesc) + len(f.Payload)
	if cap(fw.buf) < total {
		fw.buf = make([]byte, total)
	} else {
		fw.buf = fw.buf[:total]
	}

	// Marshal the fixed 32-byte little-endian header into the front of fw.buf.
	hdr := fw.buf[:FrameHeaderSize]
	clear(hdr)
	binary.LittleEndian.PutUint32(hdr[0:4], FrameMagic)
	if f.Keyframe {
		hdr[4] = FrameFlagKeyframe
	}
	binary.LittleEndian.PutUint16(hdr[6:8], uint16(len(f.AVCCDesc))) //nolint:gosec // checked <= MaxAVCCBytes (4096) above
	binary.LittleEndian.PutUint32(hdr[8:12], f.Width)
	binary.LittleEndian.PutUint32(hdr[12:16], f.Height)
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(len(f.Payload))) //nolint:gosec // checked <= MaxFramePayloadBytes (16 MiB) above

	// Pack capture timestamp and microsecond encode latency delta in the
	// header tail. A delta past the field, as after a clock step, saturates.
	binary.LittleEndian.PutUint64(hdr[20:28], uint64(f.CapturedAtUs)) //nolint:gosec // Unix microsecond timestamp wire encoding
	encodeDelta := min(max(f.EncodedAtUs-f.CapturedAtUs, 0), math.MaxUint32)
	binary.LittleEndian.PutUint32(hdr[28:32], uint32(encodeDelta)) //nolint:gosec // bounded encode latency delta in microseconds

	// Copy avcC and AVCC NAL bytes into fw.buf and emit in one contiguous Write call.
	off := FrameHeaderSize
	off += copy(fw.buf[off:], f.AVCCDesc)
	copy(fw.buf[off:], f.Payload)
	_, err := w.Write(fw.buf)
	return err
}

// WriteEncodedFrame writes header, optional avcC description, and AVCC NALs to w.
func WriteEncodedFrame(w io.Writer, f *EncodedFrame) error {
	var fw FrameWriter
	return fw.WriteEncodedFrame(w, f)
}

// ReadEncodedFrame reads one EncodedFrame from r, allocating exact owned slices
// ready to hand off to VirtualDisplaySource.PushOwnedEncodedFrameTimed. It
// returns io.EOF when r ends before a frame, and io.ErrUnexpectedEOF when r
// ends inside one.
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

	// Read optional avcC description and owned AVCC payload bytes. The header
	// promised them, so an end before their first byte is a truncated frame.
	var avcc []byte
	if avccLen > 0 {
		avcc = make([]byte, avccLen)
	}
	payload := make([]byte, payloadLen)
	for _, part := range [][]byte{avcc, payload} {
		if _, err := io.ReadFull(r, part); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}

	// Rebuild the frame from its header and owned bytes.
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
	nals [][]byte
	out  []byte
}

// Convert converts one Annex-B encoded access unit into a newly allocated
// 4-byte length-prefixed AVCC slice, returning whether it is a keyframe and the
// avcC description when keyframe is true.
func (c *AnnexBConverter) Convert(annexB []byte) (payload []byte, avcC []byte, keyframe bool) {
	// Convert into scratch buffers and clone owned slices for callers that retain them.
	reused, reusedAVCC, isKey := c.ConvertReuse(annexB)
	if len(reused) == 0 {
		return nil, nil, false
	}
	payload = append([]byte(nil), reused...)
	if len(reusedAVCC) > 0 {
		avcC = append([]byte(nil), reusedAVCC...)
	}
	return payload, avcC, isKey
}

// ConvertReuse converts one Annex-B encoded access unit into 4-byte
// length-prefixed AVCC bytes backed by c's reusable scratch slices. Returned
// slices remain valid only until the next Convert/ConvertReuse call.
func (c *AnnexBConverter) ConvertReuse(annexB []byte) (payload []byte, avcC []byte, keyframe bool) {
	// Split Annex-B start codes (00 00 01 or 00 00 00 01) into reusable c.nals.
	c.nals = splitAnnexBNALsInto(annexB, c.nals[:0])
	if len(c.nals) == 0 {
		return nil, nil, false
	}

	// Compute output byte length for VCL + SEI NALs while updating SPS/PPS.
	outLen := 0
	for _, nal := range c.nals {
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

	// Pack length-prefixed NALs into c.out without per-frame heap allocation.
	if cap(c.out) < outLen {
		c.out = make([]byte, 0, outLen)
	} else {
		c.out = c.out[:0]
	}
	var lenBuf [4]byte
	for _, nal := range c.nals {
		if len(nal) == 0 {
			continue
		}
		nalType := nal[0] & 0x1f
		if nalType == 7 || nalType == 8 || nalType == 9 {
			continue
		}
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(nal))) //nolint:gosec // single H.264 NAL slice fits uint32
		c.out = append(c.out, lenBuf[:]...)
		c.out = append(c.out, nal...)
	}
	if keyframe && len(c.avcC) > 0 {
		avcC = c.avcC
	}
	return c.out, avcC, keyframe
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

// splitAnnexBNALsInto appends sub-slices for every NAL unit in an Annex-B
// buffer into dst. A NAL unit never ends in a zero byte, so the zeros before a
// start code or the end of the buffer are padding and belong to none.
func splitAnnexBNALsInto(data []byte, dst [][]byte) [][]byte {
	startCode := []byte{0, 0, 1}
	_, rest, found := bytes.Cut(data, startCode)
	for found {
		var nal []byte
		nal, rest, found = bytes.Cut(rest, startCode)
		if nal = bytes.TrimRight(nal, "\x00"); len(nal) != 0 {
			dst = append(dst, nal)
		}
	}
	return dst
}
