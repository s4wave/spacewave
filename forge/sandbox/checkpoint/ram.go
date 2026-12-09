package forge_sandbox_checkpoint

import (
	"context"
	"io"
	"math"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

const (
	// DefaultRAMChunkSize is the default uncompressed chunk size (4 MiB) used
	// when streaming VM memory snapshots into content-addressed Hydra blocks.
	DefaultRAMChunkSize = 4 * 1024 * 1024
	// DefaultRAMBatchSize bounds how many compressed chunks are buffered before
	// flushing a PutBlockBatch call to Hydra so peak memory stays bounded.
	DefaultRAMBatchSize = 8
)

// RAMWriteStats summarizes the streaming chunked zstd RAM persistence result.
type RAMWriteStats struct {
	// Manifest describes the ordered content-addressed RAM chunks.
	Manifest *VmStateManifest
	// ManifestRef is the Hydra BlockRef storing the encoded VmStateManifest.
	ManifestRef *block.BlockRef
	// TotalChunks is the number of chunks streamed from the input reader.
	TotalChunks int
	// NewChunks is the number of chunks that were newly written to Hydra.
	NewChunks int
	// DeduplicatedChunks is the number of chunks that already existed in Hydra
	// and were reused without writing new bytes.
	DeduplicatedChunks int
	// UncompressedBytes is the total uncompressed RAM bytes streamed.
	UncompressedBytes uint64
	// CompressedBytes is the total compressed bytes across all chunks.
	CompressedBytes uint64
	// NewBlockBytesWritten is the total compressed bytes written for chunks
	// that did not already exist in Hydra.
	NewBlockBytesWritten uint64
}

// WriteRAMStream streams fixed-size chunks from r, compresses each chunk with
// zstd, and writes deduplicated content-addressed blocks to store in bounded
// batches without collecting the full RAM stream in memory.
//
// When chunkSize <= 0, DefaultRAMChunkSize is used.
func WriteRAMStream(
	ctx context.Context,
	r io.Reader,
	store block.StoreOps,
	chunkSize int,
) (*RAMWriteStats, error) {
	// Validate required reader and block store inputs.
	if r == nil {
		return nil, errors.New("sandbox checkpoint: RAM reader is required")
	}
	if store == nil {
		return nil, errors.New("sandbox checkpoint: block store is required")
	}
	if chunkSize <= 0 {
		chunkSize = DefaultRAMChunkSize
	}
	chunkSizeU32, err := checkedUint32(chunkSize)
	if err != nil {
		return nil, errors.Wrap(ErrRAMManifestInvalid, "chunk size exceeds uint32")
	}

	// Create one reusable single-threaded zstd encoder to keep memory bounded.
	enc, err := zstd.NewWriter(
		nil,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1),
	)
	if err != nil {
		return nil, errors.Wrap(err, "create zstd encoder")
	}
	defer enc.Close()

	// Prepare streaming chunk state and a bounded batch flush closure.
	stats := &RAMWriteStats{
		Manifest: &VmStateManifest{
			Codec:     CompressionCodec_COMPRESSION_CODEC_ZSTD,
			ChunkSize: chunkSizeU32,
		},
	}
	putOpts := &block.PutOpts{HashType: store.GetHashType()}
	readBuf := make([]byte, chunkSize)
	batch := make([]*block.PutBatchEntry, 0, DefaultRAMBatchSize)
	var offset uint64

	// Define the bounded batch flush helper for PutBlockBatch deduplication accounting.
	flushBatch := func() error {
		// Skip flushing when no chunks are buffered.
		if len(batch) == 0 {
			return nil
		}

		// Write the buffered batch to Hydra and tally new versus deduplicated chunks.
		existed, putErr := store.PutBlockBatch(ctx, batch)
		if putErr != nil {
			return errors.Wrap(putErr, "put RAM chunk batch")
		}
		for i, wasPresent := range existed {
			if wasPresent {
				stats.DeduplicatedChunks++
			} else {
				stats.NewChunks++
				stats.NewBlockBytesWritten += uint64(len(batch[i].Data))
			}
		}

		// Clear buffered slice references so compressed chunk bytes can be reclaimed.
		clear(batch)
		batch = batch[:0]
		return nil
	}

	// Stream fixed-size chunks from r, compressing and batching each chunk.
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, readErr := io.ReadFull(r, readBuf)
		if n > 0 {
			compressed := enc.EncodeAll(readBuf[:n], nil)
			ref, refErr := block.BuildBlockRef(compressed, putOpts)
			if refErr != nil {
				return nil, errors.Wrap(refErr, "hash compressed RAM chunk")
			}
			uncompressedU32, sizeErr := checkedUint32(n)
			if sizeErr != nil {
				return nil, errors.Wrap(ErrRAMManifestInvalid, "uncompressed chunk size exceeds uint32")
			}
			compressedU32, sizeErr := checkedUint32(len(compressed))
			if sizeErr != nil {
				return nil, errors.Wrap(ErrRAMManifestInvalid, "compressed chunk size exceeds uint32")
			}
			chunk := &VmStateChunk{
				BlockRef:         ref,
				UncompressedSize: uncompressedU32,
				CompressedSize:   compressedU32,
				Offset:           offset,
			}
			stats.Manifest.Chunks = append(stats.Manifest.Chunks, chunk)
			stats.Manifest.TotalUncompressedSize += uint64(n)
			stats.Manifest.TotalCompressedSize += uint64(len(compressed))
			stats.TotalChunks++
			stats.UncompressedBytes += uint64(n)
			stats.CompressedBytes += uint64(len(compressed))
			offset += uint64(n)

			batch = append(batch, &block.PutBatchEntry{
				Ref:       ref,
				Data:      compressed,
				RefsKnown: true,
			})
			if len(batch) >= DefaultRAMBatchSize {
				if err := flushBatch(); err != nil {
					return nil, err
				}
			}
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			return nil, errors.Wrap(readErr, "read RAM stream")
		}
	}

	// Flush any remaining compressed chunks before writing the manifest block.
	if err := flushBatch(); err != nil {
		return nil, err
	}

	// Persist the VmStateManifest as a Hydra block with all chunk refs tracked.
	manifestRef, _, err := block.PutBlock(ctx, store, stats.Manifest)
	if err != nil {
		return nil, errors.Wrap(err, "put VM state manifest block")
	}
	if _, err := store.Sync(ctx); err != nil {
		return nil, errors.Wrap(err, "sync RAM blocks")
	}
	stats.ManifestRef = manifestRef
	return stats, nil
}

// LoadRAMManifest loads and validates a VmStateManifest stored at manifestRef
// in Hydra.
func LoadRAMManifest(
	ctx context.Context,
	store block.StoreOps,
	manifestRef *block.BlockRef,
) (*VmStateManifest, error) {
	// Require a valid store and manifest block reference.
	if store == nil {
		return nil, errors.New("sandbox checkpoint: block store is required")
	}
	if manifestRef == nil || manifestRef.GetEmpty() {
		return nil, errors.Wrap(ErrRAMManifestInvalid, "manifest block ref is empty")
	}

	// Open a bounded read scope for the manifest lookup.
	readStore, rel, err := store.BeginReadOperation(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "begin manifest read operation")
	}
	defer rel()

	// Fetch and unmarshal the VmStateManifest protobuf block.
	data, found, err := readStore.GetBlock(ctx, manifestRef)
	if err != nil {
		return nil, errors.Wrap(err, "get VM state manifest block")
	}
	if !found {
		return nil, errors.Wrap(ErrCheckpointNotFound, "VM state manifest block not found")
	}
	manifest := &VmStateManifest{}
	if err := manifest.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal VM state manifest")
	}
	return manifest, nil
}

// ReadRAMStream streams and decompresses the chunks listed in manifest from
// store directly into w using O(1) chunk memory.
func ReadRAMStream(
	ctx context.Context,
	manifest *VmStateManifest,
	store block.StoreOps,
	w io.Writer,
) (uint64, error) {
	// Validate inputs and manifest codec before opening a read scope.
	if manifest == nil {
		return 0, errors.Wrap(ErrRAMManifestInvalid, "manifest is nil")
	}
	if store == nil {
		return 0, errors.New("sandbox checkpoint: block store is required")
	}
	if w == nil {
		return 0, errors.New("sandbox checkpoint: RAM writer is required")
	}
	if manifest.GetCodec() != CompressionCodec_COMPRESSION_CODEC_ZSTD {
		return 0, errors.Wrapf(ErrRAMManifestInvalid, "unsupported compression codec %v", manifest.GetCodec())
	}

	// Open a bounded read scope for streaming chunk lookups.
	readStore, rel, err := store.BeginReadOperation(ctx)
	if err != nil {
		return 0, errors.Wrap(err, "begin RAM read operation")
	}
	defer rel()

	// Create one reusable single-threaded zstd decoder for all chunks.
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return 0, errors.Wrap(err, "create zstd decoder")
	}
	defer dec.Close()

	// Stream each chunk in order, decompressing into a reused output buffer.
	var totalWritten uint64
	var outBuf []byte
	for idx, chunk := range manifest.GetChunks() {
		if err := ctx.Err(); err != nil {
			return totalWritten, err
		}
		ref := chunk.GetBlockRef()
		if ref == nil || ref.GetEmpty() {
			return totalWritten, errors.Wrapf(ErrRAMManifestInvalid, "chunk %d has empty block ref", idx)
		}
		compressed, found, err := readStore.GetBlock(ctx, ref)
		if err != nil {
			return totalWritten, errors.Wrapf(err, "get RAM chunk %d", idx)
		}
		if !found {
			return totalWritten, errors.Wrapf(ErrRAMChunkNotFound, "chunk %d", idx)
		}
		decompressed, err := dec.DecodeAll(compressed, outBuf[:0])
		if err != nil {
			return totalWritten, errors.Wrapf(err, "decompress RAM chunk %d", idx)
		}
		if uint64(len(decompressed)) != uint64(chunk.GetUncompressedSize()) {
			return totalWritten, errors.Wrapf(
				ErrRAMManifestInvalid,
				"chunk %d uncompressed size mismatch: got %d want %d",
				idx,
				len(decompressed),
				chunk.GetUncompressedSize(),
			)
		}
		if _, err := w.Write(decompressed); err != nil {
			return totalWritten, errors.Wrapf(err, "write RAM chunk %d", idx)
		}
		outBuf = decompressed
		totalWritten += uint64(len(decompressed))
	}
	return totalWritten, nil
}

// checkedUint32 converts a non-negative int within math.MaxUint32 to uint32.
func checkedUint32(v int) (uint32, error) {
	if v < 0 || int64(v) > math.MaxUint32 {
		return 0, errors.Errorf("value %d out of uint32 range", v)
	}
	return uint32(v), nil
}
