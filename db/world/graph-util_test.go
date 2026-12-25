package world

import (
	"context"
	"errors"
	"testing"

	"github.com/aperturerobotics/cayley/graph"
	"github.com/aperturerobotics/cayley/graph/refs"
	"github.com/aperturerobotics/cayley/quad"
)

func TestQuadFilterIteratorDirectionsPreferEndpointIndexes(t *testing.T) {
	// Build a quad filter with both endpoint and predicate restrictions.
	filter := quad.Quad{
		Predicate: quad.IRI("<rel>"),
		Object:    quad.IRI("<target>"),
	}

	// Verify that indexed endpoint directions precede predicate traversal.
	dirs := quadFilterIteratorDirections(filter)
	if len(dirs) != 2 {
		t.Fatalf("direction count: got %d want 2", len(dirs))
	}
	if dirs[0] != quad.Object {
		t.Fatalf("first direction: got %s want %s", dirs[0], quad.Object)
	}
	if dirs[1] != quad.Predicate {
		t.Fatalf("second direction: got %s want %s", dirs[1], quad.Predicate)
	}
	if quadFilterDirectionPriority(quad.Object) >= quadFilterDirectionPriority(quad.Predicate) {
		t.Fatal("object direction should outrank predicate direction")
	}
}

func TestReadOperationCayleyHandleSkipsQuadRefCaches(t *testing.T) {
	// Wrap a graph store that counts direction and name resolution.
	ctx := context.Background()
	fake := &cachedCayleyHandleTestStore{
		valueRef: testGraphRef("value-ref"),
		quadRef:  testGraphRef("quad-ref"),
	}
	handle := NewReadOperationCayleyHandle(fake)

	// Read the same quad twice and verify its resolved subject.
	for range 2 {
		q, err := handle.Quad(ctx, fake.quadRef)
		if err != nil {
			t.Fatal(err.Error())
		}
		if q.Subject.String() != "<<rel>>" {
			t.Fatalf("quad subject = %s, want <<rel>>", q.Subject.String())
		}
	}

	// Require fresh quad directions while reusing the resolved graph name.
	if fake.directionCalls != 8 {
		t.Fatalf("QuadDirection calls = %d, want 8", fake.directionCalls)
	}
	if fake.nameOfCalls != 1 {
		t.Fatalf("NameOf calls = %d, want 1", fake.nameOfCalls)
	}
}

type cachedCayleyHandleTestStore struct {
	CayleyHandle

	valueRef       graph.Ref
	quadRef        graph.Ref
	valueOfCalls   int
	nameOfCalls    int
	sizeCalls      int
	quadCalls      int
	directionCalls int
}

func (s *cachedCayleyHandleTestStore) ValueOf(ctx context.Context, value quad.Value) (graph.Ref, error) {
	s.valueOfCalls++
	return s.valueRef, nil
}

func (s *cachedCayleyHandleTestStore) NameOf(ctx context.Context, ref graph.Ref) (quad.Value, error) {
	s.nameOfCalls++
	return quad.IRI("<rel>"), nil
}

func (s *cachedCayleyHandleTestStore) QuadIteratorSize(ctx context.Context, dir quad.Direction, ref graph.Ref) (refs.Size, error) {
	s.sizeCalls++
	return refs.Size{Value: 7, Exact: true}, nil
}

func (s *cachedCayleyHandleTestStore) Quad(ctx context.Context, ref graph.Ref) (quad.Quad, error) {
	s.quadCalls++
	return quad.Quad{
		Subject:   quad.IRI("<subject>"),
		Predicate: quad.IRI("<rel>"),
		Object:    quad.IRI("<object>"),
	}, nil
}

func (s *cachedCayleyHandleTestStore) QuadDirection(ctx context.Context, ref graph.Ref, dir quad.Direction) (graph.Ref, error) {
	s.directionCalls++
	return s.valueRef, nil
}

type testGraphRef string

func (r testGraphRef) Key() any {
	return string(r)
}

// TestQuadValuesEqualMatchesText checks that two values compare equal exactly
// when their text does, for every pair of a set covering each value type and
// the characters a string's text escapes.
func TestQuadValuesEqualMatchesText(t *testing.T) {
	// List values whose texts differ, coincide or need escaping.
	values := []quad.Value{
		quad.IRI(""), quad.IRI("a"), quad.IRI("b"), quad.IRI("a>"), quad.IRI("\"a\""),
		quad.String(""), quad.String("a"), quad.String("b"), quad.String("<a>"),
		quad.String("a\n"), quad.String("a\\n"), quad.String("\""), quad.String("\\\""),
		quad.BNode("a"), quad.Int(1), quad.Bool(true),
		quad.TypedString{Value: "a", Type: "t"}, quad.LangString{Value: "a", Lang: "en"},
	}

	// Compare every pair with its texts.
	for _, a := range values {
		for _, b := range values {
			if got, want := quadValuesEqual(a, b), a.String() == b.String(); got != want {
				t.Errorf("%#v and %#v: equal = %v, want %v", a, b, got, want)
			}
		}
	}

	// A missing value equals only another missing value.
	if !quadValuesEqual(nil, nil) || quadValuesEqual(nil, quad.IRI("")) || quadValuesEqual(quad.String(""), nil) {
		t.Error("a missing value compared equal to a present one, or not to itself")
	}
}

// TestQuadEqualIgnoresLabel checks that quads equal but for their labels are
// equal, which CheckQuadExists relies on to find a labeled relationship.
func TestQuadEqualIgnoresLabel(t *testing.T) {
	// Compare a quad with a labeled copy.
	q := quad.Quad{Subject: quad.IRI("s"), Predicate: quad.IRI("p"), Object: quad.IRI("o")}
	labeled := q
	labeled.Label = quad.IRI("l")
	if !QuadEqual(q, labeled) {
		t.Error("a label made equal relationships differ")
	}

	// Each other field tells quads apart.
	for _, dir := range []quad.Direction{quad.Subject, quad.Predicate, quad.Object} {
		other := q
		other.Set(dir, quad.IRI("other"))
		if QuadEqual(q, other) {
			t.Errorf("quads with another %s are equal", dir)
		}
	}
}

// missingCayleyStore answers every lookup with nothing, and fails its size and
// direction lookups, counting each.
type missingCayleyStore struct {
	CayleyHandle

	// calls counts the lookups that reached the store.
	calls int
	// err fails the size and direction lookups.
	err error
}

// ValueOf reports that the graph lacks the value.
func (s *missingCayleyStore) ValueOf(context.Context, quad.Value) (graph.Ref, error) {
	s.calls++
	return nil, nil
}

// NameOf reports that the ref has no name.
func (s *missingCayleyStore) NameOf(context.Context, graph.Ref) (quad.Value, error) {
	s.calls++
	return nil, nil
}

// QuadIteratorSize fails.
func (s *missingCayleyStore) QuadIteratorSize(context.Context, quad.Direction, graph.Ref) (refs.Size, error) {
	s.calls++
	return refs.Size{}, s.err
}

// QuadDirection fails.
func (s *missingCayleyStore) QuadDirection(context.Context, graph.Ref, quad.Direction) (graph.Ref, error) {
	s.calls++
	return nil, s.err
}

// TestReadOperationCayleyHandleKeepsMisses checks that a missing value or name
// and a failed size or direction are kept like any other answer.
func TestReadOperationCayleyHandleKeepsMisses(t *testing.T) {
	// Wrap a store that has nothing.
	ctx := t.Context()
	store := &missingCayleyStore{err: errors.New("lookup failed")}
	handle := NewReadOperationCayleyHandle(store)
	ref := testGraphRef("ref")

	// Ask each question twice.
	for range 2 {
		if got, err := handle.ValueOf(ctx, quad.IRI("a")); got != nil || err != nil {
			t.Fatalf("ValueOf = %v, %v, want nothing", got, err)
		}
		if got, err := handle.NameOf(ctx, ref); got != nil || err != nil {
			t.Fatalf("NameOf = %v, %v, want nothing", got, err)
		}
		if _, err := handle.QuadIteratorSize(ctx, quad.Subject, ref); !errors.Is(err, store.err) {
			t.Fatalf("QuadIteratorSize error = %v, want the store's", err)
		}
		if _, err := handle.QuadDirection(ctx, ref, quad.Subject); !errors.Is(err, store.err) {
			t.Fatalf("QuadDirection error = %v, want the store's", err)
		}
	}

	// Each question reached the store once.
	if store.calls != 4 {
		t.Fatalf("store answered %d lookups, want 4", store.calls)
	}
}
