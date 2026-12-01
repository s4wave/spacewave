package sobject

import (
	"context"

	"github.com/aperturerobotics/util/ccontainer"
)

// IsConfirmed reports whether l is a loaded list its provider stands behind,
// rather than a cached copy read at start that may be stale.
func (l *SharedObjectList) IsConfirmed() bool {
	return l != nil && l.GetState() != SharedObjectListState_SharedObjectListState_CACHED
}

// WaitConfirmedSharedObjectList waits for a confirmed list in w. A reader
// that decides from what the provider holds, such as a migration or a
// transfer, waits here instead of acting on a cached list.
func WaitConfirmedSharedObjectList(ctx context.Context, w ccontainer.Watchable[*SharedObjectList]) (*SharedObjectList, error) {
	return w.WaitValueWithValidator(ctx, func(l *SharedObjectList) (bool, error) {
		return l.IsConfirmed(), nil
	}, nil)
}
