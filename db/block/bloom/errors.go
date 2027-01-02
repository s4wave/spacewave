package bloom

import "github.com/pkg/errors"

// ErrIncompatibleBloom is returned when two bloom filters disagree on the
// parameters that let one filter be merged with the other.
var ErrIncompatibleBloom = errors.New("incompatible bloom filters")

// ErrInconsistentBloom is returned for a bloom filter whose words hold fewer
// bits than its size.
var ErrInconsistentBloom = errors.New("bloom filter holds fewer bits than its size")

// ErrTooManyHashes is returned for a bloom filter with more than maxHashes hash
// functions.
var ErrTooManyHashes = errors.New("bloom filter has too many hash functions")
