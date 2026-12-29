package backup_macos

import (
	stderrors "errors"
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"
)

// TestValidateAndParsePlistXML verifies XML plist validation and LaunchAgent metadata extraction.
func TestValidateAndParsePlistXML(t *testing.T) {
	// Validate a well-formed LaunchAgent XML plist and extract its fields.
	xmlData := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.example.worker</string>
	<key>Program</key>
	<string>/usr/local/bin/worker</string>
	<key>ProgramArguments</key>
	<array>
		<string>/usr/local/bin/worker</string>
		<string>--serve</string>
	</array>
</dict>
</plist>`)
	assert.NilError(t, ValidatePlistXML(xmlData))
	meta, err := ParseLaunchAgentMetadata(xmlData)
	assert.NilError(t, err)
	assert.Equal(t, meta.Label, "com.example.worker")
	assert.Equal(t, meta.Program, "/usr/local/bin/worker")
	assert.DeepEqual(t, meta.ProgramArguments, []string{"/usr/local/bin/worker", "--serve"})

	// Reject empty, binary, non-plist XML, and malformed XML payloads.
	assert.Assert(t, stderrors.Is(ValidatePlistXML(nil), ErrInvalidPlistXML))
	assert.Assert(t, stderrors.Is(ValidatePlistXML([]byte("bplist00stub")), ErrInvalidPlistXML))
	assert.Assert(t, stderrors.Is(ValidatePlistXML([]byte("<root></root>")), ErrInvalidPlistXML))
	assert.Assert(t, stderrors.Is(ValidatePlistXML([]byte("<plist><dict></plist>")), ErrInvalidPlistXML))
}

// TestRejectSymlinkPath verifies missing, regular, symlink, and non-ENOENT lstat behavior.
func TestRejectSymlinkPath(t *testing.T) {
	// Create a regular file and a symlink inside a temp directory.
	dir := t.TempDir()
	regPath := filepath.Join(dir, "regular.plist")
	linkPath := filepath.Join(dir, "link.plist")
	missingPath := filepath.Join(dir, "missing.plist")
	assert.NilError(t, os.WriteFile(regPath, []byte("ok"), 0o600))
	assert.NilError(t, os.Symlink(regPath, linkPath))

	// Allow missing paths and regular files while rejecting symlinks.
	assert.NilError(t, RejectSymlinkPath(missingPath))
	assert.NilError(t, RejectSymlinkPath(regPath))
	assert.Assert(t, stderrors.Is(RejectSymlinkPath(linkPath), ErrSymlinkTarget))

	// Propagate non-ENOENT lstat errors such as ENOTDIR under a regular file.
	notDirErr := RejectSymlinkPath(filepath.Join(regPath, "child.plist"))
	assert.Assert(t, notDirErr != nil)
	assert.Assert(t, !stderrors.Is(notDirErr, ErrSymlinkTarget))
}
