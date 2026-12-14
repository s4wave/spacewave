package sandbox_kvmqemu

import (
	"encoding/binary"
	"math"
)

const (
	// maxAudioChunkBytes caps each AudioFrame payload below track.MaxControlMessageSize
	// (4096 bytes) while staying evenly divisible by stereo s16le (4 bytes/frame).
	maxAudioChunkBytes = 3840
	// scrollPixelsPerTick converts CSS pixel deltas into discrete wheel clicks.
	scrollPixelsPerTick = 32.0
	// maxScrollTicksPerCall bounds wheel button bursts per event.
	maxScrollTicksPerCall = 6
)

// audioStreamFormat describes one QEMU AudioOutListener PCM output stream.
type audioStreamFormat struct {
	freq     uint32
	channels uint8
	bits     uint8
	isSigned bool
	isFloat  bool
	be       bool
	enabled  bool
	muted    bool
	wasSound bool
}

// normalizePCMToS16LE converts a QEMU AudioOutListener PCM buffer into
// interleaved signed 16-bit little-endian PCM bytes. It always returns a freshly
// owned slice safe to publish asynchronously.
func normalizePCMToS16LE(f audioStreamFormat, data []byte) []byte {
	// Validate geometry and fast-path native s16le.
	if len(data) == 0 || f.channels == 0 || f.freq == 0 {
		return nil
	}
	switch {
	case f.bits == 16 && f.isSigned && !f.isFloat && !f.be:
		n := len(data) &^ 1
		if n == 0 {
			return nil
		}
		out := make([]byte, n)
		copy(out, data[:n])
		return out

	case f.bits == 16 && f.isSigned && !f.isFloat && f.be:
		n := len(data) &^ 1
		if n == 0 {
			return nil
		}
		out := make([]byte, n)
		for i := 0; i+1 < n; i += 2 {
			out[i] = data[i+1]
			out[i+1] = data[i]
		}
		return out

	case f.bits == 16 && !f.isSigned && !f.isFloat:
		n := len(data) &^ 1
		if n == 0 {
			return nil
		}
		out := make([]byte, n)
		for i := 0; i+1 < n; i += 2 {
			var u uint16
			if f.be {
				u = binary.BigEndian.Uint16(data[i : i+2])
			} else {
				u = binary.LittleEndian.Uint16(data[i : i+2])
			}
			binary.LittleEndian.PutUint16(out[i:i+2], u^0x8000)
		}
		return out

	case f.bits == 32 && f.isFloat:
		samples := len(data) / 4
		if samples == 0 {
			return nil
		}
		out := make([]byte, samples*2)
		for i := range samples {
			var bits uint32
			if f.be {
				bits = binary.BigEndian.Uint32(data[i*4 : i*4+4])
			} else {
				bits = binary.LittleEndian.Uint32(data[i*4 : i*4+4])
			}
			fv := math.Float32frombits(bits)
			if fv > 1 {
				fv = 1
			} else if fv < -1 {
				fv = -1
			}
			u := uint16(math.Round((float64(fv)+1.0)*32767.5)) ^ 0x8000
			binary.LittleEndian.PutUint16(out[i*2:i*2+2], u)
		}
		return out

	case f.bits == 32 && f.isSigned && !f.isFloat:
		samples := len(data) / 4
		if samples == 0 {
			return nil
		}
		out := make([]byte, samples*2)
		for i := range samples {
			var u uint32
			if f.be {
				u = binary.BigEndian.Uint32(data[i*4 : i*4+4])
			} else {
				u = binary.LittleEndian.Uint32(data[i*4 : i*4+4])
			}
			binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(u>>16))
		}
		return out

	case f.bits == 8:
		out := make([]byte, len(data)*2)
		for i, b := range data {
			out[i*2] = 0
			if f.isSigned {
				out[i*2+1] = b
			} else {
				out[i*2+1] = b ^ 0x80
			}
		}
		return out

	default:
		return nil
	}
}

// isPCMAllZero reports whether every byte in pcm is zero (digital silence).
func isPCMAllZero(pcm []byte) bool {
	for _, b := range pcm {
		if b != 0 {
			return false
		}
	}
	return true
}

// splitAudioChunks divides interleaved s16le PCM into frame-aligned slices
// each <= maxAudioChunkBytes so every AudioFrame fits inside MaxControlMessageSize.
func splitAudioChunks(pcm []byte, channels uint8) [][]byte {
	// Align PCM length and chunk cap to whole interleaved sample frames.
	if len(pcm) == 0 || channels == 0 {
		return nil
	}
	frameBytes := int(channels) * 2
	alignedLen := (len(pcm) / frameBytes) * frameBytes
	if alignedLen == 0 {
		return nil
	}
	pcm = pcm[:alignedLen]
	maxChunk := (maxAudioChunkBytes / frameBytes) * frameBytes
	if maxChunk <= 0 {
		return nil
	}

	// Return single small chunks without allocating a slice of chunks.
	if len(pcm) <= maxChunk {
		return [][]byte{pcm}
	}
	var chunks [][]byte
	for off := 0; off < len(pcm); off += maxChunk {
		end := min(off+maxChunk, len(pcm))
		chunks = append(chunks, pcm[off:end])
	}
	return chunks
}

// accumulateScrollTicks updates *accum with delta (resetting on direction
// reversal for crisp trackpad response) and returns the signed tick count
// capped to [-maxScrollTicksPerCall, maxScrollTicksPerCall].
func accumulateScrollTicks(accum *float64, delta float64) int {
	// Reset residual accumulation on reversal before adding the new delta.
	if delta == 0 {
		return 0
	}
	if (*accum > 0 && delta < 0) || (*accum < 0 && delta > 0) {
		*accum = 0
	}
	*accum += delta

	// Emit discrete ticks and bound bursts to maxScrollTicksPerCall.
	ticks := int(*accum / scrollPixelsPerTick)
	if ticks == 0 {
		return 0
	}
	*accum -= float64(ticks) * scrollPixelsPerTick
	if ticks > maxScrollTicksPerCall {
		return maxScrollTicksPerCall
	}
	if ticks < -maxScrollTicksPerCall {
		return -maxScrollTicksPerCall
	}
	return ticks
}
