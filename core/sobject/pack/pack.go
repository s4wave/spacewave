package pack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// PackFormatVersion is the current sneakernet pack archive format version.
	PackFormatVersion uint32 = 1

	// manifestKey stores the SOSneakernetPackManifest protobuf inside the kvfile.
	// The leading 0x00 byte guarantees disjointness from protobuf BlockKey(h) keys.
	manifestKey = "\x00sneakernet/manifest/v1"

	// stateKey stores the marshaled SOState protobuf inside the kvfile.
	stateKey = "\x00sneakernet/state/v1"

	// configChangePrefix prefixes ordered SOConfigChange entries by zero-padded seqno.
	configChangePrefix = "\x00sneakernet/config/"

	// maxPackEntryBytes bounds the largest single entry allocated while scanning a pack.
	maxPackEntryBytes uint64 = 64 * 1024 * 1024
)

// PackSource provides streaming read access to one Space's state, config
// history, and encrypted blocks for sneakernet export.
type PackSource interface {
	// SharedObjectID returns the Space's SharedObject ID.
	SharedObjectID() string
	// GetSOState returns the Space's current verified SOState.
	GetSOState(ctx context.Context) (*sobject.SOState, error)
	// ReadConfigChanges returns the config changes after sinceConfigHash in
	// causal order, or the full lineage when sinceConfigHash is empty.
	ReadConfigChanges(ctx context.Context, sinceConfigHash []byte) ([]*sobject.SOConfigChange, error)
	// StreamBlocks streams encrypted blocks missing from sinceRef one by one
	// without collecting the whole Space into memory.
	StreamBlocks(ctx context.Context, sinceRef string, emit func(h *hash.Hash, blk *block.StoredBlock) error) error
}

// PackTarget provides content-addressed block staging and atomic SOHost import
// for zero-trust sneakernet pack ingestion.
type PackTarget interface {
	// SharedObjectID returns the Space's SharedObject ID.
	SharedObjectID() string
	// LocalPeerID returns the importing peer's ID for SOHost snapshot verification.
	LocalPeerID() peer.ID
	// SOHost returns the Space's SOHost whose ImportPeerSnapshot commits atomically.
	SOHost() *sobject.SOHost
	// StageBlock writes one verified encrypted block to content-addressed storage
	// without mutating any accepted Space head.
	StageBlock(ctx context.Context, ref *block.BlockRef, blk *block.StoredBlock) error
}

// ExportOptions configures incremental sneakernet pack export.
type ExportOptions struct {
	// SinceRef optionally names the receiver's frontier (e.g. hex config hash)
	// so export streams only blocks and config changes the receiver lacks.
	SinceRef string
}

// ExportResult summarizes a completed sneakernet pack export.
type ExportResult struct {
	Manifest     *sobject.SOSneakernetPackManifest
	BytesWritten uint64
}

// ImportOptions configures zero-trust sneakernet pack import.
type ImportOptions struct {
	// ExpectedSpaceID optionally enforces that the pack matches this Space ID.
	ExpectedSpaceID string
}

// ImportResult summarizes a completed sneakernet pack import.
type ImportResult struct {
	Manifest       *sobject.SOSneakernetPackManifest
	BlocksImported uint64
	// OpsInState is the number of the pack's operations the receiver holds
	// or its checkpoint covers after the import. The import takes at most
	// the pending byte caps of each author, so it can be below the
	// manifest's OpCount; the exporting device keeps the rest for a later
	// pack once a checkpoint covers the taken prefix.
	OpsInState uint64
}

// ExportPack streams missing encrypted blocks, config-chain suffix entries, and
// the Space's SOState into a self-contained kvfile pack archive written to out.
// Memory usage stays bounded to one block at a time regardless of Space size.
func ExportPack(
	ctx context.Context,
	src PackSource,
	opts ExportOptions,
	out io.Writer,
) (*ExportResult, error) {
	// Read the current Space state and resolve any incremental base hash.
	state, err := src.GetSOState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "read Space state for pack export")
	}
	if state.GetConfig().SizeVT() == 0 {
		return nil, errors.New("Space state is empty")
	}
	sinceHash := parseSinceConfigHash(opts.SinceRef)

	// Read the config-chain suffix needed by the receiver.
	changes, err := src.ReadConfigChanges(ctx, sinceHash)
	if err != nil {
		return nil, errors.Wrap(err, "read config changes for pack export")
	}

	// Stream encrypted blocks directly into the kvfile writer one at a time.
	kvw := kvfile.NewWriter(out)
	var blockCount uint64
	err = src.StreamBlocks(ctx, opts.SinceRef, func(h *hash.Hash, blk *block.StoredBlock) error {
		// Encode and stream one content-addressed block into the kvfile.
		if err := ctx.Err(); err != nil {
			return err
		}
		if h == nil || blk == nil {
			return nil
		}
		key := packfile.BlockKey(h)
		value, err := block.EncodeBlockObject(blk.Data, blk.Refs, blk.GetRefsSource().Recorded())
		if err != nil {
			return errors.Wrap(err, "encode encrypted block")
		}
		if err := kvw.WriteValue(key, bytes.NewReader(value)); err != nil {
			return errors.Wrap(err, "write block entry to pack")
		}
		blockCount++
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "stream blocks into pack")
	}

	// Write ordered config-chain suffix entries and hash them into the manifest.
	changesHash := sha256.New()
	var baseConfigHash []byte
	var baseConfigSeqno uint64
	if len(changes) > 0 {
		baseConfigHash = bytes.Clone(changes[0].GetPreviousHash())
		if seq := changes[0].GetConfigSeqno(); seq > 0 {
			baseConfigSeqno = seq - 1
		}
	}
	for _, change := range changes {
		raw, err := change.MarshalVT()
		if err != nil {
			return nil, errors.Wrap(err, "marshal config change")
		}
		key := []byte(fmt.Sprintf("%s%020d", configChangePrefix, change.GetConfigSeqno()))
		if err := kvw.WriteValue(key, bytes.NewReader(raw)); err != nil {
			return nil, errors.Wrap(err, "write config change to pack")
		}
		_, _ = changesHash.Write(raw)
	}

	// Strip local-only invites, write SOState, and compute its SHA-256 digest.
	exportState := state.Clone()
	exportState.Invites = nil
	stateBytes, err := exportState.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal SOState")
	}
	stateDigest := sha256.Sum256(stateBytes)
	if err := kvw.WriteValue([]byte(stateKey), bytes.NewReader(stateBytes)); err != nil {
		return nil, errors.Wrap(err, "write SOState to pack")
	}

	// Write the signed-state manifest binding every digest and count, then close.
	var checkpointHeight uint64
	if inner, err := exportState.GetCheckpointInner(); err == nil && inner != nil {
		checkpointHeight = inner.GetHeight()
	}
	manifest := &sobject.SOSneakernetPackManifest{
		Version:              PackFormatVersion,
		SharedObjectId:       src.SharedObjectID(),
		SinceRef:             opts.SinceRef,
		BaseConfigHash:       baseConfigHash,
		BaseConfigSeqno:      baseConfigSeqno,
		HeadConfigHash:       bytes.Clone(exportState.GetConfig().GetConfigChainHash()),
		HeadConfigSeqno:      exportState.GetConfig().GetConfigChainSeqno(),
		HeadCheckpointHeight: checkpointHeight,
		StateSha256:          stateDigest[:],
		ConfigChangesSha256:  changesHash.Sum(nil),
		BlockCount:           blockCount,
		OpCount:              uint64(len(exportState.GetOps())),
	}
	manifestBytes, err := manifest.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal pack manifest")
	}
	if err := kvw.WriteValue([]byte(manifestKey), bytes.NewReader(manifestBytes)); err != nil {
		return nil, errors.Wrap(err, "write pack manifest")
	}
	if err := kvw.Close(); err != nil {
		return nil, errors.Wrap(err, "finalize pack archive")
	}

	return &ExportResult{
		Manifest:     manifest,
		BytesWritten: kvw.GetPos(),
	}, nil
}

// ImportPack streams an untrusted sneakernet pack archive, cryptographically
// verifies every block (BlockRef.VerifyData), manifest digest, signed
// operation, and config-chain suffix, and commits atomically via
// SOHost.ImportPeerSnapshot. Any corruption or unauthorized change returns an
// error without moving the receiver's accepted head.
func ImportPack(
	ctx context.Context,
	dst PackTarget,
	in io.ReaderAt,
	size uint64,
	opts ImportOptions,
) (*ImportResult, error) {
	// Stream and verify every entry in the pack before mutating Space state.
	var (
		manifest       *sobject.SOSneakernetPackManifest
		candidateState *sobject.SOState
		stateDigest    [sha256.Size]byte
		hasState       bool
		configChanges  []*sobject.SOConfigChange
		changesHash    = sha256.New()
		blockCount     uint64
	)

	// Scan every pack entry, staging verified blocks and collecting metadata.
	err := packfile.ScanPack(ctx, in, size, maxPackEntryBytes, func(key, value []byte) error {
		// Dispatch metadata entries or verify and stage content-addressed blocks.
		switch {
		case string(key) == manifestKey:
			m := &sobject.SOSneakernetPackManifest{}
			if err := m.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, "decode pack manifest")
			}
			manifest = m
			return nil
		case string(key) == stateKey:
			s := &sobject.SOState{}
			if err := s.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, "decode pack SOState")
			}
			stateDigest = sha256.Sum256(value)
			candidateState = s
			hasState = true
			return nil
		case strings.HasPrefix(string(key), configChangePrefix):
			c := &sobject.SOConfigChange{}
			if err := c.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, "decode pack config change")
			}
			_, _ = changesHash.Write(value)
			configChanges = append(configChanges, c)
			return nil
		default:
			// Verify block content against its hash key before staging.
			ref, stored, err := packfile.DecodeBlockValue(key, value)
			if err != nil {
				return errors.Wrap(err, "verify packed block")
			}
			if err := dst.StageBlock(ctx, ref, stored); err != nil {
				return errors.Wrap(err, "stage verified block")
			}
			blockCount++
			return nil
		}
	})
	if err != nil {
		return nil, err
	}

	// Verify manifest version and Space identity before checking digests.
	if manifest == nil || !hasState {
		return nil, errors.New("incomplete sneakernet pack: missing manifest or state")
	}
	if manifest.GetVersion() != PackFormatVersion {
		return nil, errors.Errorf("unsupported sneakernet pack version %d", manifest.GetVersion())
	}
	soID := dst.SharedObjectID()
	if manifest.GetSharedObjectId() != soID {
		return nil, errors.Errorf("pack belongs to Space %q, want %q", manifest.GetSharedObjectId(), soID)
	}
	if opts.ExpectedSpaceID != "" && manifest.GetSharedObjectId() != opts.ExpectedSpaceID {
		return nil, errors.Errorf("pack Space %q does not match expected %q", manifest.GetSharedObjectId(), opts.ExpectedSpaceID)
	}

	// Verify block count, state digest, config-chain digest, and head binding.
	if blockCount != manifest.GetBlockCount() {
		return nil, errors.Errorf("pack block count %d does not match manifest %d", blockCount, manifest.GetBlockCount())
	}
	if !bytes.Equal(stateDigest[:], manifest.GetStateSha256()) {
		return nil, errors.New("pack SOState digest mismatch")
	}
	if !bytes.Equal(changesHash.Sum(nil), manifest.GetConfigChangesSha256()) {
		return nil, errors.New("pack config changes digest mismatch")
	}
	if !bytes.Equal(candidateState.GetConfig().GetConfigChainHash(), manifest.GetHeadConfigHash()) {
		return nil, errors.New("pack SOState config hash does not match manifest")
	}

	// Verify every signed operation in the candidate state before atomic commit.
	for i, op := range candidateState.GetOps() {
		if _, err := op.Verify(soID); err != nil {
			return nil, errors.Wrapf(err, "verify operation[%d]", i)
		}
	}

	// Commit through SOHost's atomic peer snapshot verification boundary.
	if err := dst.SOHost().ImportPeerSnapshot(ctx, candidateState, configChanges, dst.LocalPeerID(), nil); err != nil {
		return nil, errors.Wrap(err, "import verified sneakernet snapshot")
	}

	// Count the pack's operations the receiver took.
	taken, err := countTakenOps(ctx, dst, candidateState)
	if err != nil {
		return nil, err
	}
	return &ImportResult{
		Manifest:       manifest,
		BlocksImported: blockCount,
		OpsInState:     taken,
	}, nil
}

// countTakenOps returns how many of candidate's operations dst's state holds
// or its checkpoint covers. It reads dst's operations once and parses the
// body of each candidate operation dst does not hold.
func countTakenOps(ctx context.Context, dst PackTarget, candidate *sobject.SOState) (uint64, error) {
	// Index the receiver's held operations and checkpoint.
	state, err := dst.SOHost().GetHostState(ctx)
	if err != nil {
		return 0, err
	}
	checkpoint, err := state.GetCheckpointInner()
	if err != nil {
		return 0, err
	}
	covered := sobject.NewSOOperationSet(dst.SharedObjectID(), checkpoint)
	held := make(map[string]struct{}, len(state.GetOps()))
	for _, op := range state.GetOps() {
		held[string(op.GetInner())] = struct{}{}
	}

	// Count each candidate operation held or covered.
	var taken uint64
	for _, op := range candidate.GetOps() {
		if _, ok := held[string(op.GetInner())]; ok {
			taken++
			continue
		}
		inner, err := op.UnmarshalInner()
		if err != nil {
			return 0, err
		}
		if covered.Covers(inner.GetPeerId(), inner.GetNonce()) {
			taken++
		}
	}
	return taken, nil
}

// InspectResult holds the manifest and sorted hex block keys of a sneakernet pack.
type InspectResult struct {
	Manifest  *sobject.SOSneakernetPackManifest
	BlockKeys []string
}

// InspectPack streams a sneakernet pack archive read-only and returns its
// manifest and the sorted hex block keys it carries, without mutating any store.
func InspectPack(ctx context.Context, in io.ReaderAt, size uint64) (*InspectResult, error) {
	// Scan the pack entries to locate the manifest and collect block keys.
	var (
		manifest  *sobject.SOSneakernetPackManifest
		blockKeys []string
	)
	err := packfile.ScanPack(ctx, in, size, maxPackEntryBytes, func(key, value []byte) error {
		switch {
		case string(key) == manifestKey:
			m := &sobject.SOSneakernetPackManifest{}
			if err := m.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, "decode pack manifest")
			}
			manifest = m
			return nil
		case string(key) == stateKey, strings.HasPrefix(string(key), configChangePrefix):
			return nil
		default:
			blockKeys = append(blockKeys, hex.EncodeToString(key))
			return nil
		}
	})
	if err != nil {
		return nil, err
	}
	if manifest == nil {
		return nil, errors.New("incomplete sneakernet pack: missing manifest")
	}

	return &InspectResult{
		Manifest:  manifest,
		BlockKeys: blockKeys,
	}, nil
}

// ParseSinceBlockSet extracts any hex block keys prefixed with "blocks:" from sinceRef.
func ParseSinceBlockSet(sinceRef string) map[string]struct{} {
	// Return nil unless sinceRef carries the blocks:<hex,...> prefix.
	if !strings.HasPrefix(sinceRef, "blocks:") {
		return nil
	}
	out := make(map[string]struct{})
	for part := range strings.SplitSeq(strings.TrimPrefix(sinceRef, "blocks:"), ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	return out
}

// parseSinceConfigHash decodes a 32-byte hex config hash from sinceRef, or
// returns nil when sinceRef is empty or not a 32-byte hex digest.
func parseSinceConfigHash(sinceRef string) []byte {
	// Decode a 64-char hex digest into a 32-byte config hash when present.
	trimmed := strings.TrimSpace(sinceRef)
	if len(trimmed) != sha256.Size*2 {
		return nil
	}
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) != sha256.Size {
		return nil
	}
	return raw
}
