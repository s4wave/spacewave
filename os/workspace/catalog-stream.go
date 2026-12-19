package os_workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"

	"github.com/pkg/errors"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

const (
	// DefaultCatalogChunkBytes is the default chunk payload size (512 KiB),
	// sized to fit StarPC's 520 KiB pooled frame buffer without oversized frames.
	DefaultCatalogChunkBytes = 512 * 1024
	// MaxCatalogChunkBytes is the hard upper bound (1 MiB) accepted per chunk.
	MaxCatalogChunkBytes = 1024 * 1024
	// MaxCatalogTotalBytes is the hard upper bound (64 MiB) on reconstructed catalog bytes.
	MaxCatalogTotalBytes = 64 * 1024 * 1024
	// MaxCatalogChunks is the hard upper bound on chunks in a single catalog stream.
	MaxCatalogChunks = 4096
	// MaxUnaryCatalogBytes leaves framing headroom below StarPC's 10,000,000-byte
	// single-packet cap so unary GetCatalog returns an explicit oversize error.
	MaxUnaryCatalogBytes = 9_500_000
)

var (
	// ErrCatalogTooLarge reports that a catalog exceeds StarPC's unary packet
	// limit and must be fetched with StreamCatalog.
	ErrCatalogTooLarge = errors.New("os workspace: catalog exceeds StarPC unary limit; use StreamCatalog")
	// ErrInvalidCatalogChunk reports a framing, ordering, size, EOF, or digest
	// violation in a StreamCatalog chunk stream.
	ErrInvalidCatalogChunk = errors.New("os workspace: invalid catalog chunk stream")
)

// SendCatalogChunks serializes catalog without lossy compaction and emits
// ordered, bounded GetCatalogChunk frames via send.
func SendCatalogChunks(
	catalog *os_kconfig.DomainCatalog,
	chunkSize int,
	send func(*GetCatalogChunk) error,
) error {
	// Validate inputs and marshal the complete DomainCatalog losslessly.
	if catalog == nil {
		return errors.Wrap(ErrInvalidCatalogChunk, "catalog is nil")
	}
	if send == nil {
		return errors.Wrap(ErrInvalidCatalogChunk, "send callback is required")
	}
	if chunkSize <= 0 {
		chunkSize = DefaultCatalogChunkBytes
	}
	if chunkSize > MaxCatalogChunkBytes {
		return errors.Wrapf(ErrInvalidCatalogChunk, "chunk size %d exceeds maximum %d", chunkSize, MaxCatalogChunkBytes)
	}
	raw, err := catalog.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal domain catalog for stream")
	}
	if len(raw) == 0 {
		return errors.Wrap(ErrInvalidCatalogChunk, "serialized catalog is empty")
	}
	if len(raw) > MaxCatalogTotalBytes {
		return errors.Wrapf(ErrInvalidCatalogChunk, "serialized catalog size %d exceeds maximum %d", len(raw), MaxCatalogTotalBytes)
	}

	// Compute the full SHA-256 digest and bounded chunk count before sending.
	sum := sha256.Sum256(raw)
	payloadSHA := hex.EncodeToString(sum[:])
	totalBytes := uint64(len(raw))
	totalChunks := uint32((len(raw) + chunkSize - 1) / chunkSize) //nolint:gosec
	if totalChunks == 0 || totalChunks > MaxCatalogChunks {
		return errors.Wrapf(ErrInvalidCatalogChunk, "chunk count %d out of bounds [1..%d]", totalChunks, MaxCatalogChunks)
	}
	catalogDigest := catalog.GetCatalogDigest()

	// Emit ordered bounded slices with strict EOF on the final chunk only.
	for idx := uint32(0); idx < totalChunks; idx++ {
		start := int(idx) * chunkSize
		end := start + chunkSize
		if end > len(raw) {
			end = len(raw)
		}
		chunk := &GetCatalogChunk{
			ChunkIndex:    idx,
			TotalChunks:   totalChunks,
			TotalBytes:    totalBytes,
			PayloadSha256: payloadSHA,
			CatalogDigest: catalogDigest,
			Data:          raw[start:end],
			Eof:           idx == totalChunks-1,
		}
		if err := send(chunk); err != nil {
			return err
		}
	}
	return nil
}

// CatalogChunkAssembler reconstructs a complete os_kconfig.DomainCatalog from
// a strict, ordered, bounded sequence of GetCatalogChunk messages.
type CatalogChunkAssembler struct {
	// initialized records whether chunk 0 header invariants have been latched.
	initialized bool
	// done records whether the final EOF chunk has already been received.
	done bool
	// nextIndex is the exact next 0-based ChunkIndex expected.
	nextIndex uint32
	// totalChunks is the latched total chunk count from chunk 0.
	totalChunks uint32
	// totalBytes is the latched exact serialized byte length from chunk 0.
	totalBytes uint64
	// payloadSHA is the latched 64-char lowercase hex SHA-256 from chunk 0.
	payloadSHA string
	// catalogDigest is the latched DomainCatalog.catalog_digest from chunk 0.
	catalogDigest string
	// buf holds the single pre-allocated destination buffer of length totalBytes.
	buf []byte
	// written tracks how many bytes have been copied into buf so far.
	written uint64
}

// NewCatalogChunkAssembler constructs a fresh strict catalog stream assembler.
func NewCatalogChunkAssembler() *CatalogChunkAssembler {
	return &CatalogChunkAssembler{}
}

// Add validates one incoming GetCatalogChunk against ordering, header
// consistency, per-chunk bounds, total-byte bounds, and EOF rules, copying its
// bytes into the pre-allocated reassembly buffer.
func (a *CatalogChunkAssembler) Add(chunk *GetCatalogChunk) error {
	// Reject nil chunks and any trailing chunk arriving after EOF.
	if chunk == nil {
		return errors.Wrap(ErrInvalidCatalogChunk, "chunk is nil")
	}
	if a.done {
		return errors.Wrapf(ErrInvalidCatalogChunk, "unexpected chunk %d after eof", chunk.GetChunkIndex())
	}

	// Latch and validate stream-wide header bounds on chunk 0, or verify header consistency.
	if !a.initialized {
		if err := a.latchHeader(chunk); err != nil {
			return err
		}
	} else if err := a.verifyHeader(chunk); err != nil {
		return err
	}

	// Enforce strict sequential ordering, EOF placement, and per-chunk size bounds.
	idx := chunk.GetChunkIndex()
	if idx != a.nextIndex {
		return errors.Wrapf(ErrInvalidCatalogChunk, "out-of-order chunk index %d, expected %d", idx, a.nextIndex)
	}
	wantEOF := idx == a.totalChunks-1
	if chunk.GetEof() != wantEOF {
		return errors.Wrapf(ErrInvalidCatalogChunk, "chunk %d/%d eof=%v, expected %v", idx, a.totalChunks, chunk.GetEof(), wantEOF)
	}
	data := chunk.GetData()
	if len(data) == 0 || len(data) > MaxCatalogChunkBytes {
		return errors.Wrapf(ErrInvalidCatalogChunk, "chunk %d size %d out of bounds [1..%d]", idx, len(data), MaxCatalogChunkBytes)
	}
	if a.written+uint64(len(data)) > a.totalBytes {
		return errors.Wrapf(ErrInvalidCatalogChunk, "chunk %d overflows total_bytes %d", idx, a.totalBytes)
	}

	// Copy chunk bytes into the pre-allocated buffer and advance cursor state.
	copy(a.buf[a.written:], data)
	a.written += uint64(len(data))
	a.nextIndex++
	if wantEOF {
		a.done = true
	}
	return nil
}

// latchHeader validates and records chunk 0's bounded metadata and allocates
// the exact reassembly buffer once.
func (a *CatalogChunkAssembler) latchHeader(chunk *GetCatalogChunk) error {
	// Validate total chunk count, total byte size, and SHA-256 format.
	totalChunks := chunk.GetTotalChunks()
	if totalChunks == 0 || totalChunks > MaxCatalogChunks {
		return errors.Wrapf(ErrInvalidCatalogChunk, "total_chunks %d out of bounds [1..%d]", totalChunks, MaxCatalogChunks)
	}
	totalBytes := chunk.GetTotalBytes()
	if totalBytes == 0 || totalBytes > MaxCatalogTotalBytes {
		return errors.Wrapf(ErrInvalidCatalogChunk, "total_bytes %d out of bounds [1..%d]", totalBytes, MaxCatalogTotalBytes)
	}
	payloadSHA := strings.TrimSpace(chunk.GetPayloadSha256())
	if !isLowerHexSHA256(payloadSHA) {
		return errors.Wrapf(ErrInvalidCatalogChunk, "invalid payload_sha256 %q", payloadSHA)
	}

	// Latch stream metadata and allocate one exact-size buffer.
	a.initialized = true
	a.totalChunks = totalChunks
	a.totalBytes = totalBytes
	a.payloadSHA = payloadSHA
	a.catalogDigest = chunk.GetCatalogDigest()
	a.buf = make([]byte, int(totalBytes)) //nolint:gosec
	return nil
}

// verifyHeader confirms chunk repeats chunk 0's immutable stream metadata.
func (a *CatalogChunkAssembler) verifyHeader(chunk *GetCatalogChunk) error {
	// Reject any mid-stream mutation of chunk count, byte count, or digests.
	if chunk.GetTotalChunks() != a.totalChunks {
		return errors.Wrapf(ErrInvalidCatalogChunk, "total_chunks changed from %d to %d", a.totalChunks, chunk.GetTotalChunks())
	}
	if chunk.GetTotalBytes() != a.totalBytes {
		return errors.Wrapf(ErrInvalidCatalogChunk, "total_bytes changed from %d to %d", a.totalBytes, chunk.GetTotalBytes())
	}
	if strings.TrimSpace(chunk.GetPayloadSha256()) != a.payloadSHA {
		return errors.Wrapf(ErrInvalidCatalogChunk, "payload_sha256 changed mid-stream")
	}
	if chunk.GetCatalogDigest() != a.catalogDigest {
		return errors.Wrapf(ErrInvalidCatalogChunk, "catalog_digest changed mid-stream")
	}
	return nil
}

// Finish verifies stream completeness, SHA-256 payload integrity, protobuf
// decoding, and CatalogDigest parity, returning the reconstructed DomainCatalog
// and its verified raw bytes.
func (a *CatalogChunkAssembler) Finish() (*os_kconfig.DomainCatalog, []byte, error) {
	// Require EOF and exact chunk and byte count completion.
	if !a.initialized || !a.done || a.nextIndex != a.totalChunks {
		return nil, nil, errors.Wrapf(ErrInvalidCatalogChunk, "truncated stream: received %d/%d chunks", a.nextIndex, a.totalChunks)
	}
	if a.written != a.totalBytes {
		return nil, nil, errors.Wrapf(ErrInvalidCatalogChunk, "byte count mismatch: received %d, expected %d", a.written, a.totalBytes)
	}

	// Verify exact cryptographic payload integrity before decoding protobuf.
	sum := sha256.Sum256(a.buf)
	gotSHA := hex.EncodeToString(sum[:])
	if gotSHA != a.payloadSHA {
		return nil, nil, errors.Wrapf(ErrInvalidCatalogChunk, "payload sha256 mismatch: got %s, want %s", gotSHA, a.payloadSHA)
	}
	cat := new(os_kconfig.DomainCatalog)
	if err := cat.UnmarshalVT(a.buf); err != nil {
		return nil, nil, errors.Wrapf(ErrInvalidCatalogChunk, "unmarshal domain catalog: %v", err)
	}
	if a.catalogDigest != "" && cat.GetCatalogDigest() != a.catalogDigest {
		return nil, nil, errors.Wrapf(ErrInvalidCatalogChunk, "catalog_digest mismatch: decoded %q, header %q", cat.GetCatalogDigest(), a.catalogDigest)
	}
	return cat, a.buf, nil
}

// GetCatalogStreamed invokes StreamCatalog on client and strictly reconstructs
// the complete lossless GetCatalogResponse with SHA-256 verification.
func GetCatalogStreamed(
	ctx context.Context,
	client SRPCWorkspaceAuthoringServiceClient,
	req *GetCatalogRequest,
) (*GetCatalogResponse, error) {
	// Open the server-streaming catalog RPC.
	if client == nil {
		return nil, errors.New("os workspace: authoring client is required")
	}
	strm, err := client.StreamCatalog(ctx, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = strm.Close() }()

	// Read and validate every ordered chunk until clean stream EOF.
	asm := NewCatalogChunkAssembler()
	for {
		chunk, rerr := strm.Recv()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, rerr
		}
		if err := asm.Add(chunk); err != nil {
			return nil, err
		}
	}
	cat, _, err := asm.Finish()
	if err != nil {
		return nil, err
	}
	return &GetCatalogResponse{Catalog: cat}, nil
}

// isLowerHexSHA256 reports whether s is a 64-character lowercase hex string.
func isLowerHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
