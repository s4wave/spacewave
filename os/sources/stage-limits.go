package os_sources

import (
	"io"

	"github.com/pkg/errors"
)

const (
	// DefaultMaxFileBytes caps a single staged regular file at 256 MiB.
	DefaultMaxFileBytes int64 = 256 << 20
	// DefaultMaxTotalBytes caps total staged bytes per role tree at 2 GiB.
	DefaultMaxTotalBytes int64 = 2 << 30
	// DefaultMaxEntryCount caps total entries per staged role tree at 200,000.
	DefaultMaxEntryCount = 200000
	// DefaultMaxMetadataBytes caps metadata files (configs, indices, control
	// files, manifests) read into memory at 16 MiB.
	DefaultMaxMetadataBytes int64 = 16 << 20
	// DefaultMaxELFInspectBytes caps ELF binary inspection buffers at 64 MiB.
	DefaultMaxELFInspectBytes int64 = 64 << 20
)

// StageLimits bounds memory and artifact sizes during streaming staging and
// UnixFS import so oversized or hostile archives fail closed.
type StageLimits struct {
	// MaxFileBytes is the maximum permitted size of one regular file.
	MaxFileBytes int64
	// MaxTotalBytes is the maximum cumulative regular file bytes in one tree.
	MaxTotalBytes int64
	// MaxEntryCount is the maximum number of tar/tree entries in one tree.
	MaxEntryCount int
	// MaxMetadataBytes is the maximum bytes buffered for metadata files.
	MaxMetadataBytes int64
	// MaxELFInspectBytes is the maximum bytes buffered when inspecting an ELF.
	MaxELFInspectBytes int64
}

// DefaultStageLimits returns conservative production bounds for staging.
func DefaultStageLimits() StageLimits {
	return StageLimits{
		MaxFileBytes:       DefaultMaxFileBytes,
		MaxTotalBytes:      DefaultMaxTotalBytes,
		MaxEntryCount:      DefaultMaxEntryCount,
		MaxMetadataBytes:   DefaultMaxMetadataBytes,
		MaxELFInspectBytes: DefaultMaxELFInspectBytes,
	}
}

// Effective fills any zero or negative fields in l with DefaultStageLimits.
func (l StageLimits) Effective() StageLimits {
	// Apply defaults for each unset limit field.
	def := DefaultStageLimits()
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = def.MaxFileBytes
	}
	if l.MaxTotalBytes <= 0 {
		l.MaxTotalBytes = def.MaxTotalBytes
	}
	if l.MaxEntryCount <= 0 {
		l.MaxEntryCount = def.MaxEntryCount
	}
	if l.MaxMetadataBytes <= 0 {
		l.MaxMetadataBytes = def.MaxMetadataBytes
	}
	if l.MaxELFInspectBytes <= 0 {
		l.MaxELFInspectBytes = def.MaxELFInspectBytes
	}
	return l
}

// ReadBounded reads all bytes from r up to limit bytes, failing closed with
// ErrArtifactTooLarge if r contains more than limit bytes.
func ReadBounded(r io.Reader, limit int64, label string) ([]byte, error) {
	// Enforce a positive byte limit and read at most limit+1 bytes.
	if limit <= 0 {
		limit = DefaultMaxMetadataBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.Wrapf(ErrArtifactTooLarge, "%s exceeds limit of %d bytes", label, limit)
	}
	return data, nil
}
