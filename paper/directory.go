// Package paper prints and scans paper documents on equipment a Device can
// reach.
//
// Equipment is one printer or scanner, and a Directory finds it. The packages
// printer and scanner declare what each kind does, and the packages below them
// implement it for one protocol: printer/ipp for IPP and scanner/escl for eSCL.
// The package controller serves every directory of a Device to a Space.
package paper

import (
	"context"
	"slices"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"
)

const (
	// searchTime is how long equipment has to answer before a directory counts
	// as searched. Printers answer an mDNS question within a second.
	searchTime = 3 * time.Second
	// statusEvery is how often a watched printer or scanner is asked for its
	// state, since neither IPP nor eSCL pushes changes.
	//
	//gostyle:timer external
	statusEvery = 5 * time.Second
)

// ErrNotFound reports that no equipment with the requested ID answered.
var ErrNotFound = errors.New("not found: check that it is on and on the same network as the Device")

// Equipment is one printer or scanner. S is its status message.
type Equipment[S Status[S]] interface {
	// ID returns the Identity ID, which no other equipment of its Directory has.
	ID() string
	// ReadStatus asks the equipment for its abilities and state. It reports
	// equipment that does not answer as unreachable.
	ReadStatus(ctx context.Context) S
}

// Status is the status message of a kind of equipment.
type Status[S any] interface {
	// GetIdentity returns which equipment the status describes.
	GetIdentity() *Identity
	// EqualVT reports whether two statuses are the same.
	EqualVT(other S) bool
}

// Directory finds the equipment of one kind.
type Directory[E any] interface {
	// Watch calls emit with all the equipment found, each time that set
	// changes, until ctx ends or emit fails. It may never call emit when it
	// finds nothing.
	Watch(ctx context.Context, emit func([]E) error) error
}

// Find waits for the equipment with the given ID to answer. It returns
// ErrNotFound when none does in time.
func Find[E Equipment[S], S Status[S]](ctx context.Context, dir Directory[E], id string) (E, error) {
	// Bound the search, keeping the caller's own cancellation distinct.
	var found E
	searchCtx, cancel := context.WithTimeout(ctx, searchTime)
	defer cancel()

	// Stop at the first set that contains the equipment.
	errFound := errors.New("found")
	err := dir.Watch(searchCtx, func(all []E) error {
		i := slices.IndexFunc(all, func(e E) bool { return e.ID() == id })
		if i < 0 {
			return nil
		}
		found = all[i]
		return errFound
	})
	switch {
	case err == errFound:
		return found, nil
	case ctx.Err() != nil:
		return found, ctx.Err()
	case err != nil && searchCtx.Err() == nil:
		return found, err
	default:
		return found, ErrNotFound
	}
}

// WatchStatus reports the status of the equipment in dir, sorted by name, each
// time one changes. An id limits it to one. The first report comes once the
// equipment answered or the search time passed, so an empty report means that
// nothing was found.
func WatchStatus[E Equipment[S], S Status[S]](ctx context.Context, dir Directory[E], id string, send func([]S) error) error {
	// Follow the directory in the background.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var bcast broadcast.Broadcast
	var current []E
	watched := make(chan error, 1)
	go func() {
		watched <- dir.Watch(ctx, func(all []E) error {
			if id != "" {
				all = slices.DeleteFunc(slices.Clone(all), func(e E) bool { return e.ID() != id })
			}
			bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
				current = all
				broadcast()
			})
			return nil
		})
	}()

	// Read every status when the directory changes and on each interval.
	searched := time.After(searchTime) //gostyle:timer external
	ticker := time.NewTicker(statusEvery)
	defer ticker.Stop()
	var last []S
	sent, done := false, false
	for {
		// Snapshot the equipment with the channel of its next change.
		var all []E
		var changed <-chan struct{}
		bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			all, changed = current, getWaitCh()
		})

		// Report the statuses that changed, and nothing found only once the
		// search ended.
		if len(all) != 0 || sent || done {
			statuses := readStatuses(ctx, all)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !sent || !slices.EqualFunc(statuses, last, S.EqualVT) {
				if err := send(statuses); err != nil {
					return err
				}
				last, sent = statuses, true
			}
		}

		// Wait for the next reason to read again.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-watched:
			return err
		case <-searched:
			done = true
		case <-changed:
		case <-ticker.C:
		}
	}
}

// readStatuses asks all the equipment at once and sorts the answers by name.
func readStatuses[E Equipment[S], S Status[S]](ctx context.Context, all []E) []S {
	// Give each piece of equipment its own request.
	statuses := make([]S, len(all))
	var group errgroup.Group
	for i, e := range all {
		group.Go(func() error {
			statuses[i] = e.ReadStatus(ctx)
			return nil
		})
	}
	_ = group.Wait()

	// Order by name, then by ID for equipment that shares a name.
	slices.SortFunc(statuses, func(a, b S) int {
		return slices.Compare(
			[]string{a.GetIdentity().GetName(), a.GetIdentity().GetId()},
			[]string{b.GetIdentity().GetName(), b.GetIdentity().GetId()},
		)
	})
	return statuses
}
