//go:build !goscript

package timeseries

import (
	"time"

	"github.com/prometheus/prometheus/model/labels"
)

// Config is how a store keeps an object's samples.
type Config struct {
	// Retention is how long the object keeps samples, measured back from the
	// latest committed sample.
	Retention time.Duration
	// StatusKey is the owner's key that marks the current writer. Each commit
	// writes the pending status under it and stands the store down when the
	// key holds a value this store did not write. It must not start with the
	// store's key prefixes.
	StatusKey []byte
	// Encoding returns the encoding of the series lset, the labels Append
	// receives. Nil keeps every series exactly in XOR chunks.
	Encoding func(lset labels.Labels) Encoding
}
