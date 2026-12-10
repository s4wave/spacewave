//go:build !tinygo

package block_store_s3

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/net/hash"
	"golang.org/x/sync/errgroup"
)

// writeValues writes the block values of keys, in order, as one packfile. For
// duplicate keys it keeps the strongest refs source, as preferBlock chooses,
// with the decoded batch last. Each encoded candidate is decoded once.
// Returns nil when keys is empty.
func (s *PackStore) writeValues(ctx context.Context, keys []string, values []map[string][]byte, batch map[string]*block.StoredBlock) (*packfile.PackfileEntry, error) {
	i := 0
	return s.writePack(ctx, func() (*hash.Hash, *block.StoredBlock, error) {
		// Take the next key, or end the packfile after the last.
		if i == len(keys) {
			return nil, nil, nil
		}
		key := keys[i]
		i++

		// Decode each copy once and keep its most informative refs source.
		h, err := packfile.ParseBlockKey([]byte(key))
		if err != nil {
			return nil, nil, err
		}
		var stored *block.StoredBlock
		for _, pack := range values {
			value, ok := pack[key]
			if !ok {
				continue
			}
			candidate, err := block.DecodeBlockObject(value)
			if err != nil {
				return nil, nil, &block.CorruptError{Ref: block.NewBlockRef(h)}
			}
			stored = preferBlock(stored, candidate)
		}

		// Prefer the batch on equal sources and verify the chosen bytes once.
		stored = preferBlock(stored, batch[key])
		if err := block.VerifyRead(block.NewBlockRef(h), stored.Data, ""); err != nil {
			return nil, nil, err
		}
		return h, stored, nil
	})
}

// preferBlock keeps the copy with asserted refs over listed refs over unknown
// refs, choosing the candidate on a tie. Pack reads and pack batches only list
// refs, and writing a pack never persists an assertion. Two listed copies
// keep the union of their refs: a listed list may lack a child, so a later
// copy is no more complete than an earlier one, and a merge that kept either
// alone could delete the only copy naming a child. A union only names a child
// some copy named, which keeps that child longer.
func preferBlock(current, candidate *block.StoredBlock) *block.StoredBlock {
	switch {
	case candidate == nil || current != nil && current.RefsSource > candidate.RefsSource:
		return current
	case current == nil || current.RefsSource != block.RefsListed || candidate.RefsSource != block.RefsListed:
		return candidate
	}
	return &block.StoredBlock{
		Data:       candidate.Data,
		Refs:       unionRefs(current.Refs, candidate.Refs),
		RefsSource: block.RefsListed,
	}
}

// unionRefs returns the refs of a followed by those of b that a lacks.
// It returns a when b adds none.
func unionRefs(a, b []*block.BlockRef) []*block.BlockRef {
	// Note the refs of a, then append each new ref of b to a clipped copy.
	seen := make(map[string]struct{}, len(a))
	for _, ref := range a {
		seen[ref.MarshalString()] = struct{}{}
	}
	out := a
	for _, ref := range b {
		key := ref.MarshalString()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if len(out) == len(a) {
			out = slices.Clip(a)
		}
		out = append(out, ref)
	}
	return out
}

// replace publishes output, which may be nil, then deletes the entries of
// packfiles ids and then the packfiles. Deleting every entry first keeps each
// listed entry's packfile in place.
func (s *PackStore) replace(ctx context.Context, output *packfile.PackfileEntry, ids []string) error {
	// Publish the output before its inputs disappear.
	if output != nil {
		s.updateEntries([]*packfile.PackfileEntry{output}, nil)
	}

	// Unlist the inputs, then delete their packfiles.
	if err := s.deleteObjects(ctx, entryDir, ids); err != nil {
		return err
	}
	s.updateEntries(nil, ids)
	return s.deleteObjects(ctx, packDir, ids)
}

// readPack reads packfile id whole and returns its block values by key.
func (s *PackStore) readPack(ctx context.Context, id string) (map[string][]byte, error) {
	// Fetch the packfile object body from the S3 bucket.
	body, err := s.client.GetObject(ctx, s.bucket, s.prefix+packDir+id)
	if err != nil {
		return nil, errors.Wrap(err, "read packfile "+id)
	}

	// Read the packfile bytes and close the object body.
	data, err := io.ReadAll(body)
	_ = body.Close()
	s.reads.downloaded(readWhole, len(data))
	if err != nil {
		return nil, errors.Wrap(err, "read packfile "+id)
	}

	// Open a kvfile reader over the packfile bytes.
	rd, err := kvfile.BuildReader(bytes.NewReader(data), uint64(len(data)))
	if err != nil {
		return nil, errors.Wrap(err, "open packfile "+id)
	}

	// Scan every key-value pair into the returned map.
	values := make(map[string][]byte)
	err = rd.ScanPrefix(nil, func(key, value []byte) error {
		values[string(key)] = value
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "scan packfile "+id)
	}
	return values, nil
}

// deleteObjects deletes every version of the object dir+id for each id.
func (s *PackStore) deleteObjects(ctx context.Context, dir string, ids []string) error {
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(batchConcurrency)
	for _, id := range ids {
		eg.Go(func() error {
			return s.client.DeleteObject(egCtx, s.bucket, s.prefix+dir+id)
		})
	}
	return errors.Wrap(eg.Wait(), "delete replaced "+strings.TrimSuffix(dir, "/"))
}
