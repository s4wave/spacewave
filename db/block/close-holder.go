package block

// CloseHolder is implemented by the store handle of a volume that a controller
// closes. A user that must finish work on the volume as it shuts down, such as
// a last Sync, holds the close until that work is done.
//
// The bus cancels every controller at once when it closes, so a controller's
// own cancellation does not order its last writes before the volume's close.
type CloseHolder interface {
	// HoldClose keeps the volume open until release, which may be called more
	// than once. closing closes when the volume's controller starts to stop.
	// The holder must then finish and release without waiting for its own
	// controller to stop, because the bus may stop the volume's first.
	// closing is nil when the volume's controller closes no storage, as for a
	// view of a volume that another controller closes. HoldClose fails once the
	// volume has started to close.
	HoldClose() (closing <-chan struct{}, release func(), err error)
}

// HoldClose holds the close of the volume that store writes to. A store with no
// close to hold returns a nil closing and a release that does nothing.
func HoldClose(store StoreOps) (closing <-chan struct{}, release func(), err error) {
	holder, ok := store.(CloseHolder)
	if !ok {
		return nil, func() {}, nil
	}
	return holder.HoldClose()
}
