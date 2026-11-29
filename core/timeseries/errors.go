package timeseries

import "github.com/pkg/errors"

var (
	// ErrCommitInProgress is returned when a store is committed while another
	// commit of the same store has not finished.
	ErrCommitInProgress = errors.New("timeseries: commit already in progress")
	// ErrStoodDown is returned when another writer took over a store's object.
	ErrStoodDown = errors.New("timeseries: another writer took over the object")
	// ErrCorruptStore is returned when an object's stored keys do not follow
	// the store layout.
	ErrCorruptStore = errors.New("timeseries: corrupt store")
	// ErrUnknownEncoding is returned when a stored chunk uses an encoding this
	// version cannot read.
	ErrUnknownEncoding = errors.New("timeseries: unknown chunk encoding")
	// ErrValueRange is returned when a fitted series is appended a value too
	// large for its quantum.
	ErrValueRange = errors.New("timeseries: value out of the encoding's range")
)
