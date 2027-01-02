package cdn_writer

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/core/cdn"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/sirupsen/logrus"
)

type seqAssignStore struct {
	root *cdn.CdnRootPointer
	seq  uint64
}

func (s *seqAssignStore) Root(_ context.Context, _ string) (*cdn.CdnRootPointer, error) {
	return s.root.CloneVT(), nil
}

func (s *seqAssignStore) Import(_ context.Context, root *cdn.CdnRootPointer) (*cdn.CdnRootPointer, error) {
	s.root = root.CloneVT()
	return s.root.CloneVT(), nil
}

func (s *seqAssignStore) Commit(_ context.Context, c *Commit) (*cdn.CdnRootPointer, error) {
	next := s.root.CloneVT()
	for _, p := range c.Packs {
		s.seq++
		committed := p.CloneVT()
		committed.Sequence = s.seq
		committed.CreatedAt = timestamppb.New(c.Now)
		next.Packs = append(next.Packs, committed)
	}
	s.root = next
	return next.CloneVT(), nil
}

func TestWriterCommitIndexesCommittedRootPackEntry(t *testing.T) {
	const spaceID = "space-seq"
	store := &seqAssignStore{
		root: &cdn.CdnRootPointer{SpaceId: spaceID},
	}
	w := &Writer{
		cfg: Config{Store: store},
		le:  logrus.NewEntry(logrus.New()),
		now: func() time.Time { return time.Unix(1_700_000_000, 0) },
		spaces: map[string]*ownedSpace{
			spaceID: {
				root:   store.root.CloneVT(),
				listed: make(map[string]*packfile.PackfileEntry),
			},
		},
	}

	rawPack := &packfile.PackfileEntry{Id: "pack-1", SizeBytes: 128}
	if err := w.commit(t.Context(), &Commit{
		SpaceID: spaceID,
		Packs:   []*packfile.PackfileEntry{rawPack},
		Now:     w.now(),
	}); err != nil {
		t.Fatal(err)
	}

	listed := w.spaces[spaceID].listed["pack-1"]
	if listed == nil {
		t.Fatal("pack-1 not indexed in sp.listed")
	}
	if listed.GetSequence() != 1 || listed.GetCreatedAt() == nil {
		t.Fatalf("sp.listed indexed un-sequenced raw pack entry: sequence=%d createdAt=%v", listed.GetSequence(), listed.GetCreatedAt())
	}
}
