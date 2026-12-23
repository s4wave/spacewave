package space_world

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// readerSnapshot is a SharedObject state whose local participant only reads.
type readerSnapshot struct {
	sobject.SharedObjectStateSnapshot
}

// GetParticipantConfig returns a reader.
func (readerSnapshot) GetParticipantConfig(context.Context) (*sobject.SOParticipantConfig, error) {
	return &sobject.SOParticipantConfig{Role: sobject.SOParticipantRole_SOParticipantRole_READER}, nil
}

// TestReadOnlySpaceRefusesForkAtOpen checks that a participant that may only
// read is refused when it opens a write that would run on a fork, as it is when
// the write would hold the writer slot. GLaDOS opens a write only to learn
// whether it may.
func TestReadOnlySpaceRefusesForkAtOpen(t *testing.T) {
	// Serve an engine that forks writes for a participant that only reads.
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(t.Context(), le)
	if err != nil {
		t.Fatal(err)
	}
	cursor, err := tb.BuildEmptyCursor(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	bengine, err := world_block.NewEngine(t.Context(), le, cursor, nil, nil, false,
		world_block.WithRecordedOperations(), world_block.WithForkedWrites(&world_block.ForkedWriteStats{}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bengine.Close() }()
	a := &Adapter{
		so:          &advancedSpace{peerID: peer.ID("reader"), latest: readerSnapshot{}},
		replayState: &sobject.SOReplayState{State: &sobject.SOReplayState_CaughtUp{CaughtUp: &sobject.SOReplayCaughtUp{}}},
	}
	eng := &Engine{Engine: bengine, a: a}

	// The open is refused, not the commit.
	ctx := world.WithReruns(world.WithWriterLease(t.Context()), true)
	if !eng.ForksWrite(ctx) {
		t.Fatal("the write would not run on a fork, so the test checks nothing")
	}
	wtx, err := eng.NewTransaction(ctx, true)
	if err == nil {
		wtx.Discard()
	}
	if !errors.Is(err, tx.ErrNotWrite) {
		t.Fatalf("a reader's write opened with %v, want %v", err, tx.ErrNotWrite)
	}
}
