package git_world

import (
	"slices"
	"strings"
	"unicode"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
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
// before go-git writes any file, so every OS refuses the same unsafe names. A
// target that does not resolve fails here with go-git's own error, so no
// checkout runs on a tree that was not checked.
func validateCheckoutTree(repo *git.Repository, opts *git.CheckoutOptions) error {
	// Load the tree of the commit that go-git will check out.
	commitHash, err := resolveCheckoutCommitHash(repo, opts)
	if err != nil {
		return err
	}
	commit, err := repo.CommitObject(commitHash)
	if err != nil {
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}

	// Check every entry below it.
	return walkValidateTree(repo, tree, "")
}

// resolveCheckoutCommitHash returns the commit that go-git's Worktree.Checkout
// selects for opts. It follows the same steps: no branch and no hash mean
// master, a new branch without a hash starts at HEAD, and an annotated tag
// leads to the commit it names.
func resolveCheckoutCommitHash(repo *git.Repository, opts *git.CheckoutOptions) (plumbing.Hash, error) {
	// Apply go-git's option rules to a copy, which names master by default.
	resolved := *opts
	if err := resolved.Validate(); err != nil {
		return plumbing.ZeroHash, err
	}

	// Resolve the reference when the options give no hash.
	target := resolved.Hash
	if target.IsZero() {
		name := resolved.Branch
		if resolved.Create {
			name = plumbing.HEAD
		}
		ref, err := repo.Reference(name, true)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		target = ref.Hash()
	}

	// Follow one annotated tag to its commit, and refuse any other object.
	obj, err := repo.Object(plumbing.AnyObject, target)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	switch obj := obj.(type) {
	case *object.Commit:
		return obj.Hash, nil
	case *object.Tag:
		if obj.TargetType != plumbing.CommitObject {
			return plumbing.ZeroHash, errors.Wrapf(object.ErrUnsupportedObject, "tag target %q", obj.TargetType)
		}
		return obj.Target, nil
	default:
		return plumbing.ZeroHash, errors.Wrapf(object.ErrUnsupportedObject, "%q", obj.Type())
	}
}

// walkValidateTree refuses the first unsafe entry of tree, whose path is
// prefix, or of a tree below it.
func walkValidateTree(repo *git.Repository, tree *object.Tree, prefix string) error {
	for _, entry := range tree.Entries {
		// Refuse a path that some OS would not check out as it is spelled.
		entryPath := entry.Name
		if prefix != "" {
			entryPath = prefix + "/" + entry.Name
		}
		reason := unsafeCheckoutPathReason(entryPath)
		if reason == "" && entry.Mode == filemode.Symlink {
			reason = unsafeSymlinkPathReason(entryPath)
		}
		if reason != "" {
			return world.NewOpRefusedError(errors.Wrapf(ErrUnsafeCheckoutPath, "%q: %s", entryPath, reason))
		}
		if entry.Mode.IsFile() {
			continue
		}

		// Descend into a directory. A submodule's commit is not in this
		// repository.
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

// unsafeSymlinkPathReason returns a non-empty reason if a symbolic link at p
// has a component that some OS takes for .gitmodules. Git refuses such a link,
// but checks the HFS spellings only on macOS.
func unsafeSymlinkPathReason(p string) string {
	for part := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(part, ".gitmodules") || isHFSDot(part, "gitmodules") || isNTFSDotGitmodules(part) {
			return "symlink named .gitmodules"
		}
	}
	return ""
}

// unsafeCheckoutPathReason returns a non-empty reason if p is unsafe or
// platform-dependent for deterministic Git checkout across all OSes.
func unsafeCheckoutPathReason(p string) string {
	// Reject empty paths, backslashes, control bytes, and leading drive prefixes.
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

	// Reject unsafe or OS-reserved path components.
	parts := strings.SplitSeq(p, "/")
	for part := range parts {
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

// isHFSDotGit reports whether HFS+ takes part for .git.
func isHFSDotGit(part string) bool { return isHFSDot(part, "git") }

// isHFSDot reports whether HFS+ takes part for a dot followed by needle, which
// is lowercase ASCII, because it ignores case and some code points.
func isHFSDot(part, needle string) bool {
	// Drop the code points that HFS+ ignores and expect the dot.
	runes := slices.DeleteFunc([]rune(part), func(r rune) bool {
		_, ignored := hfsIgnoredCodepoints[r]
		return ignored
	})
	if len(runes) != len(needle)+1 || runes[0] != '.' {
		return false
	}

	// Match the rest without ASCII case.
	for i, r := range runes[1:] {
		if r > 127 || unicode.ToLower(r) != rune(needle[i]) {
			return false
		}
	}
	return true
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

// isNTFSDotGitmodules reports whether NTFS takes part for .gitmodules: the name
// itself, or one of its 8.3 short names, before any spaces, periods and
// alternate data stream. It matches Git's is_ntfs_dotgitmodules.
func isNTFSDotGitmodules(part string) bool {
	// Match the full name, then the usual short names gitmod~1 to gitmod~4.
	const name, short, hashed = ".gitmodules", "gitmod~", "gi7eba"
	if len(part) >= len(name) && strings.EqualFold(part[:len(name)], name) && isNTFSIgnoredSuffix(part[len(name):]) {
		return true
	}
	if len(part) < 8 || !isNTFSIgnoredSuffix(part[8:]) {
		return false
	}
	if strings.EqualFold(part[:len(short)], short) && part[7] >= '1' && part[7] <= '4' {
		return true
	}

	// Match a short name made of a prefix of the hashed name, a tilde and a
	// number that does not start with zero.
	prefix, number, found := strings.Cut(part[:8], "~")
	if !found || len(prefix) > len(hashed) || number == "" || number[0] == '0' {
		return false
	}
	for i := range len(prefix) {
		if asciiLower(prefix[i]) != hashed[i] {
			return false
		}
	}
	return strings.Trim(number, "0123456789") == ""
}

// isNTFSIgnoredSuffix reports whether NTFS drops suffix from the end of a name:
// spaces and periods, up to an alternate data stream.
func isNTFSIgnoredSuffix(suffix string) bool {
	rest := strings.TrimLeft(suffix, " .")
	return rest == "" || rest[0] == ':'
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
