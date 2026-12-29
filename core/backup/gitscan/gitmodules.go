package backup_gitscan

import (
	"cmp"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// SubmoduleEntry is one submodule declared in .gitmodules, keyed by Path
// rather than section name so path-vs-name mismatches resolve accurately.
type SubmoduleEntry struct {
	// Name is the section name inside [submodule "<name>"].
	Name string
	// Path is the clean slash-separated submodule path relative to the repo root.
	Path string
	// URL is the configured submodule remote URL.
	URL string
}

// ParseGitmodules parses .gitmodules bytes and returns submodule entries keyed
// by path (not section name) and sorted by path.
func ParseGitmodules(data []byte) []SubmoduleEntry {
	// Parse each [submodule "<name>"] block and accumulate its path and url.
	type rawSection struct {
		name string
		path string
		url  string
	}
	var sections []rawSection
	var cur *rawSection
	for line := range strings.Lines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if name, ok := parseGitSectionHeader(trimmed, "submodule"); ok {
				sections = append(sections, rawSection{name: name})
				cur = &sections[len(sections)-1]
			} else {
				cur = nil
			}
			continue
		}
		if cur == nil {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		val = unquoteGitConfigValue(val)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "path":
			cur.path = val
		case "url":
			cur.url = val
		}
	}

	// Key entries strictly by clean relative path so path-vs-name mismatches
	// never misaddress a submodule.
	byPath := make(map[string]SubmoduleEntry, len(sections))
	for _, sec := range sections {
		cleanPath := path.Clean(filepath.ToSlash(strings.TrimSpace(sec.path)))
		if cleanPath == "" || cleanPath == "." || cleanPath == ".." || strings.HasPrefix(cleanPath, "/") || strings.HasPrefix(cleanPath, "../") {
			continue
		}
		byPath[cleanPath] = SubmoduleEntry{
			Name: sec.name,
			Path: cleanPath,
			URL:  strings.TrimSpace(sec.url),
		}
	}

	// Return submodule entries sorted deterministically by path.
	entries := make([]SubmoduleEntry, 0, len(byPath))
	for _, entry := range byPath {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b SubmoduleEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return entries
}

// ReadGitConfigRemotes checks whether repoDir is a Git checkout or worktree
// and returns its configured remote URLs by remote name without spawning git.
func ReadGitConfigRemotes(repoDir string) (map[string]string, bool, error) {
	// Resolve the repository gitdir and optional commondir.
	gitDir, commonDir, ok, err := resolveGitDirs(repoDir)
	if err != nil || !ok {
		return nil, ok, err
	}

	// Read remotes from commondir/config first, then overlay gitdir/config so
	// per-worktree or submodule config overrides take precedence.
	remotes := make(map[string]string)
	if commonDir != "" && commonDir != gitDir {
		if data, err := readFileInRoot(commonDir, "config"); err == nil {
			parseGitConfigRemotesInto(data, remotes)
		}
	}
	if data, err := readFileInRoot(gitDir, "config"); err == nil {
		parseGitConfigRemotesInto(data, remotes)
	}
	return remotes, true, nil
}

// IsLinkedWorktree reports whether repoDir is a linked Git worktree whose .git
// file points into a worktrees metadata directory.
func IsLinkedWorktree(repoDir string) bool {
	// Linked worktrees always have a regular .git file pointing to gitdir.
	dotGit := filepath.Join(repoDir, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	gitDir, commonDir, ok, err := resolveGitDirs(repoDir)
	if err != nil || !ok {
		return false
	}
	if commonDir != "" && commonDir != gitDir {
		return true
	}
	return strings.Contains(filepath.ToSlash(gitDir), "/.git/worktrees/")
}

// SelectPrimaryRemote picks the primary remote name, URL, and optional
// CrossSpaceRef from remotes. Spacewave remotes take precedence so a checkout
// with both a Spacewave remote and a mirror remote still delegates by
// CrossSpaceRef.
func SelectPrimaryRemote(remotes map[string]string) (string, string, *s4wave_space.CrossSpaceRef) {
	// Return empty values when no remotes are configured.
	if len(remotes) == 0 {
		return "", "", nil
	}

	// Sort remote names for deterministic fallback ordering.
	names := make([]string, 0, len(remotes))
	for name := range remotes {
		names = append(names, name)
	}
	slices.Sort(names)

	// Prefer a Spacewave remote, prioritizing origin then space then sorted order.
	for _, preferred := range []string{"origin", "space"} {
		if rawURL, ok := remotes[preferred]; ok {
			if ref, isSpace := ParseSpacewaveGitURL(rawURL); isSpace {
				return preferred, rawURL, ref
			}
		}
	}
	for _, name := range names {
		if ref, isSpace := ParseSpacewaveGitURL(remotes[name]); isSpace {
			return name, remotes[name], ref
		}
	}

	// Fall back to origin or the first remote alphabetically.
	if rawURL, ok := remotes["origin"]; ok {
		return "origin", rawURL, nil
	}
	return names[0], remotes[names[0]], nil
}

// resolveGitDirs returns the gitdir and commondir for repoDir when .git exists.
func resolveGitDirs(repoDir string) (string, string, bool, error) {
	// Stat .git inside repoDir to distinguish directories from gitdir files.
	dotGit := filepath.Join(repoDir, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	if info.IsDir() {
		return dotGit, dotGit, true, nil
	}

	// Parse a gitdir: pointer file used by linked worktrees and submodules.
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return "", "", false, err
	}
	line := strings.TrimSpace(string(data))
	target, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", "", false, nil
	}
	gitDir := strings.TrimSpace(target)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Clean(filepath.Join(repoDir, gitDir))
	}

	// Resolve commondir when present so worktrees see shared repository remotes.
	commonDir := gitDir
	if commonRaw, err := readFileInRoot(gitDir, "commondir"); err == nil {
		commonRel := strings.TrimSpace(string(commonRaw))
		if commonRel != "" {
			if filepath.IsAbs(commonRel) {
				commonDir = filepath.Clean(commonRel)
			} else {
				commonDir = filepath.Clean(filepath.Join(gitDir, commonRel))
			}
		}
	}
	return gitDir, commonDir, true, nil
}

// parseGitConfigRemotesInto reads [remote "<name>"] url entries from git config
// bytes and merges them into out.
func parseGitConfigRemotesInto(data []byte, out map[string]string) {
	var currentRemote string
	for line := range strings.Lines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			name, ok := parseGitSectionHeader(trimmed, "remote")
			if ok {
				currentRemote = name
			} else {
				currentRemote = ""
			}
			continue
		}
		if currentRemote == "" {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), "url") {
			if cleaned := unquoteGitConfigValue(val); cleaned != "" {
				out[currentRemote] = cleaned
			}
		}
	}
}

// parseGitSectionHeader extracts the quoted subsection name from a Git INI
// header like [remote "origin"] or [submodule "foo/bar"].
func parseGitSectionHeader(header, section string) (string, bool) {
	// Strip the enclosing brackets and require the expected section prefix.
	inner := strings.TrimSpace(header[1 : len(header)-1])
	rest, ok := strings.CutPrefix(inner, section)
	if !ok {
		return "", false
	}
	if len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
		return "", false
	}

	// Extract the quoted subsection name.
	rest = strings.TrimSpace(rest)
	if len(rest) < 2 || rest[0] != '"' || rest[len(rest)-1] != '"' {
		return "", false
	}
	return rest[1 : len(rest)-1], true
}

// unquoteGitConfigValue trims surrounding whitespace and optional double quotes
// from a Git configuration value.
func unquoteGitConfigValue(val string) string {
	trimmed := strings.TrimSpace(val)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		return trimmed[1 : len(trimmed)-1]
	}
	return trimmed
}

// readFileInRoot reads a single named file strictly inside rootDir using os.OpenRoot.
func readFileInRoot(rootDir, name string) ([]byte, error) {
	// Open a root-scoped handle to prevent path traversal outside rootDir.
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(name)
}
