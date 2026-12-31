//go:build !js

package resource_world

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// watchChangesStream is an in-process WatchChanges stream: Recv returns the
// queued requests, then io.EOF once they are closed, or a queued error.
type watchChangesStream struct {
	srpc.Stream
	ctx  context.Context
	reqs chan any
	// sent receives each response when set.
	sent chan *s4wave_world.WatchChangesResponse
}

func (s *watchChangesStream) Context() context.Context { return s.ctx }

func (s *watchChangesStream) Send(resp *s4wave_world.WatchChangesResponse) error {
	if s.sent != nil {
		s.sent <- resp
	}
	return nil
}

func (s *watchChangesStream) SendAndClose(*s4wave_world.WatchChangesResponse) error { return nil }

func (s *watchChangesStream) Recv() (*s4wave_world.WatchChangesRequest, error) {
	select {
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case req, ok := <-s.reqs:
		if !ok {
			return nil, io.EOF
		}
		if err, isErr := req.(error); isErr {
			return nil, err
		}
		return req.(*s4wave_world.WatchChangesRequest), nil
	}
}

func (s *watchChangesStream) RecvTo(*s4wave_world.WatchChangesRequest) error {
	return errors.New("watchChangesStream: RecvTo is not used")
}

// TestWatchChangesRefusesRequest checks the error a WatchChanges stream ends
// with: ErrInterestVersion for a request that should not have come, and a
// failed read's own error.
func TestWatchChangesRefusesRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	r := &EngineResource{engine: tb.Engine}
	errRead := errors.New("read failed")
	named := &s4wave_world.ChangeInterestDelta{Version: 1, AddKeys: []string{"refuse/a"}}
	cases := []struct {
		name string
		reqs []any
		want error
	}{
		{"first version 2", []any{&s4wave_world.WatchChangesRequest{Interest: &s4wave_world.ChangeInterestDelta{Version: 2}}}, ErrInterestVersion},
		{"delta without interest", []any{&s4wave_world.WatchChangesRequest{}, &s4wave_world.WatchChangesRequest{Interest: named}}, ErrInterestVersion},
		{"delta out of order", []any{&s4wave_world.WatchChangesRequest{Interest: named}, &s4wave_world.WatchChangesRequest{Interest: &s4wave_world.ChangeInterestDelta{Version: 3}}}, ErrInterestVersion},
		{"read failed without interest", []any{&s4wave_world.WatchChangesRequest{}, errRead}, errRead},
		{"read failed with interest", []any{&s4wave_world.WatchChangesRequest{Interest: named}, errRead}, errRead},
	}
	for _, c := range cases {
		reqs := make(chan any, len(c.reqs))
		for _, req := range c.reqs {
			reqs <- req
		}
		err := r.WatchChanges(&watchChangesStream{ctx: ctx, reqs: reqs})
		if !errors.Is(err, c.want) {
			t.Fatalf("%s: stream ended with %v, want %v", c.name, err, c.want)
		}
	}
}

// TestWatchChangesStreamReplacedWorld replaces the World below the seqno a
// named stream reached. The stream must send an unknown change, then go on from
// the new World: a delta is acknowledged at its seqno, and a commit whose seqno
// repeats is sent.
func TestWatchChangesStreamReplacedWorld(t *testing.T) {
	// Commit two objects.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	cursor := bucket_lookup.NewCursor(ctx, nil, le, nil, block_mock.NewMockStore(0), nil, nil, nil, nil)
	engine, err := world_block.NewEngine(ctx, le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	create := func(key string) uint64 {
		t.Helper()
		obj, err := world.NewEngineWorldState(engine, true).CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		seqno, err := engine.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return seqno
	}
	below := create("replaced/a")
	before := engine.GetRootRef()
	ahead := create("replaced/b")

	// Follow one of them, then go back to the World before the other.
	strm := &watchChangesStream{ctx: ctx, reqs: make(chan any, 2), sent: make(chan *s4wave_world.WatchChangesResponse, 8)}
	strm.reqs <- &s4wave_world.WatchChangesRequest{AfterSeqno: ahead, Interest: &s4wave_world.ChangeInterestDelta{Version: 1, AddKeys: []string{"replaced/a"}}}
	done := make(chan error, 1)
	go func() { done <- (&EngineResource{engine: engine}).WatchChanges(strm) }()
	defer func() { cancel(); <-done }()
	next := func() *s4wave_world.WatchChangesResponse {
		t.Helper()
		select {
		case resp := <-strm.sent:
			return resp
		case <-ctx.Done():
			t.Fatal("no response")
			return nil
		}
	}
	if err := engine.SetRootRef(ctx, before); err != nil {
		t.Fatal(err)
	}
	if change := next().GetChange(); !change.GetUnknown() || change.GetSeqno() != below {
		t.Fatalf("change = %v, want unknown at %d", change, below)
	}

	// Follow a new object, then create it.
	strm.reqs <- &s4wave_world.WatchChangesRequest{Interest: &s4wave_world.ChangeInterestDelta{Version: 2, AddKeys: []string{"replaced/c"}}}
	if ack := next().GetInterestAck(); ack.GetVersion() != 2 || ack.GetAfterSeqno() != below {
		t.Fatalf("ack = %v, want version 2 at %d", ack, below)
	}
	if seqno := create("replaced/c"); seqno != ahead {
		t.Fatalf("the commit reached %d, want %d again", seqno, ahead)
	}
	if change := next().GetChange(); change.GetSeqno() != ahead || len(change.GetKeys()) != 1 || change.GetKeys()[0] != "replaced/c" {
		t.Fatalf("change = %v, want replaced/c at %d", change, ahead)
	}
}
