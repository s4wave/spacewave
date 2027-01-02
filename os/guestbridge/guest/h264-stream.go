package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/display/vaapiwire"
	"github.com/s4wave/spacewave/os/guestbridge"
)

const (
	// envDisplayStreamCmd selects an optional shell command that writes an
	// Annex-B H.264 byte-stream (or vaapiwire framed AVCC stream when
	// SPACEWAVE_DISPLAY_STREAM_FRAMED=1) of the guest display to stdout.
	envDisplayStreamCmd = "SPACEWAVE_DISPLAY_STREAM_CMD"
	// envDisplayStreamFramed selects length-prefixed vaapiwire AVCC framing
	// with 0 ms flush latency instead of Annex-B AUD splitting.
	envDisplayStreamFramed = "SPACEWAVE_DISPLAY_STREAM_FRAMED"
	// maxNALBufferBytes bounds one buffered H.264 access unit.
	maxNALBufferBytes = 4 << 20
)

// StreamDisplay streams continuous H.264/AVC frames produced by
// SPACEWAVE_DISPLAY_STREAM_CMD over the persistent GuestBridge mux.
func (s *Server) StreamDisplay(
	req *guestbridge.StreamDisplayRequest,
	stream guestbridge.SRPCGuestUIInspectionService_StreamDisplayStream,
) error {
	// Require a configured live H.264 stream command; minimal guests fall back to CaptureRegion.
	cmdStr := strings.TrimSpace(os.Getenv(envDisplayStreamCmd))
	if cmdStr == "" {
		return errors.New("guestbridge: live display stream is not configured")
	}

	// Resolve physical stream dimensions from environment overrides or request.
	w := resolveEnvUint32("SPACEWAVE_STREAM_W", req.GetWidth(), 1280)
	h := resolveEnvUint32("SPACEWAVE_STREAM_H", req.GetHeight(), 720)
	if s.ui != nil && w == 1280 && h == 720 && s.ui.backend != nil {
		if s.ui.backend.Width > 0 && s.ui.backend.Height > 0 {
			w, h = s.ui.backend.Width, s.ui.backend.Height
		}
	}

	// Launch the H.264 encoder command bound to the RPC stream context.
	ctx := stream.Context()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", cmdStr) //nolint:gosec // operator-configured guest capture pipeline
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return errors.Wrap(err, "guestbridge: display stream stdout pipe")
	}
	if err := cmd.Start(); err != nil {
		return errors.Wrap(err, "guestbridge: start display stream")
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	// Stream zero-timer vaapiwire-framed AVCC frames when enabled, or parse
	// Annex-B NAL units into AVCC access units for legacy capture commands.
	if strings.TrimSpace(os.Getenv(envDisplayStreamFramed)) == "1" {
		return streamFramedAVCC(stdout, w, h, func(frame *guestbridge.DisplayFrame) error {
			return stream.Send(frame)
		})
	}
	return streamAnnexBAsAVCC(ctx, stdout, w, h, func(frame *guestbridge.DisplayFrame) error {
		return stream.Send(frame)
	})
}

// streamFramedAVCC reads vaapiwire-framed AVCC packets directly from r with
// 0 ms flush delay and forwards each packet as a GuestBridge DisplayFrame.
func streamFramedAVCC(
	r io.Reader,
	defaultW, defaultH uint32,
	emit func(*guestbridge.DisplayFrame) error,
) error {
	// Read and emit framed AVCC access units until EOF or emit error.
	for {
		pkt, err := vaapiwire.ReadEncodedFrame(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if len(pkt.Payload) == 0 {
			continue
		}
		fw, fh := pkt.Width, pkt.Height
		if fw == 0 || fh == 0 {
			fw, fh = defaultW, defaultH
		}
		nowUs := time.Now().UnixMicro()
		capUs := pkt.CapturedAtUs
		if capUs == 0 {
			capUs = nowUs
		}
		encUs := pkt.EncodedAtUs
		if encUs == 0 {
			encUs = nowUs
		}
		if err := emit(&guestbridge.DisplayFrame{
			Codec:              "h264",
			Width:              fw,
			Height:             fh,
			Keyframe:           pkt.Keyframe,
			DecoderDescription: pkt.AVCCDesc,
			Data:               pkt.Payload,
			CapturedAtUnixMs:   capUs / 1000,
			CapturedAtUs:       capUs,
			EncodedAtUs:        encUs,
		}); err != nil {
			return err
		}
	}
}

// streamAnnexBAsAVCC reads an Annex-B H.264 byte-stream from r, tracks SPS/PPS
// to build ISO 14496-15 avcC decoder_description records, groups NAL units into
// AVCC access units, and calls emit for each complete picture.
func streamAnnexBAsAVCC(
	ctx context.Context,
	r io.Reader,
	width, height uint32,
	emit func(*guestbridge.DisplayFrame) error,
) error {
	// Buffer incoming bytes and split on 3-byte or 4-byte Annex-B start codes.
	br := bufio.NewReaderSize(r, 64*1024)
	var (
		sps, pps []byte
		avcC     []byte
		auNALs   [][]byte
		auKey    bool
		hasVCL   bool
	)

	// Flush one accumulated access unit as 4-byte length-prefixed AVCC NALs.
	flushAU := func() error {
		// Skip incomplete access units until SPS/PPS and at least one VCL NAL arrive.
		if !hasVCL || len(auNALs) == 0 || len(avcC) == 0 {
			auNALs = auNALs[:0]
			auKey = false
			hasVCL = false
			return nil
		}

		// Write each NAL with its 4-byte big-endian AVCC length prefix.
		var out bytes.Buffer
		var lenBuf [4]byte
		for _, nal := range auNALs {
			binary.BigEndian.PutUint32(lenBuf[:], clampUint32(len(nal)))
			out.Write(lenBuf[:])
			out.Write(nal)
		}

		// Emit the DisplayFrame and reset the per-AU accumulators.
		now := time.Now()
		frame := &guestbridge.DisplayFrame{
			Codec:            "h264",
			Width:            width,
			Height:           height,
			Keyframe:         auKey,
			Data:             out.Bytes(),
			CapturedAtUnixMs: now.UnixMilli(),
			CapturedAtUs:     now.UnixMicro(),
			EncodedAtUs:      now.UnixMicro(),
		}
		if auKey {
			frame.DecoderDescription = append([]byte(nil), avcC...)
		}
		auNALs = auNALs[:0]
		auKey = false
		hasVCL = false
		return emit(frame)
	}

	// Read NAL units one by one until EOF or cancellation. acc starts at the open
	// NAL once one is found, and no start code begins before scanned.
	var acc []byte
	nalStart, scanned := -1, 0
	chunk := make([]byte, 32*1024)
	for {
		// Append the next read, abandoning a NAL that outgrows the buffer.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rerr := br.Read(chunk)
		acc = append(acc, chunk[:n]...)
		if len(acc) > maxNALBufferBytes {
			nalStart = -1
		}

		// Handle each NAL that the next start code completes.
		for {
			next, codeLen := findStartCode(acc, scanned)
			if next < 0 {
				// The last three bytes may begin a start code the next read ends.
				scanned = max(scanned, len(acc)-3)
				break
			}
			if nalStart >= 0 {
				nal := bytes.Clone(acc[nalStart:next])
				if err := handleNAL(nal, &sps, &pps, &avcC, &auNALs, &auKey, &hasVCL, flushAU); err != nil {
					return err
				}
			}
			nalStart = next + codeLen
			scanned = nalStart
		}

		// Flush the last NAL and access unit when the stream ends.
		if rerr != nil {
			if nalStart >= 0 {
				if err := handleNAL(acc[nalStart:], &sps, &pps, &avcC, &auNALs, &auKey, &hasVCL, flushAU); err != nil {
					return err
				}
			}
			if err := flushAU(); err != nil {
				return err
			}
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}

		// Move the open NAL to the front once per read, not once per NAL.
		keep := scanned
		if nalStart >= 0 {
			keep, nalStart = nalStart, 0
		}
		if keep > 0 {
			acc = append(acc[:0], acc[keep:]...)
			scanned -= keep
		}
	}
}

// handleNAL updates SPS/PPS/avcC state and flushes completed access units.
func handleNAL(
	nal []byte,
	sps, pps, avcC *[]byte,
	auNALs *[][]byte,
	auKey, hasVCL *bool,
	flushAU func() error,
) error {
	if len(nal) == 0 {
		return nil
	}
	nalType := nal[0] & 0x1f
	switch nalType {
	case 7: // SPS
		if *hasVCL {
			if err := flushAU(); err != nil {
				return err
			}
		}
		*sps = nal
		if len(*sps) >= 4 && len(*pps) > 0 {
			*avcC = buildAVCCRecord(*sps, *pps)
		}
	case 8: // PPS
		*pps = nal
		if len(*sps) >= 4 && len(*pps) > 0 {
			*avcC = buildAVCCRecord(*sps, *pps)
		}
	case 9: // AUD (access unit delimiter)
		if *hasVCL {
			if err := flushAU(); err != nil {
				return err
			}
		}
	case 5: // IDR slice
		if *hasVCL && isFirstSliceOfPicture(nal) {
			if err := flushAU(); err != nil {
				return err
			}
		}
		*auNALs = append(*auNALs, nal)
		*auKey = true
		*hasVCL = true
	case 1: // Non-IDR slice
		if *hasVCL && isFirstSliceOfPicture(nal) {
			if err := flushAU(); err != nil {
				return err
			}
		}
		*auNALs = append(*auNALs, nal)
		*hasVCL = true
	}
	return nil
}

// isFirstSliceOfPicture reports whether an H.264 VCL slice NAL begins a new
// picture (first_mb_in_slice == 0, encoded as leading bit 1 in ue(v)).
func isFirstSliceOfPicture(nal []byte) bool {
	return len(nal) < 2 || (nal[1]&0x80) != 0
}

// buildAVCCRecord builds a standard ISO 14496-15 AVCDecoderConfigurationRecord
// from one SPS and one PPS NAL unit.
func buildAVCCRecord(sps, pps []byte) []byte {
	// Encode the avcC header and length-prefixed SPS and PPS parameter sets.
	spsLen := min(len(sps), 0xffff)
	ppsLen := min(len(pps), 0xffff)
	out := make([]byte, 0, 11+spsLen+ppsLen)
	out = append(out,
		1,      // configurationVersion
		sps[1], // AVCProfileIndication
		sps[2], // profile_compatibility
		sps[3], // AVCLevelIndication
		0xff,   // lengthSizeMinusOne = 3 (4-byte NAL length prefix)
		0xe1,   // numOfSequenceParameterSets = 1
		byte((spsLen>>8)&0xff), byte(spsLen&0xff),
	)
	out = append(out, sps[:spsLen]...)
	out = append(out,
		1, // numOfPictureParameterSets = 1
		byte((ppsLen>>8)&0xff), byte(ppsLen&0xff),
	)
	out = append(out, pps[:ppsLen]...)
	return out
}

// findStartCode locates the next 0x000001 or 0x00000001 Annex-B start code at
// or after offset, returning its index and byte length (3 or 4).
func findStartCode(buf []byte, offset int) (int, int) {
	for i := offset; i+2 < len(buf); i++ {
		if buf[i] == 0 && buf[i+1] == 0 {
			if buf[i+2] == 1 {
				return i, 3
			}
			if i+3 < len(buf) && buf[i+2] == 0 && buf[i+3] == 1 {
				return i, 4
			}
		}
	}
	return -1, 0
}

// resolveEnvUint32 returns the positive uint32 from envKey, falling back to
// reqVal and then fallback.
func resolveEnvUint32(envKey string, reqVal, fallback uint32) uint32 {
	if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
		if n, err := strconv.ParseUint(raw, 10, 32); err == nil && n > 0 {
			return uint32(n)
		}
	}
	if reqVal > 0 {
		return reqVal
	}
	return fallback
}
