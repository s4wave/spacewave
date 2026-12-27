package rootwalk

import (
	"context"
	"reflect"
	"slices"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world/refwalk"

	space_world "github.com/s4wave/spacewave/core/space/world"
)

// Walk walks every block sp retains: the root blocks its named roots hold,
// the base and head Worlds of its cursor with their retained roots, and the
// published graph. It walks every World before any payload, so a payload the
// Worlds reference as an object root is walked under its object's type, as
// refwalk.Walker.PayloadNode describes.
//
// Invariant: Walk starts only from Worlds and payloads a named root holds and
// from the saved cursor's base and head, so a block it reports absent is one
// a retained World or payload references. The cursor's outcomes are not
// walked: the World after an outcome is stored
// only when the cursor was saved at it, and the replay-cursor root then holds
// it, so an outcome World below the last save may never have been stored; and
// the replay-payloads root holds every outcome's payloads (invariant 3 of
// space_world's payload hold).
//
// w decodes the Worlds and payloads and keeps the blocks visited across
// walks, so walking several Spaces with one Walker visits a shared block
// once.
func Walk(ctx context.Context, w *refwalk.Walker, sp Space, v Visitor) error {
	_, err := NewSession(w, sp, v).Step(ctx, 0)
	return err
}

// sessionPhase is the state of one resumable rootwalk.Session.
type sessionPhase uint8

const (
	sessionInit sessionPhase = iota
	sessionWorlds
	sessionPayloadsInit
	sessionPayloads
	sessionDone
)

// Session holds the resumable state of one Space walk so an online caller can
// advance it in bounded time slices without losing its place. Discard the
// session after Step returns a non-nil error.
type Session struct {
	sw            spaceWalk
	phase         sessionPhase
	publishedDone bool
	worlds        []refwalk.Node
	worldIdx      int
	payloads      []*block.BlockRef
	payIdx        int
	cur           *refwalk.WalkSession
}

// NewSession starts a resumable walk of sp on w. Call Step repeatedly until it
// returns done == true.
func NewSession(w *refwalk.Walker, sp Space, v Visitor) *Session {
	return &Session{sw: spaceWalk{w: w, sp: sp, v: v}}
}

// Step advances the Space walk until completion (done == true) or budget
// expires (budget > 0). A zero budget runs until completion. Discard the
// session if Step returns a non-nil error.
func (s *Session) Step(ctx context.Context, budget time.Duration) (bool, error) {
	// Track the optional time deadline across phases.
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	remaining := func() time.Duration {
		if deadline.IsZero() {
			return 0
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return time.Nanosecond
		}
		return rem
	}

	// Advance through init -> worlds -> payloads -> done.
	for s.phase != sessionDone {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		switch s.phase {
		case sessionInit:
			// Collect named roots and cursor Worlds.
			worlds, payloads, err := s.sw.bucketRoots(ctx)
			if err != nil {
				return false, err
			}
			for _, state := range []*space_world.InnerState{s.sw.sp.Cursor.GetBase(), s.sw.sp.Cursor.GetHead()} {
				head := state.GetHeadRef()
				if head == nil {
					continue
				}
				refs := []*block.BlockRef{head.GetRootRef()}
				for _, retained := range state.GetRetainedRoots() {
					refs = append(refs, retained.GetRootRef())
				}
				for _, ref := range refs {
					node, err := s.sw.w.WorldNode(head, ref)
					if err != nil {
						return false, err
					}
					worlds = append(worlds, node)
				}
			}
			s.worlds, s.payloads = worlds, payloads
			s.phase = sessionWorlds

		case sessionWorlds:
			// Step each World in order until budget expires or all finish.
			if s.cur == nil {
				if s.worldIdx >= len(s.worlds) {
					if !s.publishedDone {
						s.phase = sessionPayloadsInit
					} else {
						s.phase = sessionPayloads
					}
					continue
				}
				s.cur = s.sw.w.NewSession(s.worlds[s.worldIdx])
			}
			done, err := s.cur.Step(ctx, remaining(), s.sw.v.Blocks)
			if err != nil {
				return false, err
			}
			if !done {
				return false, nil
			}
			s.cur = nil
			s.worldIdx++
			if !deadline.IsZero() && time.Now().After(deadline) {
				return false, nil
			}

		case sessionPayloadsInit:
			// Collect published roots, walking any published World before
			// falling back to payload roots so its objects type their roots.
			pubWorlds, pubPayloads, err := s.sw.publishedRoots(ctx)
			if err != nil {
				return false, err
			}
			s.publishedDone = true
			s.payloads = append(s.payloads, pubPayloads...)
			if len(pubWorlds) > 0 {
				s.worlds = append(s.worlds, pubWorlds...)
				s.phase = sessionWorlds
				continue
			}
			s.phase = sessionPayloads

		case sessionPayloads:
			// Step each payload the Worlds did not already type.
			if s.cur == nil {
				for s.payIdx < len(s.payloads) {
					ref := s.payloads[s.payIdx]
					s.payIdx++
					root, ok, err := s.sw.w.PayloadNode(ctx, s.sw.sp.World, ref)
					if err != nil {
						return false, err
					}
					if ok {
						s.cur = s.sw.w.NewSession(root)
						break
					}
				}
				if s.cur == nil {
					s.phase = sessionDone
					continue
				}
			}
			done, err := s.cur.Step(ctx, remaining(), s.sw.v.Blocks)
			if err != nil {
				return false, err
			}
			if !done {
				return false, nil
			}
			s.cur = nil
			if !deadline.IsZero() && time.Now().After(deadline) {
				return false, nil
			}
		case sessionDone:
			// The loop leaves a finished phase before it reads this switch.
		}
	}
	return true, nil
}

// spaceWalk is the state of one Walk.
type spaceWalk struct {
	// w decodes the blocks below the root blocks.
	w *refwalk.Walker
	// sp is the Space walked.
	sp Space
	// v receives the blocks.
	v Visitor
}

// bucketRoots reads every root the Space holds by name, visiting each root
// block, and returns the Worlds and payload roots those blocks reference.
func (s *spaceWalk) bucketRoots(ctx context.Context) ([]refwalk.Node, []*block.BlockRef, error) {
	// Each named root adds its Worlds or payload roots.
	var worlds []refwalk.Node
	var payloads []*block.BlockRef
	addWorlds := func(refs []*block.BlockRef) error {
		for _, ref := range refs {
			node, err := s.w.WorldNode(s.sp.World, ref)
			if err != nil {
				return err
			}
			worlds = append(worlds, node)
		}
		return nil
	}

	// Decode each root by the type its name selects.
	for _, name := range RootNames {
		// Read the current holder.
		ref, err := s.sp.GetRoot(ctx, name)
		if err != nil {
			return nil, nil, err
		}
		if ref.GetEmpty() {
			continue
		}

		// Release the legacy span instead of walking it when asked, so the
		// walk never visits the discarded chain.
		if name == LegacyReplaySpanRoot && s.sp.ReleaseLegacySpan != nil {
			if err := s.sp.ReleaseLegacySpan(ctx, ref); err != nil {
				return nil, nil, err
			}
			continue
		}

		// Collect the root's Worlds or payloads.
		var roots, spanPayloads []*block.BlockRef
		switch name {
		case space_world.RootReplayBase:
			roots = []*block.BlockRef{ref}
		case space_world.RootRetained:
			roots, err = s.retainedRoots(ctx, ref)
		case space_world.RootReplayPayloads:
			spanPayloads, err = s.heldRoots(ctx, ref)
		case LegacyReplaySpanRoot:
			roots, spanPayloads, err = s.spanRoots(ctx, ref)
		default:
			roots, err = s.heldRoots(ctx, ref)
		}
		if err == nil {
			err = addWorlds(roots)
		}
		if err != nil {
			return nil, nil, err
		}
		payloads = append(payloads, spanPayloads...)
	}
	return worlds, payloads, nil
}

// publishedRoots reads the root holding the published graph, which is the
// root space_world.PublishedGraph gives: the World of the published
// checkpoint, one operation's payload root, or a block referencing that World
// and every payload root. It visits that block and returns any untyped roots
// that decode as a World separately from payload roots, so published Worlds
// are walked before payloads even when no replay cursor root still holds them.
func (s *spaceWalk) publishedRoots(ctx context.Context) ([]refwalk.Node, []*block.BlockRef, error) {
	// Skip a root the walk reached under a type, a World it has walked.
	if s.sp.PublishedRoot == "" {
		return nil, nil, nil
	}
	ref, err := s.sp.GetRoot(ctx, s.sp.PublishedRoot)
	if err != nil || ref.GetEmpty() {
		return nil, nil, err
	}
	if typed, _, err := s.w.Reached(ctx, ref); err != nil || typed {
		return nil, nil, err
	}

	// Read the root block and check whether it is a multi-root HeldRoots block.
	data, found, err := s.readRoot(ctx, ref, &space_world.HeldRoots{})
	if err != nil || !found {
		return nil, nil, err
	}
	roots, ok := space_world.PublishedRoots(data)
	if !ok {
		// Single published root: walk as a World when it decodes cleanly as one.
		node, isWorld, err := s.w.TryWorldNode(ctx, s.sp.World, ref)
		if err != nil {
			return nil, nil, err
		}
		if isWorld {
			return []refwalk.Node{node}, nil, nil
		}
		return nil, []*block.BlockRef{ref}, nil
	}
	if err := s.visitRoot(ctx, ref, &space_world.HeldRoots{}, roots, nil); err != nil {
		return nil, nil, err
	}

	// Partition untyped roots into published Worlds and payload roots.
	var worlds []refwalk.Node
	var rest []*block.BlockRef
	for _, root := range roots {
		typed, _, err := s.w.Reached(ctx, root)
		if err != nil {
			return nil, nil, err
		}
		if typed {
			continue
		}
		node, isWorld, err := s.w.TryWorldNode(ctx, s.sp.World, root)
		if err != nil {
			return nil, nil, err
		}
		if isWorld {
			worlds = append(worlds, node)
			continue
		}
		rest = append(rest, root)
	}
	return worlds, rest, nil
}

// heldRoots reads the HeldRoots chain at ref, visiting each block, and returns
// its roots.
func (s *spaceWalk) heldRoots(ctx context.Context, ref *block.BlockRef) ([]*block.BlockRef, error) {
	var roots []*block.BlockRef
	for !ref.GetEmpty() {
		// Read and decode the next block of the chain.
		msg := &space_world.HeldRoots{}
		data, found, err := s.readRoot(ctx, ref, msg)
		if err != nil || !found {
			return roots, err
		}
		if err := refwalk.DecodeExact(msg, data); err != nil {
			return roots, s.visitRoot(ctx, ref, msg, nil, err)
		}

		// Visit it and follow its previous block.
		if err := s.visitRoot(ctx, ref, msg, appendRef(msg.GetRoots(), msg.GetPrev()), nil); err != nil {
			return nil, err
		}
		roots = append(roots, msg.GetRoots()...)
		ref = msg.GetPrev()
	}
	return roots, nil
}

// retainedRoots reads the RetainedRootSet at ref, visiting it, and returns its
// World roots.
func (s *spaceWalk) retainedRoots(ctx context.Context, ref *block.BlockRef) ([]*block.BlockRef, error) {
	// Read and decode the set.
	msg := &space_world.RetainedRootSet{}
	data, found, err := s.readRoot(ctx, ref, msg)
	if err != nil || !found {
		return nil, err
	}
	if err := refwalk.DecodeExact(msg, data); err != nil {
		return nil, s.visitRoot(ctx, ref, msg, nil, err)
	}

	// Visit it with its World roots.
	roots := make([]*block.BlockRef, 0, len(msg.GetRoots()))
	for _, root := range msg.GetRoots() {
		roots = appendRef(roots, root.GetRootRef())
	}
	return roots, s.visitRoot(ctx, ref, msg, roots, nil)
}

// spanRoots reads the ReplaySpan chain at ref, visiting each block, and
// returns its Worlds and payload roots.
func (s *spaceWalk) spanRoots(ctx context.Context, ref *block.BlockRef) ([]*block.BlockRef, []*block.BlockRef, error) {
	var worlds, payloads []*block.BlockRef
	for !ref.GetEmpty() {
		// Read and decode the next span.
		span := &space_world.ReplaySpan{}
		data, found, err := s.readRoot(ctx, ref, span)
		if err != nil || !found {
			return worlds, payloads, err
		}
		if err := refwalk.DecodeExact(span, data); err != nil {
			return worlds, payloads, s.visitRoot(ctx, ref, span, nil, err)
		}

		// Visit it and follow its previous span.
		refs := appendRef(slices.Concat(span.GetWorlds(), span.GetPayloads()), span.GetPrev())
		if err := s.visitRoot(ctx, ref, span, refs, nil); err != nil {
			return nil, nil, err
		}
		worlds = append(worlds, span.GetWorlds()...)
		payloads = append(payloads, span.GetPayloads()...)
		ref = span.GetPrev()
	}
	return worlds, payloads, nil
}

// readRoot reads the root block at ref, which decodes as msg, and visits it
// as absent when RootBlocks lacks it.
func (s *spaceWalk) readRoot(ctx context.Context, ref *block.BlockRef, msg any) ([]byte, bool, error) {
	data, found, err := s.sp.RootBlocks.GetBlock(ctx, ref)
	if err != nil || found {
		return data, found, err
	}
	return nil, false, s.v.Root(ctx, RootBlock{Ref: ref, Type: typeName(msg)})
}

// visitRoot visits the found root block at ref, decoded as msg with refs or
// undecodable with decodeErr.
func (s *spaceWalk) visitRoot(ctx context.Context, ref *block.BlockRef, msg any, refs []*block.BlockRef, decodeErr error) error {
	return s.v.Root(ctx, RootBlock{Ref: ref, Type: typeName(msg), Found: true, DecodeErr: decodeErr, Refs: refs})
}

// appendRef appends ref to refs unless it is empty.
func appendRef(refs []*block.BlockRef, ref *block.BlockRef) []*block.BlockRef {
	if ref.GetEmpty() {
		return refs
	}
	return append(refs, ref)
}

// typeName returns the Go type of a decoded root block.
func typeName(msg any) string {
	return reflect.TypeOf(msg).String()
}
