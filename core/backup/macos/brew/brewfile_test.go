package backup_macos_brew

import (
	stderrors "errors"
	"strings"
	"testing"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	"gotest.tools/v3/assert"
)

// TestParseBrewfileValid verifies parsing of real Homebrew 4-7 Brewfile directives and comments.
func TestParseBrewfileValid(t *testing.T) {
	// Parse a Brewfile exercising taps, formulae, casks, mas, vscode, language tools, and cask_args.
	raw := strings.Join([]string{
		`cask_args appdir: "/Applications"`,
		`tap "oven-sh/bun"`,
		`tap "minio/stable", trusted: { formulae: ["mc", "minio"] }`,
		`# Open-source JavaScript runtime`,
		`brew "node", link: false # keep unlinked`,
		`# Fast terminal emulator`,
		`cask "ghostty"`,
		`mas "Xcode", id: 497799835`,
		`vscode "golang.go"`,
		`go "golang.org/x/tools/gopls"`,
		`cargo "ripgrep"`,
		`uv "ruff"`,
		`npm "typescript"`,
	}, "\n") + "\n"
	doc, err := ParseBrewfile(raw)
	assert.NilError(t, err)

	// Verify entry count, parsed fields, attached description comments, and digest.
	assert.Equal(t, len(doc.Entries), 11)
	assert.Equal(t, len(doc.Issues), 0)
	assert.Assert(t, len(doc.SHA256) == 64)
	assert.Equal(t, doc.Entries[0].Kind, KindCaskArgs)
	assert.Equal(t, doc.Entries[2].Kind, KindTap)
	assert.Equal(t, doc.Entries[2].Name, "minio/stable")
	assert.Equal(t, doc.Entries[3].Kind, KindBrew)
	assert.Equal(t, doc.Entries[3].Name, "node")
	assert.Equal(t, doc.Entries[3].Description, "Open-source JavaScript runtime")
	assert.Equal(t, doc.Entries[3].Options, "link: false")
	assert.Equal(t, doc.Entries[5].Kind, KindMas)
	assert.Equal(t, doc.Entries[5].Name, "Xcode")
	assert.Equal(t, doc.Entries[5].MasID, int64(497799835))
}

// TestParseBrewfileDryRunRejectsMalformed verifies invalid Brewfile lines fail dry-run parsing.
func TestParseBrewfileDryRunRejectsMalformed(t *testing.T) {
	// Test each syntax error class against ParseBrewfile.
	cases := []struct {
		name string
		raw  string
	}{
		{name: "unknown directive", raw: `bogus "foo"`},
		{name: "unterminated quote", raw: `brew "git`},
		{name: "unclosed brace", raw: `tap "minio/stable", trusted: { formulae: ["mc"]`},
		{name: "missing mas id", raw: `mas "Xcode"`},
		{name: "zero mas id", raw: `mas "Xcode", id: 0`},
		{name: "missing comma", raw: `brew "git" link: false`},
		{name: "trailing comma", raw: `brew "git",`},
		{name: "empty name", raw: `brew ""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseBrewfile(tc.raw)
			assert.Assert(t, stderrors.Is(err, backup_macos.ErrInvalidBrewfile), "expected ErrInvalidBrewfile for %q, got %v", tc.raw, err)
		})
	}
}

// TestParseBrewfileDuplicateIssues verifies duplicate entries record non-fatal parse issues.
func TestParseBrewfileDuplicateIssues(t *testing.T) {
	raw := "brew \"git\"\nbrew \"git\"\n"
	doc, err := ParseBrewfile(raw)
	assert.NilError(t, err)
	assert.Equal(t, len(doc.Entries), 2)
	assert.Equal(t, len(doc.Issues), 1)
	assert.Equal(t, doc.Issues[0].Line, 2)
}

// TestFilterBrewfileDropsKindWithComments verifies excluded directives drop their attached descriptions.
func TestFilterBrewfileDropsKindWithComments(t *testing.T) {
	raw := "# Git VCS\nbrew \"git\"\n# Apple IDE\nmas \"Xcode\", id: 497799835\ncask \"ghostty\"\n"
	filtered := FilterBrewfile(raw, map[EntryKind]bool{KindMas: true})
	assert.Equal(t, filtered, "# Git VCS\nbrew \"git\"\ncask \"ghostty\"\n")
}
