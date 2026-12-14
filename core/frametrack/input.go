package frametrack

import (
	"io"
	"math"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/track"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// InputStream wraps one reused packet session over a display control stream so
// high-rate pointer moves, keys, and FrameAcks allocate zero sessions per event.
type InputStream struct {
	// session is the single length-prefixed protobuf framing session.
	session *stream_packet.Session
}

// NewInputStream creates a reused packet framing session over control.
func NewInputStream(control io.ReadWriteCloser) *InputStream {
	return &InputStream{
		session: stream_packet.NewSession(control, track.MaxControlMessageSize),
	}
}

// Read reads and validates one display input event from the control stream.
func (s *InputStream) Read() (*Input, error) {
	// Decode one bounded packet so a malformed event cannot reach the source.
	input := new(Input)
	if err := s.session.RecvMsg(input); err != nil {
		return nil, err
	}
	if err := input.Validate(); err != nil {
		return nil, err
	}
	return input, nil
}

// Write validates and sends one display input event on the control stream.
func (s *InputStream) Write(input *Input) error {
	// Keep invalid events and oversized packets off the stream.
	if err := input.Validate(); err != nil {
		return err
	}
	if input.SizeVT() > track.MaxControlMessageSize {
		return errors.New("display input is too large")
	}

	// Use the same packet framing as the subscription.
	return s.session.SendMsg(input)
}

// ReadInput reads one display input event from an admitted control stream.
func ReadInput(control io.ReadWriteCloser) (*Input, error) {
	return NewInputStream(control).Read()
}

// WriteInput sends an event after the subscription on a display control stream.
// The caller serializes writes to the control stream.
func WriteInput(control io.ReadWriteCloser, input *Input) error {
	return NewInputStream(control).Write(input)
}

// maxScrollDelta bounds one scroll event's horizontal or vertical CSS pixel delta.
const maxScrollDelta = 10000

// Validate checks that the event carries a valid pointer, key, scroll, frame ack, or resize.
func (i *Input) Validate() error {
	switch event := i.GetEvent().(type) {
	case *Input_Pointer:
		if p := event.Pointer; p != nil && p.X >= 0 && p.X <= 1 && p.Y >= 0 && p.Y <= 1 {
			return nil
		}
		return errors.New("pointer is outside the display")
	case *Input_Key:
		if k := event.Key; k != nil && (k.Code != "" || k.Key != "") {
			return nil
		}
		return errors.New("display input is missing its key")
	case *Input_Ack:
		if event.Ack != nil {
			return nil
		}
		return errors.New("display input is missing its frame ack")
	case *Input_Resize:
		if r := event.Resize; r != nil && r.Width > 0 && r.Height > 0 {
			return nil
		}
		return errors.New("display resize requires positive dimensions")
	case *Input_Scroll:
		if sc := event.Scroll; sc != nil &&
			isFiniteBounded(float64(sc.DeltaX), maxScrollDelta) &&
			isFiniteBounded(float64(sc.DeltaY), maxScrollDelta) {
			return nil
		}
		return errors.New("display scroll delta is out of range")
	default:
		return errors.New("display input is missing its event")
	}
}

// isFiniteBounded reports whether v is finite and within [-limit, limit].
func isFiniteBounded(v, limit float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) <= limit
}
