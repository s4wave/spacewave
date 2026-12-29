package bldr_sandbox

const (
	// DefaultMaxBundleBytes caps the serialized bundle.pb payload at 4 MiB.
	DefaultMaxBundleBytes = 4 << 20
	// DefaultMaxLogBytes caps the plain build.log file at 1 MiB.
	DefaultMaxLogBytes = 1 << 20
	// DefaultMaxArtifactBytes caps total file bytes across dist and assets at 256 MiB.
	DefaultMaxArtifactBytes = 256 << 20
	// DefaultMaxArtifactFiles caps total regular files across dist and assets.
	DefaultMaxArtifactFiles = 10000
	// DefaultMaxArtifactDirs caps total directories across dist and assets.
	DefaultMaxArtifactDirs = 2000
	// DefaultMaxPathDepth caps directory nesting depth inside dist and assets.
	DefaultMaxPathDepth = 64
	// DefaultMaxLogEntries caps structured build log entries carried by the bundle.
	DefaultMaxLogEntries = 2000
	// DefaultMaxLogMessageBytes caps each structured build log message.
	DefaultMaxLogMessageBytes = 8192
)

// BundleLimits bounds the untrusted /out artifact bundle ingested by the
// trusted Forge Worker. Zero fields fall back to their conservative defaults.
type BundleLimits struct {
	// MaxBundleBytes bounds the size of bundle.pb in bytes.
	MaxBundleBytes int64
	// MaxLogBytes bounds the size of build.log in bytes.
	MaxLogBytes int64
	// MaxArtifactBytes bounds total regular file bytes across dist and assets.
	MaxArtifactBytes int64
	// MaxArtifactFiles bounds total regular file count across dist and assets.
	MaxArtifactFiles int
	// MaxArtifactDirs bounds total directory count across dist and assets.
	MaxArtifactDirs int
	// MaxPathDepth bounds directory depth inside dist and assets.
	MaxPathDepth int
	// MaxLogEntries bounds the number of structured log entries ingested.
	MaxLogEntries int
	// MaxLogMessageBytes bounds the byte length of one log message.
	MaxLogMessageBytes int
}

// Effective returns l with any zero or negative field replaced by its default.
func (l BundleLimits) Effective() BundleLimits {
	// Fill unset byte and tree size limits with conservative defaults.
	if l.MaxBundleBytes <= 0 {
		l.MaxBundleBytes = DefaultMaxBundleBytes
	}
	if l.MaxLogBytes <= 0 {
		l.MaxLogBytes = DefaultMaxLogBytes
	}
	if l.MaxArtifactBytes <= 0 {
		l.MaxArtifactBytes = DefaultMaxArtifactBytes
	}
	if l.MaxArtifactFiles <= 0 {
		l.MaxArtifactFiles = DefaultMaxArtifactFiles
	}
	if l.MaxArtifactDirs <= 0 {
		l.MaxArtifactDirs = DefaultMaxArtifactDirs
	}

	// Fill unset path depth and structured log limits with defaults.
	if l.MaxPathDepth <= 0 {
		l.MaxPathDepth = DefaultMaxPathDepth
	}
	if l.MaxLogEntries <= 0 {
		l.MaxLogEntries = DefaultMaxLogEntries
	}
	if l.MaxLogMessageBytes <= 0 {
		l.MaxLogMessageBytes = DefaultMaxLogMessageBytes
	}
	return l
}
