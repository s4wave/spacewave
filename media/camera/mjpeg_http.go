//go:build !js

package camera

import (
	"bytes"
	"context"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"sync"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
)

// maxHTTPMJPEGFrameBytes bounds one JPEG frame read from an HTTP MJPEG stream.
const maxHTTPMJPEGFrameBytes = 8 * 1024 * 1024

// httpMJPEGSource reads JPEG frames from an HTTP multipart/x-mixed-replace stream.
type httpMJPEGSource struct {
	// url is the HTTP(S) MJPEG stream endpoint.
	url string
	// client performs HTTP requests with caller context cancellation.
	client *http.Client

	// mtx guards closed, resp, and reader across Close and ReadFrame.
	mtx sync.Mutex
	// closed reports whether Close was called.
	closed bool
	// resp is the active HTTP response body.
	resp *http.Response
	// reader reads multipart JPEG frames from resp.Body.
	reader *multipart.Reader
	// format caches the last parsed JPEG dimensions.
	format *frametrack.PictureFormat
}

// newHTTPMJPEGSource constructs a frametrack.Source for an HTTP MJPEG URL.
func newHTTPMJPEGSource(url string) frametrack.Source {
	return &httpMJPEGSource{
		url:    url,
		client: &http.Client{},
	}
}

// CanRequestKeyframe reports true because every JPEG frame is a keyframe.
func (*httpMJPEGSource) CanRequestKeyframe() bool {
	return true
}

// RequestKeyframe is a no-op because every JPEG frame is already a keyframe.
func (*httpMJPEGSource) RequestKeyframe() {}

// Close terminates any active HTTP stream.
func (s *httpMJPEGSource) Close() error {
	// Mark closed and close the active response body under the lock.
	s.mtx.Lock()
	s.closed = true
	resp := s.resp
	s.resp = nil
	s.reader = nil
	s.mtx.Unlock()
	if resp != nil {
		return resp.Body.Close()
	}
	return nil
}

// ReadFrame returns the next JPEG frame from the HTTP MJPEG stream.
func (s *httpMJPEGSource) ReadFrame(ctx context.Context) (*frametrack.PictureFormat, *track.Frame, error) {
	// Reconnect on stream EOF or transient read error until ctx ends.
	for {
		reader, err := s.ensureReader(ctx)
		if err != nil {
			return nil, nil, err
		}
		part, err := reader.NextPart()
		if err != nil {
			s.resetStream()
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(part, maxHTTPMJPEGFrameBytes+1))
		_ = part.Close()
		if err != nil || len(raw) == 0 || len(raw) > maxHTTPMJPEGFrameBytes {
			continue
		}

		// Trim trailing zero-padding that hardware JPEG sensors may append after EOI.
		data := trimJPEGPadding(raw)
		format, err := s.formatForJPEG(data)
		if err != nil {
			continue
		}
		return format, &track.Frame{
			Data:       data,
			Keyframe:   true,
			CapturedAt: timestamp.Now(),
		}, nil
	}
}

// ensureReader returns the active multipart reader or opens a new HTTP stream.
func (s *httpMJPEGSource) ensureReader(ctx context.Context) (*multipart.Reader, error) {
	// Return the existing reader when open.
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		return nil, io.EOF
	}
	if s.reader != nil {
		r := s.reader
		s.mtx.Unlock()
		return r, nil
	}
	s.mtx.Unlock()

	// Dial the MJPEG endpoint with ctx bound to the request.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, errors.Wrap(err, "build mjpeg request")
	}
	resp, err := s.client.Do(req) //nolint:gosec // operator explicitly configured the camera stream URL
	if err != nil {
		return nil, errors.Wrap(err, "dial mjpeg stream")
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, errors.Errorf("mjpeg stream status %d", resp.StatusCode)
	}
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" {
		_ = resp.Body.Close()
		return nil, errors.New("mjpeg stream missing multipart boundary")
	}
	reader := multipart.NewReader(resp.Body, params["boundary"])

	// Install the reader unless Close raced with dialing.
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		_ = resp.Body.Close()
		return nil, io.EOF
	}
	s.resp = resp
	s.reader = reader
	s.mtx.Unlock()
	return reader, nil
}

// resetStream closes the current HTTP response so the next ReadFrame reconnects.
func (s *httpMJPEGSource) resetStream() {
	// Clear and close the current stream under the lock.
	s.mtx.Lock()
	resp := s.resp
	s.resp = nil
	s.reader = nil
	s.mtx.Unlock()
	if resp != nil {
		_ = resp.Body.Close()
	}

	// Brief backoff prevents tight reconnect loops if the endpoint is restarting.
	//gostyle:timer external
	time.Sleep(250 * time.Millisecond)
}

// formatForJPEG returns a cached PictureFormat matching data's JPEG dimensions.
func (s *httpMJPEGSource) formatForJPEG(data []byte) (*frametrack.PictureFormat, error) {
	// Decode only the JPEG header to inspect width and height.
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 65535 || cfg.Height > 65535 {
		return nil, errors.New("invalid jpeg header")
	}
	w, h := uint32(cfg.Width), uint32(cfg.Height) //nolint:gosec // bounded to 1..65535 above
	if s.format != nil && s.format.GetWidth() == w && s.format.GetHeight() == h {
		return s.format, nil
	}
	s.format = &frametrack.PictureFormat{
		Codec:  frametrack.Codec_CODEC_JPEG,
		Width:  w,
		Height: h,
	}
	return s.format, nil
}

// trimJPEGPadding strips trailing bytes after the final JPEG EOI marker (0xFF 0xD9).
func trimJPEGPadding(data []byte) []byte {
	// Return data trimmed through the last EOI marker when present.
	if idx := bytes.LastIndex(data, []byte{0xff, 0xd9}); idx >= 0 {
		return data[:idx+2]
	}
	return data
}
