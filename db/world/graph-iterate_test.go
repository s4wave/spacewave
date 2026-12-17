package world

import (
	"context"
	"errors"
	"testing"
)

// iterStubWorldState yields a fixed list of quads from IterateGraphQuads.
type iterStubWorldState struct {
	readStubWorldState
	quads []GraphQuad
}

// IterateGraphQuads yields the stub's quads in order.
func (s iterStubWorldState) IterateGraphQuads(ctx context.Context, _ GraphQuad, cb func(GraphQuad) error) error {
	return IterateGraphQuadSlice(ctx, s.quads, cb)
}

// TestCollectGraphQuads checks that the collector over an iteration returns
// every quad, stops at its limit without an error, and returns a callback
// stub's own error.
func TestCollectGraphQuads(t *testing.T) {
	// Iterate five quads.
	ctx := t.Context()
	var quads []GraphQuad
	for _, o := range []string{"a", "b", "c", "d", "e"} {
		quads = append(quads, NewGraphQuadWithKeys("s", "p", o, ""))
	}
	ws := iterStubWorldState{quads: quads}

	// No limit collects all, a limit stops early with no sentinel.
	all, err := CollectGraphQuads(ctx, ws, nil, 0)
	if err != nil || len(all) != 5 {
		t.Fatalf("all: %d quads, err %v", len(all), err)
	}
	two, err := CollectGraphQuads(ctx, ws, nil, 2)
	if err != nil || len(two) != 2 {
		t.Fatalf("limit: %d quads, err %v", len(two), err)
	}

	// A callback error propagates unchanged through the slice iteration.
	boom := errors.New("boom")
	if err := ws.IterateGraphQuads(ctx, nil, func(GraphQuad) error { return boom }); err != boom {
		t.Fatalf("err = %v, want the callback error", err)
	}

	// A canceled context ends the iteration.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := ws.IterateGraphQuads(cctx, nil, func(GraphQuad) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestReadSetIterateGraphQuads checks that iterating records the same graph
// read as the lookup of the same filter, whether the callback stops early or
// the filter finds no quad.
func TestReadSetIterateGraphQuads(t *testing.T) {
	// Look up and iterate the same filters through tracked states.
	ctx := t.Context()
	looked, iterated := NewReadSet(), NewReadSet()
	stub := iterStubWorldState{quads: []GraphQuad{NewGraphQuadWithKeys("s", "p", "o", "")}}
	filters := []GraphQuad{
		NewGraphQuadWithKeys("s", "p", "", ""),
		NewGraphQuadWithKeys("", "q", "o2", ""),
		NewGraphQuad("", "q", `"literal"`, ""),
		NewGraphQuadWithKeys("", "bare", "o3", ""),
	}
	stop := errors.New("stop")
	for _, f := range filters {
		if _, err := looked.Track(stub).LookupGraphQuads(ctx, f, 0); err != nil {
			t.Fatal(err)
		}
		err := iterated.Track(stub).IterateGraphQuads(ctx, f, func(GraphQuad) error { return stop })
		if err != stop {
			t.Fatalf("err = %v, want the callback error", err)
		}
	}

	// Both read sets react alike to each change.
	changes := []*ChangeSet{
		{},
		{Keys: []string{"b"}},
		{Keys: []string{"s"}},
		{Keys: []string{"o2"}},
		{Keys: []string{"literal"}},
		{Quads: []GraphQuad{NewGraphQuad("<s>", `"p"`, "<o>", "")}},
		{Quads: []GraphQuad{NewGraphQuad("<s3>", `"bare"`, "<o3>", "")}},
		{Quads: []GraphQuad{NewGraphQuad("<x>", `"other"`, "<y>", "")}},
		NewUnknownChangeSet(UnknownNoFeed),
	}
	for i, c := range changes {
		if l, it := looked.Touched(c), iterated.Touched(c); l != it {
			t.Errorf("change %d: lookup touched %v, iterate touched %v", i, l, it)
		}
	}
}
