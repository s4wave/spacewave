package pack

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// FilePackStore is an air-gapped, filesystem-backed PackSource and PackTarget
// for a single Space. It persists SOState, config-chain history, and
// content-addressed encrypted blocks under one directory with zero network
// transports mounted.
type FilePackStore struct {
	dir         string
	soID        string
	localPeerID peer.ID
	mtx         sync.Mutex
	ctr         *ccontainer.CContainer[*sobject.SOState]
	host        *sobject.SOHost
}

// OpenFilePackStore opens or initializes an air-gapped Space pack store under
// dir for soID and localPeerID.
func OpenFilePackStore(
	ctx context.Context,
	dir string,
	soID string,
	localPeerID peer.ID,
) (*FilePackStore, error) {
	// Ensure the Space directory layout exists before loading persisted state.
	if soID == "" {
		return nil, sobject.ErrEmptySharedObjectID
	}
	spaceDir := filepath.Join(dir, "spaces", soID)
	for _, sub := range []string{"blocks", "config"} {
		if err := os.MkdirAll(filepath.Join(spaceDir, sub), 0o700); err != nil {
			return nil, errors.Wrap(err, "create pack store directories")
		}
	}

	// Load existing SOState from disk when present.
	var initial *sobject.SOState
	statePath := filepath.Join(spaceDir, "state.pb")
	if raw, err := os.ReadFile(statePath); err == nil && len(raw) > 0 {
		s := &sobject.SOState{}
		if err := s.UnmarshalVT(raw); err != nil {
			return nil, errors.Wrap(err, "decode persisted SOState")
		}
		initial = s
	} else if err != nil && !os.IsNotExist(err) {
		return nil, errors.Wrap(err, "read persisted SOState")
	}

	// Build the SOHost backed by atomic file persistence.
	store := &FilePackStore{
		dir:         spaceDir,
		soID:        soID,
		localPeerID: localPeerID,
		ctr:         ccontainer.NewCContainer(initial),
	}
	store.host = sobject.NewSOHost(
		ctx,
		func(context.Context, string, func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
			return store.ctr, func() {}, nil
		},
		func(context.Context, string) (sobject.SOStateLock, error) {
			store.mtx.Lock()
			return sobject.NewSOStateLock(
				store.ctr.GetValue(),
				func(_ context.Context, next *sobject.SOState, changes ...*sobject.SOConfigChange) error {
					return store.persistLocked(next, changes...)
				},
				store.mtx.Unlock,
			), nil
		},
		soID,
	)
	return store, nil
}

// SeedState persists an initial genesis SOState and its config change into the store.
func (s *FilePackStore) SeedState(state *sobject.SOState, changes ...*sobject.SOConfigChange) error {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.persistLocked(state, changes...)
}

// persistLocked atomically writes config changes and state.pb while s.mtx is held.
func (s *FilePackStore) persistLocked(next *sobject.SOState, changes ...*sobject.SOConfigChange) error {
	// Persist each new config change entry before advancing state.pb.
	for _, change := range changes {
		raw, err := change.MarshalVT()
		if err != nil {
			return errors.Wrap(err, "marshal config change")
		}
		name := fmt.Sprintf("%020d.pb", change.GetConfigSeqno())
		if err := writeFileAtomic(filepath.Join(s.dir, "config", name), raw); err != nil {
			return errors.Wrap(err, "persist config change")
		}
	}

	// Atomically replace state.pb and publish to the in-memory container.
	rawState, err := next.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal SOState")
	}
	if err := writeFileAtomic(filepath.Join(s.dir, "state.pb"), rawState); err != nil {
		return errors.Wrap(err, "persist SOState")
	}
	s.ctr.SetValue(next)
	return nil
}

// SharedObjectID implements PackSource and PackTarget.
func (s *FilePackStore) SharedObjectID() string {
	return s.soID
}

// LocalPeerID implements PackTarget.
func (s *FilePackStore) LocalPeerID() peer.ID {
	return s.localPeerID
}

// SOHost implements PackTarget.
func (s *FilePackStore) SOHost() *sobject.SOHost {
	return s.host
}

// GetSOState implements PackSource.
func (s *FilePackStore) GetSOState(_ context.Context) (*sobject.SOState, error) {
	state := s.ctr.GetValue()
	if state == nil {
		return nil, errors.Errorf("Space %q has no persisted state", s.soID)
	}
	return state, nil
}

// ReadConfigChanges implements PackSource.
func (s *FilePackStore) ReadConfigChanges(_ context.Context, sinceConfigHash []byte) ([]*sobject.SOConfigChange, error) {
	// Read persisted config changes in sequence-number order.
	entries, err := os.ReadDir(filepath.Join(s.dir, "config"))
	if err != nil {
		return nil, errors.Wrap(err, "list config changes")
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".pb") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)

	// Collect all entries after sinceConfigHash (or all entries when unset).
	all := make([]*sobject.SOConfigChange, 0, len(names))
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(s.dir, "config", name))
		if err != nil {
			return nil, errors.Wrapf(err, "read config change %s", name)
		}
		change := &sobject.SOConfigChange{}
		if err := change.UnmarshalVT(raw); err != nil {
			return nil, errors.Wrapf(err, "decode config change %s", name)
		}
		all = append(all, change)
	}
	if len(sinceConfigHash) == 0 {
		return all, nil
	}
	for i, change := range all {
		if bytes.Equal(change.GetPreviousHash(), sinceConfigHash) {
			return all[i:], nil
		}
	}
	return all, nil
}

// StageBlock implements PackTarget and also stores locally authored blocks.
func (s *FilePackStore) StageBlock(_ context.Context, ref *block.BlockRef, blk *block.StoredBlock) error {
	// Verify the block bytes against ref before encoding to disk.
	if ref == nil || ref.GetHash() == nil || blk == nil {
		return errors.New("block ref and data are required")
	}
	if err := block.VerifyRead(ref, blk.Data, ""); err != nil {
		return err
	}
	encoded, err := block.EncodeBlockObject(blk.Data, blk.Refs, blk.GetRefsSource().Recorded())
	if err != nil {
		return errors.Wrap(err, "encode block object")
	}
	keyHex := hex.EncodeToString(packfile.BlockKey(ref.GetHash()))
	return writeFileAtomic(filepath.Join(s.dir, "blocks", keyHex+".blk"), encoded)
}

// HasBlock reports whether the store holds the block for h.
func (s *FilePackStore) HasBlock(h *hash.Hash) bool {
	keyHex := hex.EncodeToString(packfile.BlockKey(h))
	_, err := os.Stat(filepath.Join(s.dir, "blocks", keyHex+".blk"))
	return err == nil
}

// StreamBlocks implements PackSource, reading and yielding one block at a time
// so memory stays bounded regardless of Space size.
func (s *FilePackStore) StreamBlocks(
	ctx context.Context,
	sinceRef string,
	emit func(h *hash.Hash, blk *block.StoredBlock) error,
) error {
	// List block filenames and optionally skip a comma-separated frontier of known keys.
	entries, err := os.ReadDir(filepath.Join(s.dir, "blocks"))
	if err != nil {
		return errors.Wrap(err, "list blocks directory")
	}
	skip := parseSinceBlockSet(sinceRef)

	// Stream each block one at a time directly into emit.
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".blk") {
			continue
		}
		keyHex := strings.TrimSuffix(entry.Name(), ".blk")
		if _, excluded := skip[keyHex]; excluded {
			continue
		}
		keyBytes, err := hex.DecodeString(keyHex)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, "blocks", entry.Name()))
		if err != nil {
			return errors.Wrapf(err, "read block %s", entry.Name())
		}
		ref, stored, err := packfile.DecodeBlockValue(keyBytes, raw)
		if err != nil {
			return errors.Wrapf(err, "verify local block %s", entry.Name())
		}
		if err := emit(ref.GetHash(), stored); err != nil {
			return err
		}
	}
	return nil
}

// parseSinceBlockSet extracts any hex block keys prefixed with "blocks:" from sinceRef.
func parseSinceBlockSet(sinceRef string) map[string]struct{} {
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

// writeFileAtomic writes data to a temporary sibling file and renames it into path.
func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
