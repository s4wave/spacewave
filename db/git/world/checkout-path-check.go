package git_world

import (
	"strings"
	"unicode"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// ErrUnsafeCheckoutPath is returned when a commit tree contains a path that
// differs in validity or interpretation across operating systems.
var ErrUnsafeCheckoutPath = errors.New("unsafe checkout path")

// hfsIgnoredCodepoints are the Unicode code points HFS+ ignores during path
// normalization (matching Git's utf8.c next_hfs_char).
var hfsIgnoredCodepoints = map[rune]struct{}{
	0x200c: {}, // ZERO WIDTH NON-JOINER
	0x200d: {}, // ZERO WIDTH JOINER
	0x200e: {}, // LEFT-TO-RIGHT MARK
	0x200f: {}, // RIGHT-TO-LEFT MARK
	0x202a: {}, // LEFT-TO-RIGHT EMBEDDING
	0x202b: {}, // RIGHT-TO-LEFT EMBEDDING
	0x202c: {}, // POP DIRECTIONAL FORMATTING
	0x202d: {}, // LEFT-TO-RIGHT OVERRIDE
	0x202e: {}, // RIGHT-TO-LEFT OVERRIDE
	0x206a: {}, // INHIBIT SYMMETRIC SWAPPING
	0x206b: {}, // ACTIVATE SYMMETRIC SWAPPING
	0x206c: {}, // INHIBIT ARABIC FORM SHAPING
	0x206d: {}, // ACTIVATE ARABIC FORM SHAPING
	0x206e: {}, // NATIONAL DIGIT SHAPES
	0x206f: {}, // NOMINAL DIGIT SHAPES
	0xfeff: {}, // ZERO WIDTH NO-BREAK SPACE
}

// windowsReservedNames are the Windows reserved device names that fail
// checkout on Windows.
var windowsReservedNames = []string{
	"CON", "PRN", "AUX", "NUL",
	"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
	"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
	"CONIN$", "CONOUT$",
}

// validateCheckoutTree checks every entry in the tree that opts will check out
// before go-git writes any file, so every OS refuses the same unsafe names.
func validateCheckoutTree(repo *git.Repository, opts *git.CheckoutOptions) error {
	commitHash, ok, err := resolveCheckoutCommitHash(repo, opts)
	if err != nil || !ok {
		return err
	}
	commit, err := repo.CommitObject(commitHash)
	if err != nil {
		// Let go-git report missing commits with its usual error.
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			return nil
		}
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}
	return walkValidateTree(repo, tree, "")
}

func resolveCheckoutCommitHash(repo *git.Repository, opts *git.CheckoutOptions) (plumbing.Hash, bool, error) {
	if opts != nil && !opts.Hash.IsZero() {
		return opts.Hash, true, nil
	}
	if opts != nil && opts.Branch != "" {
		ref, err := repo.Reference(opts.Branch, true)
		if err == nil {
			return ref.Hash(), true, nil
		}
		if !errors.Is(err, plumbing.ErrReferenceNotFound) {
			return plumbing.ZeroHash, false, err
		}
		// When creating a new branch without a hash, go-git checks out HEAD.
		if !opts.Create {
			return plumbing.ZeroHash, false, nil
		}
	}
	head, err := repo.Head()
	if err != nil {
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			return plumbing.ZeroHash, false, nil
		}
		return plumbing.ZeroHash, false, err
	}
	return head.Hash(), true, nil
}

func walkValidateTree(repo *git.Repository, tree *object.Tree, prefix string) error {
	for _, entry := range tree.Entries {
		entryPath := entry.Name
		if prefix != "" {
			entryPath = prefix + "/" + entry.Name
		}
		if reason := unsafeCheckoutPathReason(entryPath); reason != "" {
			return world.NewOpRefusedError(errors.Wrapf(ErrUnsafeCheckoutPath, "%q: %s", entryPath, reason))
		}
		if entry.Mode.IsFile() {
			continue
		}
		sub, err := repo.TreeObject(entry.Hash)
		if err != nil {
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				continue
			}
			return err
		}
		if err := walkValidateTree(repo, sub, entryPath); err != nil {
			return err
		}
	}
	return nil
}

// unsafeCheckoutPathReason returns a non-empty reason if p is unsafe or
// platform-dependent for deterministic Git checkout across all OSes.
func unsafeCheckoutPathReason(p string) string {
	if p == "" {
		return "empty path"
	}
	if strings.ContainsRune(p, '\\') {
		return "contains backslash"
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return "contains control character"
		}
	}
	if hasWindowsDrivePrefix(p) {
		return "contains windows drive prefix"
	}

	parts := strings.Split(p, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "invalid path component"
		}
		if hasWindowsDrivePrefix(part) {
			return "contains windows drive prefix"
		}
		if isDotGitName(part) || isHFSDotGit(part) || isNTFSDotGit(part) {
			return "disguised .git component"
		}
		if isWindowsReservedName(part) {
			return "windows reserved device name"
		}
	}
	return ""
}

func hasWindowsDrivePrefix(s string) bool {
	if len(s) < 2 || s[1] != ':' {
		return false
	}
	c := s[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func asciiLower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func isDotGitName(part string) bool {
	return strings.EqualFold(part, ".git") || strings.EqualFold(part, "git~1")
}

func isHFSDotGit(part string) bool {
	runes := []rune(part)
	i := 0
	skipIgnored := func() {
		for i < len(runes) {
			if _, ok := hfsIgnoredCodepoints[runes[i]]; !ok {
				break
			}
			i++
		}
	}

	skipIgnored()
	if i >= len(runes) || runes[i] != '.' {
		return false
	}
	i++

	for _, expected := range "git" {
		skipIgnored()
		if i >= len(runes) || runes[i] > 127 || unicode.ToLower(runes[i]) != expected {
			return false
		}
		i++
	}

	skipIgnored()
	return i == len(runes)
}

func isNTFSDotGit(part string) bool {
	var i int
	switch {
	case len(part) >= 4 && part[0] == '.' &&
		asciiLower(part[1]) == 'g' &&
		asciiLower(part[2]) == 'i' &&
		asciiLower(part[3]) == 't':
		i = 4
	case len(part) >= 5 &&
		asciiLower(part[0]) == 'g' &&
		asciiLower(part[1]) == 'i' &&
		asciiLower(part[2]) == 't' &&
		part[3] == '~' && part[4] == '1':
		i = 5
	default:
		return false
	}
	for ; i < len(part); i++ {
		c := part[i]
		if c == ':' {
			return true
		}
		if c != '.' && c != ' ' {
			return false
		}
	}
	return true
}

func isWindowsReservedName(part string) bool {
	for _, name := range windowsReservedNames {
		if len(part) < len(name) || !strings.EqualFold(part[:len(name)], name) {
			continue
		}
		if len(part) == len(name) {
			return true
		}
		switch part[len(name)] {
		case ' ', '.', ':':
			return true
		}
	}
	return false
}
