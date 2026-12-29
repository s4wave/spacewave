//go:build linux

// Package v4l2 captures compressed frames from a Linux video device.
package v4l2

import (
	"bytes"
	"context"
	"encoding/binary"
	stderrors "errors"
	"io"
	"sync"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
	"golang.org/x/sys/unix"
)

// Source streams compressed pictures from one V4L2 device.
// One caller reads frames in capture order.
type Source struct {
	// fd identifies the open capture device.
	fd int
	// wake signals cancellation or a keyframe request to the reader.
	wake int
	// buffers are the driver's mapped capture buffers, in index order.
	buffers [][]byte
	// streaming records whether the driver owns the queued buffers.
	streaming bool
	// format holds the negotiated codec and dimensions.
	format *frametrack.PictureFormat
	// avc converts captured H.264 pictures and tracks their dependencies.
	avc avcStream
	// jpegScratch caches burst-copied JPEG bytes from uncached V4L2 DMA buffers
	// so marker scanning runs in L1 cache and stops at EOI without touching
	// trailing DMA padding.
	jpegScratch []byte
	// jpegGroupFrames counts frames emitted in the current JPEG track group so
	// consecutive JPEG frames share one QUIC stream instead of opening a new
	// stream per frame.
	jpegGroupFrames uint32
	// jpegForceKeyframe marks the next JPEG frame as a keyframe (new group)
	// when a viewer joins or recovers from congestion.
	jpegForceKeyframe bool
	// forceKeyframe reports whether the device accepted the control query.
	forceKeyframe bool

	// readMtx keeps Close from unmapping buffers while a reader uses them.
	readMtx sync.Mutex
	// mtx guards shutdown and keeps a wake write from racing descriptor reuse.
	mtx sync.Mutex
	// closed prevents new reads and wake writes after shutdown begins.
	closed bool
	// keyframeRequested coalesces requests until the capture loop acts on one.
	keyframeRequested bool
}

// NewSource starts mmap capture, preferring H.264 over MJPEG.
func NewSource(path string) (_ frametrack.Source, err error) {
	// Open the camera and reserve a wake descriptor for cancellation.
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Wrap(err, path)
	}
	wake, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		return nil, stderrors.Join(err, unix.Close(fd))
	}
	s := &Source{fd: fd, wake: wake}
	defer func() {
		if err != nil {
			err = stderrors.Join(err, s.Close())
		}
	}()

	// Negotiate and start capture before returning the source.
	if err = s.initialize(); err != nil {
		return nil, errors.Wrap(err, path)
	}
	return s, nil
}

// initialize negotiates compressed capture and discovers keyframe support.
func (s *Source) initialize() error {
	// Ask the driver for compressed capture at its current size.
	format, err := selectFormat(s.fd)
	if err != nil {
		return err
	}
	s.format = format

	// Start capture before querying the hardware keyframe control.
	if err := s.start(); err != nil {
		return err
	}
	s.forceKeyframe = s.format.Codec == frametrack.Codec_CODEC_H264_AVC && canForceKeyframe(s.fd)
	return nil
}

// Codec returns the negotiated capture codec.
func (s *Source) Codec() frametrack.Codec {
	return s.format.GetCodec()
}

// CanRequestKeyframe reports whether the device offers hardware keyframe control
// or JPEG on-demand group starts.
func (s *Source) CanRequestKeyframe() bool {
	return s.forceKeyframe || s.format.GetCodec() == frametrack.Codec_CODEC_JPEG
}

// ReadFrame waits for a decodable picture and returns bytes independent of the driver.
func (s *Source) ReadFrame(ctx context.Context) (*frametrack.PictureFormat, *track.Frame, error) {
	// Keep the mapping live until this read has finished.
	s.readMtx.Lock()
	defer s.readMtx.Unlock()
	stop := context.AfterFunc(ctx, s.signal)
	defer stop()

	// Wait for a frame, cancellation, or shutdown without a deadline timer.
	fds := []unix.PollFd{
		{Fd: int32(s.fd), Events: unix.POLLIN},   //nolint:gosec // Linux file descriptors are signed 32-bit ints.
		{Fd: int32(s.wake), Events: unix.POLLIN}, //nolint:gosec // Linux file descriptors are signed 32-bit ints.
	}
	for {
		// Check shutdown and cancellation before waiting for the driver.
		s.mtx.Lock()
		closed, requested := s.closed, s.keyframeRequested
		s.keyframeRequested = false
		s.mtx.Unlock()
		if closed {
			return nil, nil, io.EOF
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if requested {
			if s.format.GetCodec() == frametrack.Codec_CODEC_JPEG {
				s.jpegForceKeyframe = true
			} else {
				// A driver that refuses the request still supplies its natural IDRs.
				ctrl := setControl{id: forceKeyFrameControl}
				_ = ioctl(s.fd, ioctlReadWrite, vidiocSCtrl, &ctrl)
			}
		}

		// Block on the device and the wake descriptor.
		if _, err := unix.Poll(fds, -1); err != nil {
			if err == unix.EINTR {
				continue
			}
			return nil, nil, errors.Wrap(err, "wait for camera")
		}

		// Consume wake events, including cancellation from an earlier read.
		if fds[1].Revents != 0 {
			var value [8]byte
			if _, err := unix.Read(s.wake, value[:]); err != nil && err != unix.EAGAIN && err != unix.EINTR {
				return nil, nil, errors.Wrap(err, "read camera wake event")
			}
			continue
		}
		if fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return nil, nil, errors.New("camera capture stopped")
		}

		// Take one completed buffer, then return it to the driver.
		format, frame, err := s.dequeue()
		if err != nil {
			return nil, nil, err
		}
		if frame != nil {
			return format, frame, nil
		}
	}
}

// RequestKeyframe wakes the capture loop to request an IDR when supported, or
// starts a fresh JPEG group on the next captured frame.
func (s *Source) RequestKeyframe() {
	// Cameras without hardware keyframe control or JPEG use their own cadence.
	if !s.CanRequestKeyframe() {
		return
	}

	// Let the capture loop submit the ioctl without blocking a viewer.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if !s.closed && !s.keyframeRequested {
		s.keyframeRequested = true
		s.wakeReader()
	}
}

// Close interrupts a pending read, stops capture, and releases the device.
func (s *Source) Close() error {
	// Wake the reader before waiting for it to release its buffer.
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		return nil
	}
	s.closed = true
	s.wakeReader()
	s.mtx.Unlock()

	// Stop the driver before unmapping its capture buffers.
	s.readMtx.Lock()
	defer s.readMtx.Unlock()
	var err error
	if s.streaming {
		typ := uint32(captureType)
		err = ioctl(s.fd, ioctlWrite, vidiocStreamoff, &typ)
	}
	for _, buf := range s.buffers {
		err = stderrors.Join(err, unix.Munmap(buf))
	}
	return stderrors.Join(err, unix.Close(s.fd), unix.Close(s.wake))
}

// start maps and queues the buffers before transferring them to the driver.
func (s *Source) start() error {
	// Let the driver pick the number of buffers it can provide.
	req := requestBuffers{count: 4, typ: captureType, memory: mmapMemory}
	if err := ioctl(s.fd, ioctlReadWrite, vidiocReqbufs, &req); err != nil {
		return errors.Wrap(err, "allocate camera buffers")
	}
	if req.count == 0 {
		return errors.New("camera allocated no capture buffers")
	}
	s.buffers = make([][]byte, 0, req.count)

	// Map each buffer using its driver-supplied offset, then make it available.
	for index := range req.count {
		// Query and map the indexed buffer before queueing it.
		buf := captureBuffer{index: index, typ: captureType, memory: mmapMemory}
		if err := ioctl(s.fd, ioctlReadWrite, vidiocQuerybuf, &buf); err != nil {
			return errors.Wrap(err, "query camera buffer")
		}
		mapped, err := unix.Mmap(s.fd, int64(buf.offset), int(buf.length), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
		if err != nil {
			return errors.Wrap(err, "map camera buffer")
		}
		s.buffers = append(s.buffers, mapped)

		// Transfer ownership of the mapping to the camera until it has a frame.
		if err := ioctl(s.fd, ioctlReadWrite, vidiocQbuf, &buf); err != nil {
			return errors.Wrap(err, "queue camera buffer")
		}
	}

	// Enable capture once the camera has all its buffers.
	typ := uint32(captureType)
	if err := ioctl(s.fd, ioctlWrite, vidiocStreamon, &typ); err != nil {
		return errors.Wrap(err, "start camera capture")
	}
	s.streaming = true
	return nil
}

// dequeue builds one frame before the driver may overwrite its mapping.
func (s *Source) dequeue() (*frametrack.PictureFormat, *track.Frame, error) {
	// The driver can report readiness before a buffer is available.
	buf := captureBuffer{typ: captureType, memory: mmapMemory}
	err := ioctl(s.fd, ioctlReadWrite, vidiocDqbuf, &buf)
	if err == unix.EAGAIN {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, errors.Wrap(err, "dequeue camera buffer")
	}

	// For independent JPEG frames, drain any newer already-ready buffers so
	// stale frames queued in the V4L2 ring never add latency.
	if s.format.GetCodec() == frametrack.Codec_CODEC_JPEG {
		for {
			next := captureBuffer{typ: captureType, memory: mmapMemory}
			if dqErr := ioctl(s.fd, ioctlReadWrite, vidiocDqbuf, &next); dqErr != nil {
				break
			}
			old := captureBuffer{index: buf.index, typ: captureType, memory: mmapMemory}
			if qErr := ioctl(s.fd, ioctlReadWrite, vidiocQbuf, &old); qErr != nil {
				return nil, nil, errors.Wrap(qErr, "return skipped camera buffer")
			}
			buf = next
		}
	}

	// Bound the payload by the mapped buffer before decoding its metadata.
	if int64(buf.index) >= int64(len(s.buffers)) || int64(buf.used) > int64(len(s.buffers[buf.index])) {
		return nil, nil, errors.New("camera returned an invalid capture buffer")
	}
	format, frame := s.makeFrame(buf, s.buffers[buf.index][:buf.used])

	// Allow the next capture to use this buffer after the frame owns its bytes.
	buf = captureBuffer{index: buf.index, typ: captureType, memory: mmapMemory}
	if err := ioctl(s.fd, ioctlReadWrite, vidiocQbuf, &buf); err != nil {
		return nil, nil, errors.Wrap(err, "return camera buffer")
	}
	return format, frame, nil
}

// jpegKeyframeInterval bounds how many consecutive JPEG frames share one track
// group stream before opening a fresh group (~2s at 30 fps).
const jpegKeyframeInterval = 60

// makeFrame copies a complete JPEG or converts one H.264 access unit.
func (s *Source) makeFrame(buf captureBuffer, data []byte) (*frametrack.PictureFormat, *track.Frame) {
	// JPEG pictures can recover independently following a damaged buffer.
	// Burst-copy into cached memory in chunks and stop at EOI so trailing DMA
	// padding is never read or sent.
	damaged := len(data) == 0 || buf.flags&bufferError != 0
	if s.format.Codec == frametrack.Codec_CODEC_JPEG {
		if damaged {
			return nil, nil
		}
		keyframe := s.jpegGroupFrames == 0 || s.jpegGroupFrames >= jpegKeyframeInterval || s.jpegForceKeyframe
		if keyframe {
			s.jpegGroupFrames = 1
			s.jpegForceKeyframe = false
		} else {
			s.jpegGroupFrames++
		}
		var format *frametrack.PictureFormat
		if keyframe {
			format = s.format
		}
		return format, &track.Frame{
			CapturedAt: timestamp.New(time.Now()),
			Keyframe:   keyframe,
			Data:       copyTrimmedJPEG(&s.jpegScratch, data),
		}
	}

	// The H.264 group begins only at an IDR with its complete configuration.
	payload, description := s.avc.accessUnit(data, buf.sequence, damaged)
	if len(payload) == 0 {
		return nil, nil
	}
	var format *frametrack.PictureFormat
	if description != nil {
		format = &frametrack.PictureFormat{
			Codec:              s.format.Codec,
			Width:              s.format.Width,
			Height:             s.format.Height,
			DecoderDescription: description,
		}
	}
	return format, &track.Frame{
		CapturedAt: timestamp.New(time.Now()),
		Keyframe:   format != nil,
		Data:       payload,
	}
}

// signal wakes a pending read while the descriptor still belongs to the source.
func (s *Source) signal() {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if !s.closed {
		s.wakeReader()
	}
}

// wakeReader posts an event while mtx is held.
func (s *Source) wakeReader() {
	// An eventfd write of one wakes the reader. A full counter is already ready.
	value := [8]byte{}
	binary.NativeEndian.PutUint64(value[:], 1)
	for {
		if _, err := unix.Write(s.wake, value[:]); err != unix.EINTR {
			return
		}
	}
}

// jpegCopyChunk is the burst-copy chunk size when copying from uncached V4L2
// DMA buffers into L1-cached scratch memory.
const jpegCopyChunk = 8192

// copyTrimmedJPEG copies one JPEG picture from data into a newly allocated
// slice, truncated right after the JPEG EOI marker (0xFF 0xD9).
//
// V4L2 CSI drivers such as sun6i-csi return bytesused equal to the full DMA
// buffer size (e.g. 307 KiB for 640x480) in uncached DMA memory. Copying in
// burst chunks into scratch lets the marker walker run in L1 cache and stop at
// EOI (~28 KiB) without ever reading the trailing DMA padding.
func copyTrimmedJPEG(scratch *[]byte, data []byte) []byte {
	// Reject buffers too short to carry SOI and EOI markers.
	if len(data) < 4 {
		return bytes.Clone(data)
	}

	// Load the first chunk into reusable cached memory.
	buf := *scratch
	if cap(buf) < min(len(data), jpegCopyChunk) {
		buf = make([]byte, 0, min(len(data), jpegCopyChunk*4))
	}
	loaded := 0
	loadUntil := func(need int) bool {
		// Return early when cached bytes already cover need, or need exceeds data.
		if need <= loaded {
			return true
		}
		if need > len(data) {
			return false
		}

		// Grow the reusable scratch buffer if needed and burst-copy the next chunk.
		target := min(len(data), max(need, loaded+jpegCopyChunk))
		if cap(buf) < target {
			grown := make([]byte, loaded, max(target, cap(buf)*2))
			copy(grown, buf[:loaded])
			buf = grown
		}
		buf = buf[:target]
		copy(buf[loaded:target], data[loaded:target])
		loaded = target
		*scratch = buf
		return true
	}
	if !loadUntil(4) || buf[0] != 0xff || buf[1] != 0xd8 {
		return bytes.Clone(data)
	}

	// Walk JPEG markers in cached memory, skipping length-prefixed segments
	// (including APP thumbnails) and scanning entropy-coded data after SOS.
	for i := 2; loadUntil(i + 1); {
		if buf[i] != 0xff {
			i++
			continue
		}
		for loadUntil(i+1) && buf[i] == 0xff {
			i++
		}
		if !loadUntil(i + 1) {
			break
		}
		marker := buf[i]
		i++

		// Stop immediately at EOI; standalone markers carry no length.
		if marker == 0xd9 {
			return bytes.Clone(buf[:i])
		}
		if marker == 0x00 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd8) {
			continue
		}

		// Skip length-prefixed segments, then scan entropy data after SOS.
		if !loadUntil(i + 2) {
			break
		}
		segLen := int(buf[i])<<8 | int(buf[i+1])
		if segLen < 2 || !loadUntil(i+segLen) {
			break
		}
		i += segLen
		if marker == 0xda {
			// Scan cached entropy-coded bytes until a non-stuffed, non-restart marker.
			for loadUntil(i + 2) {
				idx := bytes.IndexByte(buf[i:loaded], 0xff)
				if idx < 0 {
					i = loaded
					continue
				}
				i += idx
				for loadUntil(i+1) && buf[i] == 0xff {
					i++
				}
				if !loadUntil(i + 1) {
					return bytes.Clone(data)
				}
				next := buf[i]
				if next == 0x00 || (next >= 0xd0 && next <= 0xd7) {
					i++
					continue
				}
				if next == 0xd9 {
					return bytes.Clone(buf[:i+1])
				}
				i--
				break
			}
		}
	}
	return bytes.Clone(data)
}

// _ is a type assertion.
var _ frametrack.Source = (*Source)(nil)
