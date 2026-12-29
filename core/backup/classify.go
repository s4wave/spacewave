package core_backup

import (
	"cmp"
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
	backup_gitscan "github.com/s4wave/spacewave/core/backup/gitscan"
	"github.com/s4wave/spacewave/db/unixfs/folder"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// Classifier inspects a machine home directory and produces deterministic
// MachineProfile FolderRules.
type Classifier struct{}

// NewClassifier constructs a home-folder Classifier.
func NewClassifier() *Classifier {
	return &Classifier{}
}

// Classify scans homeDir and classifies its entries into FolderRules.
// ~/.spacewave/ and SPACEWAVE_STATE_PATH are always locked to EXCLUDE,
// other-Space folders emit CrossSpaceRef rows with zero foreign bytes copied,
// and ambiguous folders emit NEEDS_CHOICE so they stay out until decided.
func (c *Classifier) Classify(ctx context.Context, homeDir string, opts ClassifyOptions) ([]*s4wave_backup.FolderRule, error) {
	// Require a readable absolute home directory.
	if strings.TrimSpace(homeDir) == "" {
		return nil, ErrHomeDirRequired
	}
	absHome, err := filepath.Abs(homeDir)
	if err != nil {
		return nil, errors.Wrap(err, "resolve home directory")
	}
	entries, err := os.ReadDir(absHome)
	if err != nil {
		return nil, errors.Wrapf(err, "read home directory %q", absHome)
	}

	// Build canonicalized forbidden roots, known Space folders, confirmed
	// overrides, nested special paths, and ambiguous folder sets.
	forbidden := buildForbiddenRoots(absHome, opts.ExtraForbiddenRoots)
	knownSpaces := indexKnownSpaceFolders(absHome, opts.SpaceFolders, opts.PersonalSpaceID)
	confirmed := indexConfirmedRules(opts.ExistingProfile)
	nestedSpecial := buildNestedSpecialPaths(absHome, forbidden, knownSpaces, confirmed)
	needsChoice := buildNeedsChoiceSet(opts.NeedsChoiceNames)

	// Walk each top-level entry of homeDir in deterministic order.
	rulesByPath := make(map[string]*s4wave_backup.FolderRule, len(entries))
	addRule := func(r *s4wave_backup.FolderRule) {
		if r == nil || r.GetPath() == "" {
			return
		}
		rulesByPath[r.GetPath()] = r
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		fullPath := filepath.Join(absHome, name)
		relPath := path.Clean(name)
		c.classifyEntry(
			absHome, fullPath, relPath, entry, forbidden, knownSpaces,
			confirmed, nestedSpecial, needsChoice, opts.PersonalSpaceID, addRule,
		)
	}

	// Ensure ~/.spacewave is explicitly represented as locked EXCLUDE even when
	// it does not exist on disk yet.
	if _, ok := rulesByPath[".spacewave"]; !ok {
		addRule(&s4wave_backup.FolderRule{
			Path:        ".spacewave",
			Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
			Reason:      "Spacewave state directory",
			Locked:      true,
		})
	}

	// Sort all rules by home-relative path for stable MachineProfile diffs.
	rules := make([]*s4wave_backup.FolderRule, 0, len(rulesByPath))
	for _, r := range rulesByPath {
		rules = append(rules, r)
	}
	slices.SortFunc(rules, func(a, b *s4wave_backup.FolderRule) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	return rules, nil
}

// classifyEntry classifies one entry at relPath (fullPath) and appends one or
// more FolderRules via addRule.
func (c *Classifier) classifyEntry(
	absHome string,
	fullPath string,
	relPath string,
	entry os.DirEntry,
	forbidden []string,
	knownSpaces map[string]KnownSpaceFolder,
	confirmed map[string]*s4wave_backup.FolderRule,
	nestedSpecial map[string]struct{},
	needsChoice map[string]struct{},
	personalSpaceID string,
	addRule func(*s4wave_backup.FolderRule),
) {
	// Rule 1: Unconditionally lock Spacewave state roots and forbidden paths to EXCLUDE.
	if folder.IsForbiddenPath(fullPath, forbidden) || relPath == ".spacewave" || strings.HasPrefix(relPath, ".spacewave/") {
		addRule(&s4wave_backup.FolderRule{
			Path:        relPath,
			Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
			Reason:      "Spacewave state directory",
			Locked:      true,
		})
		return
	}

	// Rule 2: Preserve explicit user-confirmed decisions for non-forbidden paths,
	// unless a nested special child requires expanding this directory so foreign
	// or excluded children are never swept into a personal capture.
	if prev, ok := confirmed[relPath]; ok {
		if entry.IsDir() && isCapturedDisposition(prev.GetDisposition()) && hasNestedSpecialChild(relPath, nestedSpecial) {
			c.expandDirectoryChildren(
				absHome, fullPath, relPath, forbidden, knownSpaces,
				confirmed, nestedSpecial, needsChoice, personalSpaceID, prev.GetDisposition(), addRule,
			)
			return
		}
		addRule(prev.CloneVT())
		return
	}

	// Rule 3: Delegate folders explicitly bound to another Space.
	if known, ok := knownSpaces[relPath]; ok {
		reason := cmp.Or(strings.TrimSpace(known.Reason), "owned by another Space")
		addRule(&s4wave_backup.FolderRule{
			Path:          relPath,
			Disposition:   s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE,
			CrossSpaceRef: known.Ref.CloneVT(),
			Reason:        reason,
		})
		c.classifySpaceSubmodules(fullPath, relPath, known.Ref.GetSpaceId(), personalSpaceID, addRule)
		return
	}

	// Rule 4: Detect Git repositories, worktrees, Spacewave-backed repos,
	// macOS ~/Library, checkout containers, and directories containing nested
	// Space or non-personal rules.
	if entry.IsDir() {
		if remotes, isGit, err := backup_gitscan.ReadGitConfigRemotes(fullPath); err == nil && isGit {
			_, remoteURL, crossRef := backup_gitscan.SelectPrimaryRemote(remotes)
			if crossRef != nil && crossRef.GetSpaceId() != personalSpaceID {
				addRule(&s4wave_backup.FolderRule{
					Path:          relPath,
					Disposition:   s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE,
					CrossSpaceRef: crossRef,
					GitRemoteUrl:  remoteURL,
					Reason:        "Spacewave Git remote",
				})
				c.classifySpaceSubmodules(fullPath, relPath, crossRef.GetSpaceId(), personalSpaceID, addRule)
				return
			}
			addRule(&s4wave_backup.FolderRule{
				Path:         relPath,
				Disposition:  s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_GIT_CHECKOUT,
				GitRemoteUrl: remoteURL,
				Reason:       "Git checkout",
			})
			c.classifySpaceSubmodules(fullPath, relPath, "", personalSpaceID, addRule)
			return
		}

		// Rule 5: Inspect macOS ~/Library selectively (never capture Mail,
		// Messages, Safari, or Caches).
		if relPath == "Library" {
			c.classifyLibrary(fullPath, addRule)
			return
		}

		// Rule 6: Expand checkout container directories (such as ~/wt or
		// ~/repos) whenever any child is a Git checkout or Space folder, even
		// if regular files or symlinks also sit in the container.
		if isCheckoutContainerName(relPath) && c.expandCheckoutContainer(
			absHome, fullPath, relPath, forbidden, knownSpaces,
			confirmed, nestedSpecial, needsChoice, personalSpaceID, addRule,
		) {
			return
		}

		// Rule 6b: Expand any directory that contains a nested Space folder,
		// forbidden state directory, or confirmed non-personal rule so foreign
		// bytes are never captured through a parent PERSONAL_FILES/DOTFILES rule.
		if hasNestedSpecialChild(relPath, nestedSpecial) {
			fallbackDisp := s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES
			if isDotfileHomeEntry(relPath) {
				fallbackDisp = s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES
			}
			c.expandDirectoryChildren(
				absHome, fullPath, relPath, forbidden, knownSpaces,
				confirmed, nestedSpecial, needsChoice, personalSpaceID, fallbackDisp, addRule,
			)
			return
		}
	}

	// Rule 7: Exclude caches, build artifacts, and OS trash directories.
	if isExcludedHomeEntry(path.Base(relPath)) {
		addRule(&s4wave_backup.FolderRule{
			Path:        relPath,
			Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
			Reason:      "cache or temporary directory",
		})
		return
	}

	// Rule 8: Keep key directories out of raw UnixFS capture so portable keys
	// stay in spacewave/secret objects.
	if isSecretHomeEntry(relPath) {
		addRule(&s4wave_backup.FolderRule{
			Path:        relPath,
			Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_SECRETS,
			Reason:      "portable keys stored as Secrets",
		})
		return
	}

	// Rule 9: Hold ambiguous folders such as ~/legal out of backup until the
	// user chooses how to place them.
	if _, ambiguous := needsChoice[relPath]; ambiguous {
		addRule(&s4wave_backup.FolderRule{
			Path:        relPath,
			Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_NEEDS_CHOICE,
			Reason:      "needs a choice before backing up",
		})
		return
	}

	// Rule 10: Classify known shell and editor setup dotfiles.
	if isDotfileHomeEntry(relPath) {
		addRule(&s4wave_backup.FolderRule{
			Path:        relPath,
			Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES,
			Reason:      "shell or editor setup",
		})
		return
	}

	// Rule 11: Default remaining user folders and files to personal capture.
	addRule(&s4wave_backup.FolderRule{
		Path:        relPath,
		Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES,
		Reason:      "personal files",
	})
}

// classifySpaceSubmodules reads .gitmodules keyed by path and emits additional
// CrossSpaceRef rows for submodules belonging to a different Space than their
// superproject.
func (c *Classifier) classifySpaceSubmodules(
	repoAbs string,
	repoRel string,
	parentSpaceID string,
	personalSpaceID string,
	addRule func(*s4wave_backup.FolderRule),
) {
	// Parse .gitmodules if present on disk.
	data, err := os.ReadFile(filepath.Join(repoAbs, ".gitmodules"))
	if err != nil {
		return
	}
	for _, sub := range backup_gitscan.ParseGitmodules(data) {
		subRel := path.Join(repoRel, sub.Path)
		ref, isSpace := backup_gitscan.ParseSpacewaveGitURL(sub.URL)
		if !isSpace {
			subAbs := filepath.Join(repoAbs, filepath.FromSlash(sub.Path))
			if remotes, isGit, err := backup_gitscan.ReadGitConfigRemotes(subAbs); err == nil && isGit {
				_, _, ref = backup_gitscan.SelectPrimaryRemote(remotes)
				isSpace = ref != nil
			}
		}
		if !isSpace || ref.GetSpaceId() == personalSpaceID || ref.GetSpaceId() == parentSpaceID {
			continue
		}
		addRule(&s4wave_backup.FolderRule{
			Path:          subRel,
			Disposition:   s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE,
			CrossSpaceRef: ref,
			GitRemoteUrl:  sub.URL,
			Reason:        "Spacewave submodule",
		})
	}
}

// classifyLibrary classifies macOS ~/Library subdirectories without requesting
// Full Disk Access or capturing Messages, Mail, Safari, or Caches.
func (c *Classifier) classifyLibrary(libraryAbs string, addRule func(*s4wave_backup.FolderRule)) {
	// Exclude protected apps and caches when present.
	for _, sub := range []struct {
		name   string
		disp   s4wave_backup.FolderDisposition
		reason string
	}{
		{name: "Caches", disp: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE, reason: "application caches"},
		{name: "Messages", disp: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE, reason: "excluded by policy (no Full Disk Access)"},
		{name: "Mail", disp: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE, reason: "excluded by policy (no Full Disk Access)"},
		{name: "Safari", disp: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE, reason: "excluded by policy (no Full Disk Access)"},
		{name: "Preferences", disp: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_APP_SETTINGS, reason: "macOS app settings"},
	} {
		if _, err := os.Stat(filepath.Join(libraryAbs, sub.name)); err == nil {
			addRule(&s4wave_backup.FolderRule{
				Path:        path.Join("Library", sub.name),
				Disposition: sub.disp,
				Reason:      sub.reason,
			})
		}
	}
}

// expandCheckoutContainer expands a container directory such as ~/wt or
// ~/repos whenever at least one child is a Git checkout, known Space folder,
// or ancestor of a nested special rule. Stray regular files or symlinks inside
// the container are classified individually so the container never falls
// through to PERSONAL_FILES as a whole.
func (c *Classifier) expandCheckoutContainer(
	absHome string,
	containerAbs string,
	containerRel string,
	forbidden []string,
	knownSpaces map[string]KnownSpaceFolder,
	confirmed map[string]*s4wave_backup.FolderRule,
	nestedSpecial map[string]struct{},
	needsChoice map[string]struct{},
	personalSpaceID string,
	addRule func(*s4wave_backup.FolderRule),
) bool {
	// Inspect child entries to see if any child is a checkout, Space folder,
	// or nested special path without bailing on regular files or symlinks.
	children, err := os.ReadDir(containerAbs)
	if err != nil || len(children) == 0 {
		return false
	}
	foundCheckout := hasNestedSpecialChild(containerRel, nestedSpecial)
	for _, child := range children {
		if foundCheckout {
			break
		}
		childRel := path.Join(containerRel, child.Name())
		childAbs := filepath.Join(containerAbs, child.Name())
		if _, ok := knownSpaces[childRel]; ok {
			foundCheckout = true
			break
		}
		if child.IsDir() {
			if _, isGit, err := backup_gitscan.ReadGitConfigRemotes(childAbs); err == nil && isGit {
				foundCheckout = true
			}
		}
	}
	if !foundCheckout {
		return false
	}

	// Classify every child individually so Space checkouts delegate cleanly
	// and non-directory files never cause sibling repos to copy into backup.
	for _, child := range children {
		childRel := path.Join(containerRel, child.Name())
		childAbs := filepath.Join(containerAbs, child.Name())
		c.classifyEntry(
			absHome, childAbs, childRel, child, forbidden, knownSpaces,
			confirmed, nestedSpecial, needsChoice, personalSpaceID, addRule,
		)
	}
	return true
}

// expandDirectoryChildren expands a directory containing nested Space folders,
// forbidden paths, or non-personal confirmed rules, classifying each child
// individually and preserving inheritedDisposition for ordinary siblings.
func (c *Classifier) expandDirectoryChildren(
	absHome string,
	dirAbs string,
	dirRel string,
	forbidden []string,
	knownSpaces map[string]KnownSpaceFolder,
	confirmed map[string]*s4wave_backup.FolderRule,
	nestedSpecial map[string]struct{},
	needsChoice map[string]struct{},
	personalSpaceID string,
	inheritedDisposition s4wave_backup.FolderDisposition,
	addRule func(*s4wave_backup.FolderRule),
) {
	// Read directory entries; skip empty or unreadable directories.
	children, err := os.ReadDir(dirAbs)
	if err != nil {
		return
	}

	// Classify each child and preserve DOTFILES inheritance for plain siblings
	// under an expanded dotfile directory such as ~/.config.
	for _, child := range children {
		childRel := path.Join(dirRel, child.Name())
		childAbs := filepath.Join(dirAbs, child.Name())
		c.classifyEntry(
			absHome, childAbs, childRel, child, forbidden, knownSpaces,
			confirmed, nestedSpecial, needsChoice, personalSpaceID, func(r *s4wave_backup.FolderRule) {
				if r != nil && r.GetPath() == childRel &&
					r.GetDisposition() == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES &&
					inheritedDisposition == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES {
					r.Disposition = s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES
					r.Reason = "shell or editor setup"
				}
				addRule(r)
			},
		)
	}
}

// buildForbiddenRoots combines ~/.spacewave/, SPACEWAVE_STATE_PATH, and
// canonicalized caller-supplied extra forbidden paths.
func buildForbiddenRoots(absHome string, extra []string) []string {
	candidates := append(folder.ForbiddenRootsForHome(absHome), extra...)
	return folder.CanonicalizeRoots(candidates)
}

// buildNestedSpecialPaths collects home-relative paths for all known Space
// folders, confirmed non-personal rules, and forbidden roots inside absHome so
// parent directories expand rather than sweeping them into PERSONAL_FILES.
func buildNestedSpecialPaths(
	absHome string,
	forbidden []string,
	knownSpaces map[string]KnownSpaceFolder,
	confirmed map[string]*s4wave_backup.FolderRule,
) map[string]struct{} {
	// Record all nested Space folders and confirmed non-personal rules.
	out := make(map[string]struct{}, len(knownSpaces)+len(confirmed)+len(forbidden))
	for rel := range knownSpaces {
		out[rel] = struct{}{}
	}
	for rel, rule := range confirmed {
		if !isCapturedDisposition(rule.GetDisposition()) {
			out[rel] = struct{}{}
		}
	}

	// Record any forbidden root (such as SPACEWAVE_STATE_PATH or extra roots)
	// that resides inside absHome, checking both raw and canonical home paths.
	homeForms := folder.CanonicalizeRoots([]string{absHome})
	for _, h := range homeForms {
		for _, forb := range forbidden {
			if rel := normalizeHomeRelative(h, forb); rel != "" {
				out[rel] = struct{}{}
			}
		}
	}
	return out
}

// hasNestedSpecialChild reports whether any path in nestedSpecial lies strictly
// beneath parentRel.
func hasNestedSpecialChild(parentRel string, nestedSpecial map[string]struct{}) bool {
	prefix := parentRel + "/"
	for p := range nestedSpecial {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// isCapturedDisposition reports whether disp writes files into the backup
// Space's UnixFS tree.
func isCapturedDisposition(disp s4wave_backup.FolderDisposition) bool {
	return disp == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES ||
		disp == s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_DOTFILES
}

// indexKnownSpaceFolders normalizes caller-supplied Space folder mappings by
// clean home-relative path, skipping any mapping to the Personal Backup Space.
func indexKnownSpaceFolders(absHome string, folders []KnownSpaceFolder, personalSpaceID string) map[string]KnownSpaceFolder {
	out := make(map[string]KnownSpaceFolder, len(folders))
	for _, f := range folders {
		if f.Ref == nil || strings.TrimSpace(f.Ref.GetSpaceId()) == "" || strings.TrimSpace(f.Ref.GetObjectKey()) == "" {
			continue
		}
		if personalSpaceID != "" && f.Ref.GetSpaceId() == personalSpaceID {
			continue
		}
		rel := normalizeHomeRelative(absHome, f.Path)
		if rel == "" {
			continue
		}
		out[rel] = f
	}
	return out
}

// indexConfirmedRules collects user-confirmed rules from an existing profile.
func indexConfirmedRules(profile *s4wave_backup.MachineProfile) map[string]*s4wave_backup.FolderRule {
	if profile == nil {
		return nil
	}
	out := make(map[string]*s4wave_backup.FolderRule)
	for _, rule := range profile.GetFolders() {
		if rule == nil || !rule.GetUserConfirmed() {
			continue
		}
		clean := path.Clean(rule.GetPath())
		if clean == "" || clean == "." || clean == ".spacewave" || strings.HasPrefix(clean, ".spacewave/") {
			continue
		}
		out[clean] = rule
	}
	return out
}

// buildNeedsChoiceSet returns the set of ambiguous top-level folders kept out
// of backup until the user picks an owning Space or disposition.
func buildNeedsChoiceSet(extra []string) map[string]struct{} {
	out := map[string]struct{}{
		"legal": {},
	}
	for _, name := range extra {
		clean := path.Clean(filepath.ToSlash(strings.TrimSpace(name)))
		if clean != "" && clean != "." && clean != ".." && !strings.HasPrefix(clean, "/") && !strings.HasPrefix(clean, "../") {
			out[clean] = struct{}{}
		}
	}
	return out
}

// normalizeHomeRelative converts raw into a clean slash-separated path inside
// absHome, returning empty string when raw escapes absHome.
func normalizeHomeRelative(absHome, raw string) string {
	// Resolve absolute inputs against absHome and convert to slash form.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var candidate string
	if filepath.IsAbs(trimmed) {
		rel, err := filepath.Rel(absHome, filepath.Clean(trimmed))
		if err != nil {
			return ""
		}
		candidate = filepath.ToSlash(rel)
	} else {
		candidate = filepath.ToSlash(trimmed)
	}

	// Reject empty or escaping paths after normalization.
	clean := path.Clean(candidate)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
		return ""
	}
	return clean
}

// isCheckoutContainerName reports whether name is a conventional directory
// holding multiple Git checkouts or worktrees.
func isCheckoutContainerName(name string) bool {
	switch name {
	case "wt", "worktrees", "repos", "src", "code", "projects":
		return true
	default:
		return false
	}
}

// isExcludedHomeEntry reports whether a top-level home entry is a cache,
// temporary directory, or OS metadata file excluded by default.
func isExcludedHomeEntry(name string) bool {
	switch name {
	case ".Trash", ".cache", ".npm", ".bun", ".cargo", ".rustup",
		".gradle", ".m2", ".DS_Store", "Caches", "tmp", ".tmp", "node_modules":
		return true
	default:
		return false
	}
}

// isSecretHomeEntry reports whether a top-level home entry holds private keys
// that must be managed through spacewave/secret rather than raw UnixFS files.
func isSecretHomeEntry(name string) bool {
	switch name {
	case ".ssh", ".gnupg":
		return true
	default:
		return false
	}
}

// isDotfileHomeEntry reports whether a top-level home entry is a shell or
// editor setup file or directory.
func isDotfileHomeEntry(name string) bool {
	switch name {
	case ".zshrc", ".zprofile", ".zshenv", ".bashrc", ".bash_profile", ".profile",
		".gitconfig", ".tmux.conf", ".vimrc", ".ideavimrc", ".inputrc", ".config", ".emacs.d", ".doom.d":
		return true
	default:
		return false
	}
}
