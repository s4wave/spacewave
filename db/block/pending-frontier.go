package block

import "github.com/pkg/errors"

// pendingFrontierBudget bounds the child refs ListStoredFrontier reads under
// the read lock. A kept set past it answers ErrHeldUnknown rather than hold
// out the writers longer.
const pendingFrontierBudget = 1 << 17

// ListStoredFrontier calls fn with each block a kept block references that is
// not kept itself, once each: the stored blocks the kept trees reach first.
// Every stored block the kept trees reach is one of these or below one. It
// returns ErrHeldUnknown, listing nothing, when a stage or pin holds a block
// RmBlock removed, since what that block referenced is unknown, or when the
// kept blocks reference more than pendingFrontierBudget refs. It reads under
// the read lock and calls fn after releasing it.
func (s *PendingStore) ListStoredFrontier(fn func(*BlockRef) error) error {
	refs, err := s.storedFrontier()
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if err := fn(ref); err != nil {
			return err
		}
	}
	return nil
}

// storedFrontier gathers the refs ListStoredFrontier lists.
func (s *PendingStore) storedFrontier() ([]*BlockRef, error) {
	// Refuse when a hold outlived its block.
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	for key := range s.held {
		if s.kept[key] == nil {
			return nil, errors.Wrap(ErrHeldUnknown, "pending store: a held block was removed")
		}
	}

	// Gather each child that is not kept, once, within the budget. A ref
	// with the zero key is never kept and is listed each time.
	var out []*BlockRef
	seen := make(map[pendingKey]struct{})
	read := 0
	for _, e := range s.kept {
		if read += liveRefCount(e); read > pendingFrontierBudget {
			return nil, errors.Wrap(ErrHeldUnknown, "pending store: the kept blocks pass the frontier budget")
		}
		for i := range liveRefCount(e) {
			ref := liveRef(e, i)
			key := pendingKeyOf(ref)
			if _, ok := seen[key]; ok || ref.GetEmpty() || s.kept[key] != nil {
				continue
			}
			if key != (pendingKey{}) {
				seen[key] = struct{}{}
			}
			out = append(out, ref)
		}
	}
	return out, nil
}

// Forgets returns the count of forgets that may end the only reference to a
// stored block, each added before its blocks leave memory: a sweep that
// forgets a block and RmBlock. A caller that reads it before and after
// ListStoredFrontier, and sees it unchanged, knows no kept block left memory
// in between but by a landing, whose moved root holds what it referenced.
func (s *PendingStore) Forgets() uint64 {
	return s.forgets.Load()
}
