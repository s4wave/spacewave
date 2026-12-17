package stream_packet

import (
	"encoding/binary"
	"io"
	"math"
	"net"
	"slices"
	"sync"

	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/pkg/errors"
)

// ErrMessageTooLarge reports a frame rejected before allocating its payload.
var ErrMessageTooLarge = errors.New("packet message too large")

// maxPooledPacketBytes caps pooled send/recv scratch buffers so one-off giant
// payloads are not retained indefinitely in packetBufPool.
const maxPooledPacketBytes = 512 << 10

// packetBufPool reuses packet read scratch buffers across RecvMsg calls so
// high-rate streams avoid per-frame allocations.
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

// minSplitPayloadBytes is the smallest payload a SplitMessage sends from the
// caller's slice. Below it, copying into the send buffer costs less than the
// extra write.
const minSplitPayloadBytes = 16 << 10

// SplitMessage is a message that can encode itself without copying one large
// bytes field, so SendMsgs writes that field straight from the caller's slice.
//
// The encoding is head || payload || tail, byte for byte what MarshalVT
// returns, where payload is the whole value of the large bytes field: head ends
// with the field's tag and length prefix, and tail holds every field after it.
// Fields are encoded in ascending field number order, so a message whose large
// field is not last has a non-empty tail.
type SplitMessage interface {
	protobuf_go_lite.Message

	// PayloadVT returns the large field's value, aliasing the message's own
	// storage. The session never modifies or retains it.
	PayloadVT() []byte
	// AppendSplitVT appends head then tail to dst, without the payload, and
	// returns the extended slice and the length of the appended head. It must
	// append exactly SizeVT()-len(PayloadVT()) bytes.
	AppendSplitVT(dst []byte) (out []byte, headLen int, err error)
}

// sendScratch is the reusable send state of one SendMsgs call: the bytes the
// session encodes itself and the ordered segments to write.
//
// It is borrowed from sendScratchPool for one call and never shared between
// calls, so nothing in it needs a lock.
type sendScratch struct {
	// buf holds length prefixes and every encoded byte except split payloads.
	buf []byte
	// parts are the segments to write in order: runs of buf and split payloads.
	parts net.Buffers
	// out is the copy of parts handed to WriteTo, which advances it.
	out net.Buffers
}

// sendScratchPool reuses sendScratch across SendMsgs calls.
var sendScratchPool = sync.Pool{
	New: func() any {
		return &sendScratch{buf: make([]byte, 0, 4<<10), parts: make(net.Buffers, 0, 8)}
	},
}

// getSendScratch borrows an empty sendScratch whose buf holds n bytes without growing.
func getSendScratch(n int) *sendScratch {
	// Reuse a pooled scratch or build one.
	sc, _ := sendScratchPool.Get().(*sendScratch)
	if sc == nil {
		sc = &sendScratch{}
	}

	// Grow the buffer to hold n bytes.
	if cap(sc.buf) < n {
		sc.buf = make([]byte, 0, n)
	}
	return sc
}

// putSendScratch returns sc to the pool. It drops the references to caller
// payloads, so the pool never pins them, and an oversized buffer.
func putSendScratch(sc *sendScratch) {
	// Drop the references to caller payloads and cap oversized part slices.
	clear(sc.parts)
	if cap(sc.parts) > 256 {
		sc.parts = nil
	} else {
		sc.parts = sc.parts[:0]
	}
	sc.out = nil

	// Drop an oversized buffer and pool the rest.
	if cap(sc.buf) > maxPooledPacketBytes {
		sc.buf = nil
	}
	sc.buf = sc.buf[:0]
	sendScratchPool.Put(sc)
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

// SendMsgs sends messages in order with one locked write, so a stream whose
// writes each wait for its transport pays that wait once per batch.
//
// Wire format: each message is a 4-byte little-endian length of its protobuf
// encoding, then that encoding, exactly as MarshalVT returns it.
//
// Copying: a message encodes into a pooled buffer, except that a SplitMessage
// with a payload of at least minSplitPayloadBytes leaves the payload in the
// caller's slice and the session writes it from there as its own segment.
// Segments go out as one net.Buffers write under sendMtx, so batches never
// interleave. The payload must not change until SendMsgs returns, and the
// session does not retain it after.
func (s *Session) SendMsgs(msgs ...protobuf_go_lite.Message) error {
	// Measure each message, using stack storage for small batches, and find
	// the payloads that go out uncopied.
	var stackSizes [4]int
	var stackPayloads [4][]byte
	sizes, payloads := stackSizes[:0], stackPayloads[:0]
	if len(msgs) > len(stackSizes) {
		sizes, payloads = make([]int, 0, len(msgs)), make([][]byte, 0, len(msgs))
	}
	need := 0
	for _, msg := range msgs {
		sz := msg.SizeVT()
		if sz > math.MaxInt32 {
			return errors.New("message too large: exceeds maximum uint32 value")
		}
		var payload []byte
		if split, ok := msg.(SplitMessage); ok {
			if p := split.PayloadVT(); len(p) >= minSplitPayloadBytes && len(p) <= sz {
				payload = p
			}
		}
		sizes = append(sizes, sz)
		payloads = append(payloads, payload)
		need += 4 + sz - len(payload)
	}

	// Borrow the scratch buffer, sized so appends never reallocate it.
	sc := getSendScratch(need)
	defer putSendScratch(sc)

	// Encode each message, cutting a segment boundary around each split payload.
	pending := 0
	for i, msg := range msgs {
		size, payload := sizes[i], payloads[i]
		sc.buf = binary.LittleEndian.AppendUint32(sc.buf, uint32(size)) //nolint:gosec // size is bounded by the packet framing limit.
		start := len(sc.buf)

		// Encode the whole message into the buffer when it has no split payload.
		if payload == nil {
			sc.buf = slices.Grow(sc.buf, size)[:start+size]
			if _, err := msg.MarshalToSizedBufferVT(sc.buf[start:]); err != nil {
				return err
			}
			continue
		}

		// Append the head and tail, then write the payload between them.
		var headLen int
		var err error
		sc.buf, headLen, err = msg.(SplitMessage).AppendSplitVT(sc.buf)
		if err != nil {
			return err
		}
		if len(sc.buf)-start != size-len(payload) || headLen < 0 || headLen > len(sc.buf)-start {
			return errors.New("split message encoded an unexpected size")
		}
		sc.parts = append(sc.parts, sc.buf[pending:start+headLen], payload)
		pending = start + headLen
	}

	// Close the segment holding the last bytes encoded into the buffer.
	if pending < len(sc.buf) || len(sc.parts) == 0 {
		sc.parts = append(sc.parts, sc.buf[pending:])
	}

	// Serialize writes under the session send lock.
	s.sendMtx.Lock()
	defer s.sendMtx.Unlock()

	// Write the segments in order. WriteTo advances the net.Buffers it is
	// given as it writes, so it gets a copy of the slice header in sc.out: sc.parts stays
	// whole for putSendScratch to clear. It never modifies the bytes of a segment.
	if len(sc.parts) == 1 {
		_, err := s.Write(sc.parts[0])
		return err
	}
	sc.out = sc.parts
	_, err := sc.out.WriteTo(s.ReadWriteCloser)
	return err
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
