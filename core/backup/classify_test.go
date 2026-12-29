package core_backup_test

import (
	"os"
	"path/filepath"
	"testing"

	core_backup "github.com/s4wave/spacewave/core/backup"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// TestClassifierPreservesUserChoicesAndLocksSpacewaveState verifies that
// Classifier preserves user-confirmed folder rules (such as placing ~/legal)
// while unconditionally locking ~/.spacewave/ to EXCLUDE even if an existing
// profile attempts to override it.
func TestClassifierPreservesUserChoicesAndLocksSpacewaveState(t *testing.T) {
	// Populate a temporary home directory with ~/.spacewave, ~/legal, ~/shared, and ~/Documents.
	home := t.TempDir()
	for _, dir := range []string{".spacewave", "legal", "shared", "Documents"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Build an existing profile that confirms ~/legal and maliciously tries to
	// enable ~/.spacewave as PERSONAL_FILES.
	existing := &s4wave_backup.MachineProfile{
		MachineId: "mac-1",
		Folders: []*s4wave_backup.FolderRule{
			{
				Path:          ".spacewave",
				Disposition:   s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES,
				UserConfirmed: true,
			},
			{
				Path:          "legal",
				Disposition:   s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE,
				CrossSpaceRef: &s4wave_space.CrossSpaceRef{SpaceId: "legal-space", ObjectKey: "docs"},
				UserConfirmed: true,
			},
		},
	}

	// Classify with an additional KnownSpaceFolder for ~/shared.
	rules, err := core_backup.NewClassifier().Classify(t.Context(), home, core_backup.ClassifyOptions{
		ExistingProfile: existing,
		PersonalSpaceID: "personal-backup",
		SpaceFolders: []core_backup.KnownSpaceFolder{
			{
				Path: "shared",
				Ref:  &s4wave_space.CrossSpaceRef{SpaceId: "team-space", ObjectKey: "shared-files"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify ~/.spacewave stayed locked EXCLUDE, ~/legal kept the confirmed
	// CrossSpaceRef, ~/shared delegated to team-space, and ~/Documents stayed personal.
	byPath := make(map[string]*s4wave_backup.FolderRule, len(rules))
	for _, r := range rules {
		byPath[r.GetPath()] = r
	}
	if sw := byPath[".spacewave"]; sw == nil || sw.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE || !sw.GetLocked() {
		t.Fatalf(".spacewave rule = %+v, want locked EXCLUDE", sw)
	}
	if legal := byPath["legal"]; legal == nil || legal.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE || legal.GetCrossSpaceRef().GetSpaceId() != "legal-space" {
		t.Fatalf("legal rule = %+v, want confirmed CROSS_SPACE legal-space", legal)
	}
	if shared := byPath["shared"]; shared == nil || shared.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE || shared.GetCrossSpaceRef().GetSpaceId() != "team-space" {
		t.Fatalf("shared rule = %+v, want CROSS_SPACE team-space", shared)
	}
	if docs := byPath["Documents"]; docs == nil || docs.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES {
		t.Fatalf("Documents rule = %+v, want PERSONAL_FILES", docs)
	}
}

// TestClassifierCheckoutContainerWithStrayFilesAndSymlinks verifies that a
// checkout container such as ~/wt containing regular files or symlinks still
// expands per child instead of falling through to PERSONAL_FILES as a whole.
func TestClassifierCheckoutContainerWithStrayFilesAndSymlinks(t *testing.T) {
	// Populate ~/wt with a Space-backed Git repo, a regular file, and a symlink.
	home := t.TempDir()
	wtDir := filepath.Join(home, "wt")
	repoDir := filepath.Join(wtDir, "space-repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitConfig := "[remote \"origin\"]\n\turl = spacewave://aperture/repo/secret\n"
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "config"), []byte(gitConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "README.txt"), []byte("notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repoDir, filepath.Join(wtDir, "current-link")); err != nil {
		t.Fatal(err)
	}

	// Classify homeDir and verify ~/wt itself is NOT a PERSONAL_FILES rule.
	rules, err := core_backup.NewClassifier().Classify(t.Context(), home, core_backup.ClassifyOptions{
		PersonalSpaceID: "personal-backup",
	})
	if err != nil {
		t.Fatal(err)
	}
	byPath := make(map[string]*s4wave_backup.FolderRule, len(rules))
	for _, r := range rules {
		byPath[r.GetPath()] = r
	}
	if whole := byPath["wt"]; whole != nil {
		t.Fatalf("checkout container wt should be expanded, got whole rule %+v", whole)
	}
	if repo := byPath["wt/space-repo"]; repo == nil || repo.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE || repo.GetCrossSpaceRef().GetSpaceId() != "aperture" {
		t.Fatalf("wt/space-repo = %+v, want CROSS_SPACE aperture", repo)
	}
	if readme := byPath["wt/README.txt"]; readme == nil || readme.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES {
		t.Fatalf("wt/README.txt = %+v, want PERSONAL_FILES", readme)
	}
}

// TestClassifierExpandsNestedKnownSpaceAndNonPersonalRules verifies that a
// parent folder containing a nested KnownSpaceFolder or confirmed non-personal
// rule expands into child rules so foreign or excluded paths never leak into
// PERSONAL_FILES or DOTFILES.
func TestClassifierExpandsNestedKnownSpaceAndNonPersonalRules(t *testing.T) {
	// Populate nested directories under Documents and .config.
	home := t.TempDir()
	for _, dir := range []string{
		"Documents/work/team-repo",
		".config/nvim",
		".config/private-cache",
	} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "Documents", "diary.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Documents", "work", "personal.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Classify with a nested KnownSpaceFolder and a confirmed EXCLUDE under .config.
	rules, err := core_backup.NewClassifier().Classify(t.Context(), home, core_backup.ClassifyOptions{
		PersonalSpaceID: "personal-backup",
		SpaceFolders: []core_backup.KnownSpaceFolder{
			{
				Path: "Documents/work/team-repo",
				Ref:  &s4wave_space.CrossSpaceRef{SpaceId: "team-space", ObjectKey: "repo/team"},
			},
		},
		ExistingProfile: &s4wave_backup.MachineProfile{
			MachineId: "mac-1",
			Folders: []*s4wave_backup.FolderRule{
				{
					Path:          ".config/private-cache",
					Disposition:   s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
					UserConfirmed: true,
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify Documents and .config expanded so nested foreign/excluded paths stay isolated.
	byPath := make(map[string]*s4wave_backup.FolderRule, len(rules))
	for _, r := range rules {
		byPath[r.GetPath()] = r
	}
	if byPath["Documents"] != nil || byPath["Documents/work"] != nil || byPath[".config"] != nil {
		t.Fatalf("expected parent directories to expand, got rules: %+v", byPath)
	}
	if team := byPath["Documents/work/team-repo"]; team == nil || team.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE {
		t.Fatalf("Documents/work/team-repo = %+v, want CROSS_SPACE", team)
	}
	if diary := byPath["Documents/diary.txt"]; diary == nil || diary.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES {
		t.Fatalf("Documents/diary.txt = %+v, want PERSONAL_FILES", diary)
	}
	if nvim := byPath[".config/nvim"]; nvim == nil || nvim.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES {
		t.Fatalf(".config/nvim = %+v, want DOTFILES", nvim)
	}
	if cache := byPath[".config/private-cache"]; cache == nil || cache.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE {
		t.Fatalf(".config/private-cache = %+v, want EXCLUDE", cache)
	}
}

// TestClassifierCanonicalizesExtraForbiddenRoots verifies that symlinked
// ExtraForbiddenRoots lock both the symlink and its resolved target directory.
func TestClassifierCanonicalizesExtraForbiddenRoots(t *testing.T) {
	// Create a real directory and a symlink alias passed as ExtraForbiddenRoots.
	home := t.TempDir()
	realDir := filepath.Join(home, "real-state")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	aliasDir := filepath.Join(t.TempDir(), "state-symlink")
	if err := os.Symlink(realDir, aliasDir); err != nil {
		t.Fatal(err)
	}

	// Classify with only the symlinked alias in ExtraForbiddenRoots.
	rules, err := core_backup.NewClassifier().Classify(t.Context(), home, core_backup.ClassifyOptions{
		ExtraForbiddenRoots: []string{aliasDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	byPath := make(map[string]*s4wave_backup.FolderRule, len(rules))
	for _, r := range rules {
		byPath[r.GetPath()] = r
	}
	if got := byPath["real-state"]; got == nil || got.GetDisposition() != s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE || !got.GetLocked() {
		t.Fatalf("real-state = %+v, want locked EXCLUDE via canonicalized ExtraForbiddenRoots", got)
	}
}
