package provider_spacewave

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
)

// soListCacheKey is the ObjectStore key of the last shared object list the
// cloud confirmed.
//
// The stored list caches cloud state; it is not user data. Only a confirmed
// list is stored: a cloud list snapshot or websocket list event, or such a
// list after a create, delete or metadata change the cloud committed. It
// seeds soListCtr at start as a cached list, so an account that starts
// offline still lists its Spaces and syncs them with peers, and the first
// cloud list replaces it. A reader that decides from the cloud's list waits
// for a confirmed one, so it never acts on the seed.
const soListCacheKey = "so-list-cache"

// seedSharedObjectList publishes the stored list in soListCtr, marked cached,
// unless a list has already loaded, and returns the stored list. A stored
// list that does not decode is deleted, and the account waits for the
// cloud's.
func (a *ProviderAccount) seedSharedObjectList(ctx context.Context) *sobject.SharedObjectList {
	// Read the stored list.
	var data []byte
	err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return a.objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			var err error
			data, _, err = tx.Get(ctx, []byte(soListCacheKey))
			return err
		},
	)
	if err != nil {
		a.le.WithError(err).Warn("failed to read the stored shared object list")
		return nil
	}
	if len(data) == 0 {
		return nil
	}

	// Drop a list that does not decode.
	list := &sobject.SharedObjectList{}
	if err := list.UnmarshalVT(data); err != nil {
		a.le.WithError(err).Warn("dropping a stored shared object list that does not decode")
		if err := a.writeSharedObjectList(ctx, nil); err != nil {
			a.le.WithError(err).Warn("failed to drop the stored shared object list")
		}
		return nil
	}

	// Publish it, cached, only while no list has loaded.
	seed := list.CloneVT()
	seed.State = sobject.SharedObjectListState_SharedObjectListState_CACHED
	a.soListCtr.SwapValue(func(cur *sobject.SharedObjectList) *sobject.SharedObjectList {
		if cur != nil {
			return cur
		}
		return seed
	})
	return list
}

// persistSharedObjectList stores each confirmed list soListCtr publishes,
// starting after stored, the list the store already holds. It skips an
// unloaded or cached list and one equal to the last stored, so it writes once
// per change of the confirmed list.
func (a *ProviderAccount) persistSharedObjectList(ctx context.Context, stored *sobject.SharedObjectList) error {
	cur := a.soListCtr.GetValue()
	for {
		// Store a confirmed list that changed.
		if cur.GetState() == sobject.SharedObjectListState_SharedObjectListState_CONFIRMED && !cur.EqualVT(stored) {
			if err := a.writeSharedObjectList(ctx, cur); err != nil {
				return err
			}
			stored = cur
		}

		// Wait for the next list.
		next, err := a.soListCtr.WaitValueChange(ctx, cur, nil)
		if err != nil {
			return err
		}
		cur = next
	}
}

// writeSharedObjectList stores list, or deletes the stored list when list is
// nil.
func (a *ProviderAccount) writeSharedObjectList(ctx context.Context, list *sobject.SharedObjectList) error {
	var data []byte
	if list != nil {
		var err error
		data, err = list.MarshalVT()
		if err != nil {
			return errors.Wrap(err, "marshal shared object list")
		}
	}
	err := kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) {
			return a.objStore.NewTransaction(ctx, true)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			if list == nil {
				return tx.Delete(ctx, []byte(soListCacheKey))
			}
			return tx.Set(ctx, []byte(soListCacheKey), data)
		},
	)
	return errors.Wrap(err, "store shared object list")
}
