package resource_space

import (
	"context"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_pack "github.com/s4wave/spacewave/core/sobject/pack"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

const sneakernetPackChunkSize = 64 * 1024

// liveSpacePackAdapter bridges a live mounted SpaceResource to sobject_pack's
// streaming PackSource and PackTarget interfaces.
type liveSpacePackAdapter struct {
	soID     string
	peerID   peer.ID
	soHost   *sobject.SOHost
	blkStore bstore.BlockStore
	engine   world.Engine
}

// newLiveSpacePackAdapter builds a pack adapter for r.space.
func (r *SpaceResource) newLiveSpacePackAdapter() (*liveSpacePackAdapter, error) {
	// Require an SOHost-backed SharedObject so pack export and import verify authority.
	so := r.space.GetSharedObject()
	inviteHost, ok := so.(sobject.InviteHost)
	if !ok {
		return nil, errors.New("Space does not expose an SOHost for sneakernet packs")
	}
	blkStore := so.GetBlockStore()
	if blkStore == nil {
		return nil, errors.New("Space has no mounted block store")
	}

	return &liveSpacePackAdapter{
		soID:     so.GetSharedObjectID(),
		peerID:   so.GetPeerID(),
		soHost:   inviteHost.GetSOHost(),
		blkStore: blkStore,
		engine:   r.space.GetWorldEngine(),
	}, nil
}

// SharedObjectID implements PackSource and PackTarget.
func (a *liveSpacePackAdapter) SharedObjectID() string {
	return a.soID
}

// LocalPeerID implements PackTarget.
func (a *liveSpacePackAdapter) LocalPeerID() peer.ID {
	return a.peerID
}

// SOHost implements PackTarget.
func (a *liveSpacePackAdapter) SOHost() *sobject.SOHost {
	return a.soHost
}

// GetSOState implements PackSource.
func (a *liveSpacePackAdapter) GetSOState(ctx context.Context) (*sobject.SOState, error) {
	return a.soHost.GetHostState(ctx)
}

// ReadConfigChanges implements PackSource.
func (a *liveSpacePackAdapter) ReadConfigChanges(ctx context.Context, sinceConfigHash []byte) ([]*sobject.SOConfigChange, error) {
	// Read retained config transitions between sinceConfigHash and the current head.
	state, err := a.soHost.GetHostState(ctx)
	if err != nil {
		return nil, err
	}
	headHash := state.GetConfig().GetConfigChainHash()
	if len(sinceConfigHash) == 0 || len(headHash) == 0 {
		return nil, nil
	}
	return a.soHost.ReadConfigHistory(ctx, sinceConfigHash, headHash)
}

// StreamBlocks implements PackSource by walking the live Space's World block
// graph one block at a time without buffering the Space in memory.
//
// It reads through the engine's store rather than blkStore, since the engine
// keeps recent World pages in memory until a checkpoint stores them. The read
// transaction stays open for the walk, so later writes neither change the
// exported World nor drop its kept pages. The export writes nothing to the
// Space, so a READER can make one.
func (a *liveSpacePackAdapter) StreamBlocks(
	ctx context.Context,
	sinceRef string,
	emit func(h *hash.Hash, blk *block.StoredBlock) error,
) error {
	// Stream nothing when the Space has no World engine mounted.
	if a.engine == nil {
		return nil
	}

	// Hold the current World for the whole walk.
	tx, err := a.engine.NewTransaction(ctx, false)
	if err != nil {
		return errors.Wrap(err, "open read transaction for sneakernet pack")
	}
	defer tx.Discard()

	// Walk the block graph and stream each block the receiver lacks.
	skip := sobject_pack.ParseSinceBlockSet(sinceRef)
	return tx.AccessWorldState(ctx, nil, func(cursor *bucket_lookup.Cursor) error {
		// Read from the World root, or from nothing when the World is empty.
		roots := []*block.BlockRef{cursor.GetRef().GetRootRef()}
		return block.WalkGraph(ctx, cursor.GetBaseStore(), roots, 0, func(ref *block.BlockRef, stored *block.StoredBlock) error {
			h := ref.GetHash()
			if h == nil || stored == nil {
				return nil
			}
			if len(skip) > 0 {
				keyHex := hex.EncodeToString(packfile.BlockKey(h))
				if _, excluded := skip[keyHex]; excluded {
					return nil
				}
			}
			return emit(h, stored)
		})
	})
}

// StageBlock implements PackTarget by writing one verified block into the live
// Space's content-addressed block store. The store marks the refs as the block's
// complete child list only when this process read them from the block's content.
// A pack only records refs, so a marked list from one that lacked a child would
// let a collector free that child while the block still names it.
func (a *liveSpacePackAdapter) StageBlock(ctx context.Context, ref *block.BlockRef, blk *block.StoredBlock) error {
	// Verify the block bytes against ref before storing.
	if ref.GetEmpty() || blk == nil {
		return errors.New("block ref and data are required")
	}
	if err := block.VerifyRead(ref, blk.Data, ""); err != nil {
		return err
	}
	_, _, err := a.blkStore.PutBlock(ctx, blk.Data, &block.PutOpts{
		HashType:  ref.GetHash().GetHashType(),
		Refs:      blk.Refs,
		RefsKnown: blk.GetRefsSource().Asserted(),
	})
	return err
}

// srpcPackChunkWriter buffers up to sneakernetPackChunkSize bytes and streams
// each full chunk over an ExportSneakernetPack SRPC stream.
type srpcPackChunkWriter struct {
	strm s4wave_space.SRPCSpaceResourceService_ExportSneakernetPackStream
	buf  []byte
}

// Write appends p and flushes full chunks to the SRPC stream.
func (w *srpcPackChunkWriter) Write(p []byte) (int, error) {
	// Stream full 64 KiB chunks so memory stays bounded.
	total := len(p)
	for len(p) > 0 {
		space := sneakernetPackChunkSize - len(w.buf)
		n := min(len(p), space)
		w.buf = append(w.buf, p[:n]...)
		p = p[n:]
		if len(w.buf) >= sneakernetPackChunkSize {
			if err := w.Flush(); err != nil {
				return total - len(p), err
			}
		}
	}
	return total, nil
}

// Flush sends any buffered tail bytes over the SRPC stream.
func (w *srpcPackChunkWriter) Flush() error {
	// Skip sending empty chunks.
	if len(w.buf) == 0 {
		return nil
	}
	chunk := make([]byte, len(w.buf))
	copy(chunk, w.buf)
	w.buf = w.buf[:0]
	return w.strm.Send(&s4wave_space.ExportSneakernetPackResponse{Chunk: chunk})
}

// ExportSneakernetPack streams an encrypted, self-contained sneakernet pack
// archive for this Space directly to the SRPC caller.
func (r *SpaceResource) ExportSneakernetPack(
	req *s4wave_space.ExportSneakernetPackRequest,
	strm s4wave_space.SRPCSpaceResourceService_ExportSneakernetPackStream,
) error {
	// Build the live pack adapter and streaming SRPC chunk writer.
	adapter, err := r.newLiveSpacePackAdapter()
	if err != nil {
		return err
	}
	writer := &srpcPackChunkWriter{
		strm: strm,
		buf:  make([]byte, 0, sneakernetPackChunkSize),
	}

	// Stream the pack archive and send the verified manifest on the final frame.
	res, err := sobject_pack.ExportPack(strm.Context(), adapter, sobject_pack.ExportOptions{
		SinceRef: req.GetSinceRef(),
	}, writer)
	if err != nil {
		return err
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	return strm.Send(&s4wave_space.ExportSneakernetPackResponse{
		Manifest:     res.Manifest,
		BytesWritten: res.BytesWritten,
	})
}

// ImportSneakernetPack receives an encrypted sneakernet pack stream, verifies
// every block and signature, and commits atomically via SOHost.
func (r *SpaceResource) ImportSneakernetPack(
	strm s4wave_space.SRPCSpaceResourceService_ImportSneakernetPackStream,
) (*s4wave_space.ImportSneakernetPackResponse, error) {
	// Build the live pack adapter and open a temporary staging file for random-access scan.
	adapter, err := r.newLiveSpacePackAdapter()
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp("", "spacewave-pack-import-*.swpack")
	if err != nil {
		return nil, errors.Wrap(err, "create temp pack staging file")
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	// Stream every incoming chunk directly to the temp file.
	var totalBytes uint64
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "receive sneakernet pack chunk")
		}
		if chunk := msg.GetChunk(); len(chunk) > 0 {
			n, werr := tmp.Write(chunk)
			if werr != nil {
				return nil, errors.Wrap(werr, "write sneakernet pack staging file")
			}
			totalBytes += uint64(n) //nolint:gosec // Write returns non-negative byte count
		}
	}

	// Verify and atomically import the staged pack archive through SOHost.
	res, err := sobject_pack.ImportPack(strm.Context(), adapter, tmp, totalBytes, sobject_pack.ImportOptions{
		ExpectedSpaceID: adapter.SharedObjectID(),
	})
	if err != nil {
		return nil, err
	}
	return &s4wave_space.ImportSneakernetPackResponse{
		Manifest:       res.Manifest,
		BlocksImported: res.BlocksImported,
		OpsInState:     res.OpsInState,
	}, nil
}

// GetSneakernetPackStatus reports this Space's current config head, op count,
// and block frontier for incremental sneakernet pack export.
func (r *SpaceResource) GetSneakernetPackStatus(
	ctx context.Context,
	_ *s4wave_space.GetSneakernetPackStatusRequest,
) (*s4wave_space.GetSneakernetPackStatusResponse, error) {
	// Load the Space's current verified SOState.
	adapter, err := r.newLiveSpacePackAdapter()
	if err != nil {
		return nil, err
	}
	state, err := adapter.GetSOState(ctx)
	if err != nil {
		return nil, err
	}

	// Stream the reachable block keys to build the receiver frontier string.
	var keys []string
	err = adapter.StreamBlocks(ctx, "", func(h *hash.Hash, _ *block.StoredBlock) error {
		keys = append(keys, hex.EncodeToString(packfile.BlockKey(h)))
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)

	// Return the Space head summary and blocks:<keys> frontier.
	var frontier string
	if len(keys) > 0 {
		frontier = "blocks:" + strings.Join(keys, ",")
	}
	return &s4wave_space.GetSneakernetPackStatusResponse{
		SharedObjectId:   adapter.SharedObjectID(),
		ConfigChainSeqno: state.GetConfig().GetConfigChainSeqno(),
		HeadConfigHash:   state.GetConfig().GetConfigChainHash(),
		OpCount:          uint64(len(state.GetOps())),
		BlockCount:       uint64(len(keys)),
		FrontierRef:      frontier,
	}, nil
}
