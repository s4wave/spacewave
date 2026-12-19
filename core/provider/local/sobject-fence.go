package provider_local

import (
	"context"
	"sync"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

// ErrSharedObjectsFenced is returned by a create or join of a shared object on
// an account whose Spaces a transfer is moving off it.
var ErrSharedObjectsFenced = errors.New("the account's Spaces are being transferred; create or join a Space after the transfer")

// sobjectFences counts, per account id, the fences held on the account and
// the creates and joins writing a new list entry. It lives on the Provider,
// so it covers every ProviderAccount a tracker restart builds for the
// account, and holds no reference that would keep the account's volume open.
type sobjectFences struct {
	// bcast guards the maps and is broadcast when a write ends.
	bcast broadcast.Broadcast
	// held counts the fences per account id; an account with none has no
	// entry.
	held map[string]int
	// writing counts the creates and joins per account id that passed the
	// fence check and have not finished their list write; an account with
	// none has no entry.
	writing map[string]int
}

// FenceSharedObjects refuses every create and join of a shared object on the
// account with ErrSharedObjectsFenced until release runs. A Merge or Migrate
// fences its source for the run, so no Space appears there that the run's
// list misses and the source delete then takes.
//
// A create or join checks the fence and counts itself as writing in one
// step, and stops counting once its list write has committed or failed.
// FenceSharedObjects counts the fence and then waits until no write is
// counted, so when it returns every create or join that passed the check has
// committed, and every later one is refused: the stored list, read by
// ReadSharedObjectList, holds every Space the account will have until
// release, whichever ProviderAccount wrote it.
//
// The fence lives in memory: a restart drops it with the run. release is
// idempotent. On error no fence is held.
func (a *ProviderAccount) FenceSharedObjects(ctx context.Context) (release func(), err error) {
	// Count the fence on the account.
	f, accountID := &a.t.p.fences, a.GetAccountID()
	f.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if f.held == nil {
			f.held = make(map[string]int)
		}
		f.held[accountID]++
	})

	// Release it once, dropping the count at zero.
	release = sync.OnceFunc(func() {
		f.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if f.held[accountID]--; f.held[accountID] == 0 {
				delete(f.held, accountID)
			}
		})
	})

	// Wait for the creates and joins that passed the check to finish.
	if err := f.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return f.writing[accountID] == 0, nil
	}); err != nil {
		release()
		return nil, errors.Wrap(err, "wait for shared object creates")
	}
	return release, nil
}

// beginListWrite refuses a new list entry with ErrSharedObjectsFenced while a
// fence is held on the account, and otherwise counts the write until done
// runs. The caller runs done once its list write has committed or failed.
func (a *ProviderAccount) beginListWrite() (done func(), err error) {
	// Check the fence and count the write in one step.
	f, accountID := &a.t.p.fences, a.GetAccountID()
	f.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if f.held[accountID] != 0 {
			err = ErrSharedObjectsFenced
			return
		}
		if f.writing == nil {
			f.writing = make(map[string]int)
		}
		f.writing[accountID]++
	})
	if err != nil {
		return nil, err
	}

	// End the write once, waking a fence waiting for it.
	return sync.OnceFunc(func() {
		f.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
			if f.writing[accountID]--; f.writing[accountID] == 0 {
				delete(f.writing, accountID)
			}
			bcast()
		})
	}), nil
}

// refuseFenced returns ErrSharedObjectsFenced while a fence is held on the
// account. It counts nothing, so a caller uses it only to refuse early;
// beginListWrite is the check that holds.
func (a *ProviderAccount) refuseFenced() error {
	// Read the account's fence count.
	var n int
	f := &a.t.p.fences
	f.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		n = f.held[a.GetAccountID()]
	})
	if n != 0 {
		return ErrSharedObjectsFenced
	}
	return nil
}

// ReadSharedObjectList reads the shared object list the account stores. Every
// create, join and delete commits the stored list before it publishes it, so
// the read sees each one committed before it, even one a newer
// ProviderAccount of the same account wrote. On an account whose volume
// closed it waits until a tracker serves the volume again or ctx ends, and
// never returns a stale list.
func (a *ProviderAccount) ReadSharedObjectList(ctx context.Context) (*sobject.SharedObjectList, error) {
	return a.readSharedObjectList(ctx)
}
