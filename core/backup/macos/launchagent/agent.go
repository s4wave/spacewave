package backup_macos_launchagent

// Agent represents one user-authored plist from ~/Library/LaunchAgents.
type Agent struct {
	// Filename is the base plist filename (such as com.example.sync.plist).
	Filename string
	// Label is the plist Label key parsed from XML.
	Label string
	// Program is the optional Program key parsed from XML.
	Program string
	// ProgramArguments lists the optional ProgramArguments array parsed from XML.
	ProgramArguments []string
	// XML holds the normalized XML1 plist bytes.
	XML []byte
	// SHA256 holds the lowercase hex SHA-256 digest of XML.
	SHA256 string
	// SourceMtimeUnixNano records the source file modification time in Unix nanoseconds.
	SourceMtimeUnixNano int64
	// SourceSize records the source file size in bytes.
	SourceSize int64
}
