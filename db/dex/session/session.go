// Package dex_session provides shared block transfer session logic for DEX
// backends. It wraps a bifrost stream/packet.Session with chunked block
// transfer, size validation, and hash verification.
package dex_session

import (
	"io"
	"strconv"

	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// defaultChunkSize is the default chunk size in bytes (1KB).
const defaultChunkSize = 1024

// defaultMaxBlockSize is the default maximum block size in bytes (10MB).
//
// See block.MaxBlockSize for the rationale: 10 MiB is a sanity / DoS cap on a
// single wire-serialized block. Real block types (blob.Blob, byteslice chunks,
// IAVL nodes) are bounded by blob.DefChunkingMaxSize (768 KiB) and produce
// values well under this ceiling.
const defaultMaxBlockSize = block.MaxBlockSize

// sendBatchBytes bounds the block data SendBlock encodes for one write. The
// packet session copies a batch into one buffer, so this also bounds that
// buffer.
const sendBatchBytes = 256 << 10

// errEmptyChunk reports a chunk that carries no data and does not end its
// transfer. A peer could send them forever without reaching the declared size.
var errEmptyChunk = errors.New("empty chunk before the end of the transfer")

// DexSession wraps a stream/packet.Session for chunked block transfer.
type DexSession struct {
	sess      *stream_packet.Session
	chunkSize int
	maxBlock  uint64
}

// NewDexSession constructs a new DexSession wrapping the given stream.
// If chunkSize <= 0, uses the default chunk size (1KB).
// If maxBlockSize <= 0, uses the default max block size (10MB).
func NewDexSession(stream io.ReadWriteCloser, chunkSize int, maxBlockSize uint64) *DexSession {
	if chunkSize <= 0 {
		chunkSize = defaultChunkSize
	}
	if maxBlockSize <= 0 {
		maxBlockSize = defaultMaxBlockSize
	}

	// maxMessageSize must accommodate a single chunk plus proto framing
	// overhead. The session always chunks, so the largest single message is
	// chunkSize + BlockTransfer fields.
	maxMsg := uint32(chunkSize) + 1024 //nolint:gosec
	return &DexSession{
		sess:      stream_packet.NewSession(stream, maxMsg),
		chunkSize: chunkSize,
		maxBlock:  maxBlockSize,
	}
}

// SendInit sends an init message with the block reference and total size.
func (d *DexSession) SendInit(requestID uint64, ref *block.BlockRef, totalSize uint64) error {
	msg := &BlockTransfer{
		RequestId: requestID,
		Ref:       ref,
		TotalSize: totalSize,
	}
	return d.sess.SendMsg(msg)
}

// SendChunk sends a data chunk message.
func (d *DexSession) SendChunk(requestID uint64, data []byte, complete bool) error {
	msg := &BlockTransfer{
		RequestId: requestID,
		Data:      data,
		Complete:  complete,
	}
	return d.sess.SendMsg(msg)
}

// SendCancel sends a cancel message for the given request.
func (d *DexSession) SendCancel(requestID uint64) error {
	msg := &BlockTransfer{
		RequestId: requestID,
		Cancel:    true,
	}
	return d.sess.SendMsg(msg)
}

// SendError sends an error message for the given request.
func (d *DexSession) SendError(requestID uint64, errMsg string) error {
	msg := &BlockTransfer{
		RequestId: requestID,
		Error:     errMsg,
	}
	return d.sess.SendMsg(msg)
}

// ReadMessage reads the next BlockTransfer from the stream.
func (d *DexSession) ReadMessage() (*BlockTransfer, error) {
	msg := &BlockTransfer{}
	if err := d.sess.RecvMsg(msg); err != nil {
		return nil, err
	}
	return msg, nil
}

// SendBlock sends a complete block as Init + chunked data messages.
// The data is always chunked even if it fits in a single chunk, and empty data
// is one empty chunk. It writes the messages in batches of sendBatchBytes, so
// the number of writes depends on the block's size and not on the chunk size.
func (d *DexSession) SendBlock(requestID uint64, ref *block.BlockRef, data []byte) error {
	// Allocate one batch of messages, which each write reuses.
	chunks := max(1, (len(data)+d.chunkSize-1)/d.chunkSize)
	batchLen := min(1+chunks, max(1, sendBatchBytes/d.chunkSize))
	transfers := make([]BlockTransfer, batchLen)
	msgs := make([]protobuf_go_lite.Message, batchLen)
	for i := range transfers {
		msgs[i] = &transfers[i]
	}

	// Start the first batch with the block initialization message.
	transfers[0] = BlockTransfer{RequestId: requestID, Ref: ref, TotalSize: uint64(len(data))}
	n := 1

	// Fill each batch with chunks, writing it when full or at the last chunk.
	for i := range chunks {
		if n == batchLen {
			if err := d.sess.SendMsgs(msgs[:n]...); err != nil {
				return errors.Wrap(err, "send chunks")
			}
			n = 0
		}
		start := i * d.chunkSize
		transfers[n] = BlockTransfer{
			RequestId: requestID,
			Data:      data[start:min(start+d.chunkSize, len(data))],
			Complete:  i == chunks-1,
		}
		n++
	}
	return errors.Wrap(d.sess.SendMsgs(msgs[:n]...), "send chunks")
}

// ReceiveBlock reads a complete block from the stream (Init + chunks).
// If maxBlockSize is 0, uses the session default max block size.
// Returns the request ID, block reference, assembled data, and any error.
func (d *DexSession) ReceiveBlock(maxBlockSize uint64) (uint64, *block.BlockRef, []byte, error) {
	// Resolve the maximum accepted block size.
	if maxBlockSize == 0 {
		maxBlockSize = d.maxBlock
	}

	// Read and validate the initialization message.
	init, err := d.ReadMessage()
	if err != nil {
		return 0, nil, nil, errors.Wrap(err, "read init")
	}
	if init.GetRef().GetEmpty() {
		return init.GetRequestId(), nil, nil, errors.New("init message missing block ref")
	}
	if err := init.GetRef().Validate(false); err != nil {
		return init.GetRequestId(), nil, nil, errors.Wrap(err, "init message block ref")
	}
	if init.GetCancel() {
		return init.GetRequestId(), init.GetRef(), nil, errors.New("received cancel instead of init")
	}
	if init.GetError() != "" {
		return init.GetRequestId(), init.GetRef(), nil, errors.New(init.GetError())
	}

	// Validate the declared block size before retaining the transfer identity.
	totalSize := init.GetTotalSize()
	if totalSize > maxBlockSize {
		return init.GetRequestId(), init.GetRef(), nil, errors.Errorf(
			"block size %s exceeds max %s",
			strconv.FormatUint(totalSize, 10),
			strconv.FormatUint(maxBlockSize, 10),
		)
	}
	requestID := init.GetRequestId()
	ref := init.GetRef()

	// Allocate the block buffer and append chunks until the transfer is
	// complete, decoding each into the same message and data buffer.
	data := make([]byte, 0, int(totalSize)) //nolint:gosec
	var msg BlockTransfer
	for {
		msg = BlockTransfer{Data: msg.Data[:0]}
		if rerr := d.sess.RecvMsg(&msg); rerr != nil {
			return requestID, ref, nil, errors.Wrap(rerr, "read chunk")
		}
		if msg.GetCancel() {
			return requestID, ref, nil, errors.New("transfer cancelled")
		}
		if msg.GetError() != "" {
			return requestID, ref, nil, errors.New(msg.GetError())
		}
		if len(msg.GetData()) == 0 && !msg.GetComplete() {
			return requestID, ref, nil, errEmptyChunk
		}
		if size := uint64(len(data) + len(msg.GetData())); size > totalSize {
			return requestID, ref, nil, errors.Errorf(
				"accumulated data %s exceeds declared size %s",
				strconv.FormatUint(size, 10),
				strconv.FormatUint(totalSize, 10),
			)
		}
		data = append(data, msg.GetData()...)
		if msg.GetComplete() {
			break
		}
	}

	// Verify the assembled block hash before returning data.
	if err := ref.VerifyData(data, true); err != nil {
		return requestID, ref, nil, errors.Wrap(err, "block verification failed")
	}
	return requestID, ref, data, nil
}

// Close closes the underlying session stream.
func (d *DexSession) Close() error {
	return d.sess.Close()
}
