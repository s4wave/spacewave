package stream_packet

import (
	"encoding/binary"
	"io"
	"math"
	"sync"

	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/pkg/errors"
)

// ErrMessageTooLarge reports a frame rejected before allocating its payload.
var ErrMessageTooLarge = errors.New("packet message too large")

// maxPooledPacketBytes caps pooled send/recv scratch buffers so one-off giant
// payloads are not retained indefinitely in packetBufPool.
const maxPooledPacketBytes = 512 << 10

// packetBufPool reuses packet serialization and read scratch buffers across
// SendMsgs and RecvMsg calls so high-rate streams avoid per-frame allocations.
var packetBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 64<<10)
		return &b
	},
}

// getPacketBuf borrows a byte slice of length n from packetBufPool.
func getPacketBuf(n int) (*[]byte, []byte) {
	// Reuse a pooled buffer or grow capacity to fit n bytes.
	bp, _ := packetBufPool.Get().(*[]byte)
	if bp == nil {
		b := make([]byte, n)
		return &b, b
	}
	if cap(*bp) < n {
		*bp = make([]byte, n)
	}
	buf := (*bp)[:n]
	return bp, buf
}

// putPacketBuf returns bp to packetBufPool when within maxPooledPacketBytes.
func putPacketBuf(bp *[]byte) {
	if bp == nil || cap(*bp) > maxPooledPacketBytes {
		return
	}
	*bp = (*bp)[:0]
	packetBufPool.Put(bp)
}

// Session wraps a stream in a session.
type Session struct {
	io.ReadWriteCloser
	sendMtx        sync.Mutex
	readMtx        sync.Mutex
	maxMessageSize uint32
}

// NewSession builds a new session.
func NewSession(
	stream io.ReadWriteCloser,
	maxMessageSize uint32,
) *Session {
	return &Session{
		ReadWriteCloser: stream,
		maxMessageSize:  maxMessageSize,
	}
}

// SendMsg tries to send a message on the wire.
func (s *Session) SendMsg(msg protobuf_go_lite.Message) error {
	return s.SendMsgs(msg)
}

// SendMsgs sends messages in order with one write, so a stream whose writes
// each wait for its transport pays that wait once per batch.
func (s *Session) SendMsgs(msgs ...protobuf_go_lite.Message) error {
	// Measure and bound each serialized message using stack storage for small batches.
	var stackSizes [4]int
	sizes := stackSizes[:0]
	if len(msgs) > len(stackSizes) {
		sizes = make([]int, 0, len(msgs))
	}
	total := 0
	for _, msg := range msgs {
		sz := msg.SizeVT()
		if sz > math.MaxInt32 {
			return errors.New("message too large: exceeds maximum uint32 value")
		}
		sizes = append(sizes, sz)
		total += sz + 4
	}

	// Borrow a pooled packet buffer and marshal each length-prefixed payload.
	bp, pktBuf := getPacketBuf(total)
	defer putPacketBuf(bp)
	off := 0
	for i, msg := range msgs {
		size := sizes[i]
		binary.LittleEndian.PutUint32(pktBuf[off:off+4], uint32(size)) //nolint:gosec // size is bounded by the packet framing limit.
		off += 4
		if _, err := msg.MarshalToSizedBufferVT(pktBuf[off : off+size]); err != nil {
			return err
		}
		off += size
	}

	// Serialize writes under the session send lock.
	s.sendMtx.Lock()
	defer s.sendMtx.Unlock()

	// Write the complete packets to the underlying stream.
	if _, err := s.Write(pktBuf); err != nil {
		return err
	}
	return nil
}

// RecvMsg tries to receive a message on the wire.
func (s *Session) RecvMsg(msg protobuf_go_lite.Message) error {
	// Serialize reads under the session receive lock.
	var hdr [4]byte
	s.readMtx.Lock()
	defer s.readMtx.Unlock()

	// Read the fixed-size message length prefix.
	if _, err := io.ReadFull(s.ReadWriteCloser, hdr[:]); err != nil {
		return err
	}

	// Decode and validate the payload length.
	messageLen := binary.LittleEndian.Uint32(hdr[:])
	if messageLen > 0 {
		if messageLen > s.maxMessageSize {
			return errors.Wrapf(ErrMessageTooLarge, "message length %d exceeds limit %d", messageLen, s.maxMessageSize)
		}

		// Read into a pooled scratch buffer and decode the protobuf payload.
		bp, data := getPacketBuf(int(messageLen))
		defer putPacketBuf(bp)
		if _, err := io.ReadFull(s.ReadWriteCloser, data); err != nil {
			return err
		}

		return msg.UnmarshalVT(data)
	}

	// Reset the destination for an empty message.
	msg.Reset()
	return nil
}
