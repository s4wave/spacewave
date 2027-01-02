package framedstream

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"sync"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
)

// MaxMessageSize is the max message size in bytes.
var MaxMessageSize uint32 = 10 * 1024 * 1024 // 10MB

// maxRetainedReadBufCap bounds the read buffer capacity kept across frames so
// one large frame does not pin a multi-megabyte backing array after draining.
const maxRetainedReadBufCap = 64 * 1024

// Stream wraps an io.ReadWriteCloser to implement rpcstream.RpcStream.
// Uses LittleEndian uint32 length-prefix framing for messages.
type Stream struct {
	ctx context.Context
	rwc io.ReadWriteCloser

	readMtx sync.Mutex
	readBuf bytes.Buffer
	readTmp []byte

	writeMtx    sync.Mutex
	writeLenBuf [4]byte
}

// New creates a new framed Stream.
func New(ctx context.Context, rwc io.ReadWriteCloser) *Stream {
	return &Stream{
		ctx: ctx,
		rwc: rwc,
	}
}

// Context returns the stream context.
func (s *Stream) Context() context.Context {
	return s.ctx
}

// MsgSend sends a protobuf message to the remote.
func (s *Stream) MsgSend(msg srpc.Message) error {
	data, err := msg.MarshalVT()
	if err != nil {
		return err
	}
	return s.writeFramedData(data)
}

// MsgRecv receives a protobuf message from the remote.
func (s *Stream) MsgRecv(msg srpc.Message) error {
	data, err := s.readFramedData()
	if err != nil {
		return err
	}
	return msg.UnmarshalVT(data)
}

// CloseSend signals to the remote that the stream will no longer send messages.
func (s *Stream) CloseSend() error {
	return nil
}

// Close closes the stream.
func (s *Stream) Close() error {
	return s.rwc.Close()
}

// Send sends an RpcStreamPacket.
func (s *Stream) Send(pkt *rpcstream.RpcStreamPacket) error {
	return s.MsgSend(pkt)
}

// Recv receives an RpcStreamPacket.
func (s *Stream) Recv() (*rpcstream.RpcStreamPacket, error) {
	pkt := &rpcstream.RpcStreamPacket{}
	if err := s.MsgRecv(pkt); err != nil {
		return nil, err
	}
	return pkt, nil
}

// SendRaw writes raw bytes with length-prefix framing.
func (s *Stream) SendRaw(data []byte) error {
	return s.writeFramedData(data)
}

// RecvRaw reads a length-prefixed frame and returns the raw bytes.
func (s *Stream) RecvRaw() ([]byte, error) {
	return s.readFramedData()
}

// writeFramedData writes data with a LittleEndian uint32 length prefix.
func (s *Stream) writeFramedData(data []byte) error {
	// Serialize each frame so concurrent sends cannot interleave prefix and payload.
	s.writeMtx.Lock()
	defer s.writeMtx.Unlock()

	// Reject lengths the four-byte frame prefix cannot encode or a receiver
	// will refuse before writing the header.
	if uint64(len(data)) > uint64(^uint32(0)) {
		return errors.New("data size exceeds maximum uint32 value")
	}
	if uint64(len(data)) > uint64(MaxMessageSize) {
		return io.ErrShortBuffer
	}

	// Write the payload length as a little-endian frame prefix.
	binary.LittleEndian.PutUint32(s.writeLenBuf[:], uint32(len(data))) //nolint:gosec
	if _, err := s.rwc.Write(s.writeLenBuf[:]); err != nil {
		return err
	}

	// Write the payload after its length prefix.
	if _, err := s.rwc.Write(data); err != nil {
		return err
	}

	return nil
}

// readFramedData reads a length-prefixed frame.
func (s *Stream) readFramedData() ([]byte, error) {
	// Serialize readers because Stream retains a shared frame buffer.
	s.readMtx.Lock()
	defer s.readMtx.Unlock()

	// Read the complete four-byte header before decoding its length.
	if err := s.readUntil(4); err != nil {
		return nil, err
	}

	// Decode the header and reject payloads above the configured limit.
	lenBuf := s.readBuf.Next(4)
	msgLen := binary.LittleEndian.Uint32(lenBuf)
	if msgLen > MaxMessageSize {
		return nil, io.ErrShortBuffer
	}

	// Buffer the complete payload before returning the frame bytes.
	if err := s.readUntil(int(msgLen)); err != nil {
		return nil, err
	}

	// Release oversized backing storage once the read buffer drains.
	frame := s.readBuf.Next(int(msgLen))
	if s.readBuf.Len() == 0 && s.readBuf.Cap() > maxRetainedReadBufCap {
		frame = bytes.Clone(frame)
		s.readBuf = bytes.Buffer{}
	}
	return frame, nil
}

// readUntil reads from the underlying connection until the buffer has at least n bytes.
func (s *Stream) readUntil(n int) error {
	if s.readBuf.Len() >= n {
		return nil
	}
	if s.readTmp == nil {
		s.readTmp = make([]byte, 4096)
	}
	for s.readBuf.Len() < n {
		nr, err := s.rwc.Read(s.readTmp)
		if nr > 0 {
			s.readBuf.Write(s.readTmp[:nr])
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// _ is a type assertion
var _ rpcstream.RpcStream = (*Stream)(nil)
