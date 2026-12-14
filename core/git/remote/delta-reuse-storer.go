package git_remote

import (
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/go-git/go-git/v6/storage"
	"github.com/pkg/errors"
)

// deltaReuseWindow is the pack window that keeps stored deltas without
// searching for new ones: the delta selector compares each object only with
// objects inside the window, and a window of one holds just the object itself.
const deltaReuseWindow = 1

// DeltaReuseStorer presents a local repository's storage to upload-pack so
// the pack it encodes reuses stored deltas and computes none.
//
// It reports a pack window of deltaReuseWindow and forwards DeltaObject, which
// the delta selector finds by type assertion and an embedded storage.Storer
// would hide. Selection then holds each stored delta's instructions, not its
// resolved object, and non-delta objects stay lazy pack readers.
type DeltaReuseStorer struct {
	// Storer is the local repository's storage.
	storage.Storer
}

// NewDeltaReuseStorer wraps st.
func NewDeltaReuseStorer(st storage.Storer) *DeltaReuseStorer {
	return &DeltaReuseStorer{Storer: st}
}

// Config returns a copy of the local configuration with the delta reuse
// window.
func (s *DeltaReuseStorer) Config() (*config.Config, error) {
	// Read the local configuration without changing the stored copy.
	cfg, err := s.Storer.Config()
	if err != nil {
		return nil, err
	}

	// Report the window that keeps stored deltas and searches no others.
	out := *cfg
	out.Pack.Window = deltaReuseWindow
	return &out, nil
}

// DeltaObject returns the stored delta for hash when the object is packed as
// one, or the object itself. Objects found only in an alternate object
// database, which the delta lookup can skip, come back whole.
func (s *DeltaReuseStorer) DeltaObject(typ plumbing.ObjectType, hash plumbing.Hash) (plumbing.EncodedObject, error) {
	// Read complete objects from storage without stored deltas.
	delta, ok := s.Storer.(storer.DeltaObjectStorer)
	if !ok {
		return s.EncodedObject(typ, hash)
	}

	// Prefer the stored delta and fall back to the ordinary lookup.
	obj, err := delta.DeltaObject(typ, hash)
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		return s.EncodedObject(typ, hash)
	}
	return obj, err
}

// _ is a type assertion
var (
	_ storage.Storer           = (*DeltaReuseStorer)(nil)
	_ storer.DeltaObjectStorer = (*DeltaReuseStorer)(nil)
)
