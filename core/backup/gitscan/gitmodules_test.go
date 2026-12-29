package backup_gitscan_test

import (
	"testing"

	backup_gitscan "github.com/s4wave/spacewave/core/backup/gitscan"
)

// TestParseGitmodulesKeyedByPath verifies that .gitmodules parsing keys
// submodules by path rather than section name, handling path-vs-name mismatches.
func TestParseGitmodulesKeyedByPath(t *testing.T) {
	// Include a submodule whose section name differs from its path.
	raw := []byte(`
[submodule "repos/go-prometheus-client-lite"]
	path = repos/client_golang
	url = spacewave://aperture/repo/go-prometheus-client-lite
[submodule "repos/spacewave"]
	path = repos/spacewave
	url = spacewave://aperture/repo/spacewave
[submodule "escape"]
	path = ../outside
	url = https://example.com/bad.git
`)
	got := backup_gitscan.ParseGitmodules(raw)
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(got), got)
	}
	if got[0].Path != "repos/client_golang" || got[0].Name != "repos/go-prometheus-client-lite" {
		t.Fatalf("entry 0 = %+v, want path repos/client_golang", got[0])
	}
	if got[1].Path != "repos/spacewave" {
		t.Fatalf("entry 1 = %+v, want path repos/spacewave", got[1])
	}
}

// TestParseSpacewaveGitURL verifies short, session-qualified, and space:// URLs.
func TestParseSpacewaveGitURL(t *testing.T) {
	// Parse all supported Spacewave Git remote forms.
	cases := []struct {
		raw       string
		wantOK    bool
		wantSpace string
		wantObj   string
	}{
		{raw: "spacewave://aperture/repo/spacewave", wantOK: true, wantSpace: "aperture", wantObj: "repo/spacewave"},
		{raw: "spacewave:///u/1/so/logbook/-/logbook/git", wantOK: true, wantSpace: "logbook", wantObj: "logbook/git"},
		{raw: "space://aperture/-/repo/spacewave", wantOK: true, wantSpace: "aperture", wantObj: "repo/spacewave"},
		{raw: "https://github.com/example/repo.git", wantOK: false},
		{raw: "git@github.com:example/repo.git", wantOK: false},
	}
	for _, tc := range cases {
		ref, ok := backup_gitscan.ParseSpacewaveGitURL(tc.raw)
		if ok != tc.wantOK {
			t.Fatalf("ParseSpacewaveGitURL(%q) ok=%v, want %v", tc.raw, ok, tc.wantOK)
		}
		if !tc.wantOK {
			continue
		}
		if ref.GetSpaceId() != tc.wantSpace || ref.GetObjectKey() != tc.wantObj {
			t.Fatalf("ParseSpacewaveGitURL(%q) = (%q, %q), want (%q, %q)", tc.raw, ref.GetSpaceId(), ref.GetObjectKey(), tc.wantSpace, tc.wantObj)
		}
	}
}
