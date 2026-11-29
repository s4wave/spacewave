package promstorage

import "github.com/pkg/errors"

// ErrReservedLabel is returned when a sample's labels carry a name that the
// store's target labels already provide.
var ErrReservedLabel = errors.New("prom: label name is set by the target")
