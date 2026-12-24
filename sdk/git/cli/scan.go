//go:build !js

package git_cli

import (
	"context"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/gitignore"
	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	"golang.org/x/sync/errgroup"
)

// untrackedMode is how a scan reports untracked files.
type untrackedMode int

const (
	// untrackedNone reports no untracked files.
	untrackedNone untrackedMode = iota
	// untrackedNormal reports a directory without tracked files as one name.
	untrackedNormal
	// untrackedAll reports every untracked file.
	untrackedAll
)

// scanOptions select what a scan compares.
type scanOptions struct {
	// paths selects the files to compare.
	paths pathspec
	// untracked is how untracked files are reported.
	untracked untrackedMode
	// ignored reports ignored files as untracked ones.
	ignored bool
}

// workChange is a tracked file that differs from the index.
type workChange struct {
	// staged is the index entry of the file.
	staged *s4wave_git.IndexEntry
	// file is the file in the checkout, or nil when it is deleted.
	file *workFile
}

// scanResult is how the files of the checkout differ from the index.
type scanResult struct {
	// changes are the tracked files that differ, by path.
	changes []workChange
	// untracked are the files that are not tracked, by path. A directory ends
	// with a slash.
	untracked []string
	// unmerged are the paths with an unresolved conflict.
	unmerged []string
}

// scanner compares the files of a checkout with its index.
//
// A scan always compares content, because the index of a worktree describes no
// file on this host. It reads every tracked file, unless an overlay names the
// files that can differ.
type scanner struct {
	scanOptions
	// c is the command that scans.
	c *command
	// root is the top directory of the checkout.
	root *os.Root
	// fs reads the ignore files.
	fs billy.Filesystem
	// fileMode is whether the checkout keeps the executable bit.
	fileMode bool

	// mtx guards realDirs.
	mtx sync.Mutex
	// realDirs caches whether a directory exists and is no symlink.
	realDirs map[string]bool

	// tracked are the paths of the known index entries, sorted.
	tracked []string
	// submodules are the paths of the index entries that are submodules.
	submodules map[string]struct{}
	// found collects the untracked files.
	found []string
}

// scan compares the files that opts selects with the index.
func (c *command) scan(ctx context.Context, opts scanOptions) (*scanResult, error) {
	// Open the checkout.
	root, err := os.OpenRoot(c.co.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s := &scanner{
		scanOptions: opts,
		c:           c,
		root:        root,
		fs:          osfs.New(c.co.root),
		fileMode:    c.config.getBool("core.fileMode", true),
		realDirs:    make(map[string]bool),
	}

	// Scan only the changed files when an overlay names them.
	upper, err := c.findUpper()
	if err != nil {
		return nil, err
	}
	var entries []*s4wave_git.IndexEntry
	if upper != nil {
		entries, err = s.scanUpper(ctx, upper)
	} else {
		entries, err = s.scanAll(ctx)
	}
	if err != nil {
		return nil, err
	}

	// Compare the tracked files.
	result := &scanResult{}
	entries = slices.DeleteFunc(entries, func(ent *s4wave_git.IndexEntry) bool {
		if !opts.paths.matches(ent.GetPath()) {
			return true
		}
		if ent.GetStage() != 0 {
			result.unmerged = append(result.unmerged, ent.GetPath())
			return true
		}
		return filemode.FileMode(ent.GetMode()) == filemode.Submodule
	})
	result.unmerged = slices.Compact(result.unmerged)
	result.changes, err = s.compare(ctx, entries)
	if err != nil {
		return nil, err
	}
	slices.Sort(s.found)
	result.untracked = slices.Compact(s.found)
	return result, nil
}

// compare returns the entries whose files differ, in the same order. It reads
// each file once, several at a time.
func (s *scanner) compare(ctx context.Context, entries []*s4wave_git.IndexEntry) ([]workChange, error) {
	// Read the files.
	files := make([]*workFile, len(entries))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(runtime.GOMAXPROCS(0))
	for i, ent := range entries {
		group.Go(func() error {
			// Leave the slot empty for a deleted file.
			if err := ctx.Err(); err != nil {
				return err
			}
			file, err := s.readFile(ent.GetPath())
			if err != nil {
				return err
			}
			if file != nil && !s.fileMode && isRegular(file.mode) && isRegular(ent.GetMode()) {
				file.mode = ent.GetMode()
			}
			files[i] = file
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}

	// Keep those that differ.
	var changes []workChange
	for i, ent := range entries {
		if file := files[i]; file == nil || file.mode != ent.GetMode() || file.hash != ent.GetHash() {
			changes = append(changes, workChange{staged: ent, file: files[i]})
		}
	}
	return changes, nil
}

// isRegular reports whether a Git file mode is that of a regular file.
func isRegular(mode uint32) bool {
	fm := filemode.FileMode(mode)
	return fm == filemode.Regular || fm == filemode.Executable
}

// readFile returns the file at a path, or nil when there is none. A path
// beneath a symlink names no file of the checkout.
func (s *scanner) readFile(name string) (*workFile, error) {
	for dir := range parents(name) {
		if !s.isRealDir(dir) {
			return nil, nil
		}
	}
	return readWorkFile(s.root, name)
}

// isRealDir reports whether a directory exists and is no symlink.
func (s *scanner) isRealDir(dir string) bool {
	// Look it up once.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	real, ok := s.realDirs[dir]
	if !ok {
		info, err := s.root.Lstat(dir)
		real = err == nil && info.IsDir()
		s.realDirs[dir] = real
	}
	return real
}

// scanAll finds the untracked files in the whole checkout and returns the
// tracked files to compare.
func (s *scanner) scanAll(ctx context.Context) ([]*s4wave_git.IndexEntry, error) {
	// List the index. Telling untracked files needs all of it.
	req := &s4wave_git.ListIndexEntriesRequest{}
	if s.untracked == untrackedNone {
		req.Paths = s.paths.literals()
	}
	entries, _, err := s.c.co.indexEntries(ctx, req)
	if err != nil || s.untracked == untrackedNone {
		return entries, err
	}

	// Walk the files.
	s.setTracked(entries)
	scope, err := s.rootScope()
	if err != nil {
		return nil, err
	}
	return entries, s.walk(ctx, "", scope)
}

// setTracked records the paths of the index entries.
func (s *scanner) setTracked(entries []*s4wave_git.IndexEntry) {
	s.tracked = make([]string, len(entries))
	s.submodules = make(map[string]struct{})
	for i, ent := range entries {
		s.tracked[i] = ent.GetPath()
		if filemode.FileMode(ent.GetMode()) == filemode.Submodule {
			s.submodules[ent.GetPath()] = struct{}{}
		}
	}
	slices.Sort(s.tracked)
}

// isTracked reports whether a file is in the index.
func (s *scanner) isTracked(name string) bool {
	_, ok := slices.BinarySearch(s.tracked, name)
	return ok
}

// isSubmodule reports whether a directory is a submodule in the index.
func (s *scanner) isSubmodule(dir string) bool {
	_, ok := s.submodules[dir]
	return ok
}

// addUntrackedDir reports a directory without tracked files as one name. Git
// leaves out a directory in place of a tracked file, which shows as deleted.
func (s *scanner) addUntrackedDir(dir string) {
	if !s.isTracked(dir) {
		s.found = append(s.found, dir+"/")
	}
}

// holdsTracked reports whether the index holds a file beneath a directory.
func (s *scanner) holdsTracked(dir string) bool {
	i, _ := slices.BinarySearch(s.tracked, dir+"/")
	return i < len(s.tracked) && strings.HasPrefix(s.tracked[i], dir+"/")
}

// rootScope returns the ignore patterns of the top directory.
func (s *scanner) rootScope() (*gitignore.Scope, error) {
	own, err := gitignore.RootPatterns(s.fs)
	if err != nil {
		return nil, errors.Wrap(err, "read ignore patterns")
	}
	return gitignore.NewScope(append(s.c.userIgnorePatterns(), own...)), nil
}

// userIgnorePatterns returns the ignore patterns of the user.
func (c *command) userIgnorePatterns() []gitignore.Pattern {
	// Find the file.
	name := c.config.get("core.excludesFile")
	if rest, ok := strings.CutPrefix(name, "~/"); ok {
		name = path.Join(c.vars["HOME"], rest)
	}
	if name == "" {
		dir := c.userConfigDir()
		if dir == "" {
			return nil
		}
		name = path.Join(dir, "git", "ignore")
	}
	content, err := os.ReadFile(name) //nolint:gosec // Git reads the ignore file the user names.
	if err != nil {
		return nil
	}

	// Parse each line that is not a comment.
	var patterns []gitignore.Pattern
	for line := range strings.Lines(string(content)) {
		line = strings.TrimRight(line, "\r\n")
		if line != "" && line[0] != '#' {
			patterns = append(patterns, gitignore.ParsePattern(line, nil))
		}
	}
	return patterns
}

// descend returns the ignore patterns of a subdirectory.
func (s *scanner) descend(scope *gitignore.Scope, dir string) (*gitignore.Scope, error) {
	parts := strings.Split(dir, "/")
	return scope.Descend(parts, func() ([]gitignore.Pattern, error) {
		return gitignore.DirPatterns(s.fs, parts)
	})
}

// walk collects the untracked files beneath a directory.
func (s *scanner) walk(ctx context.Context, dir string, scope *gitignore.Scope) error {
	// List the directory. One that is gone holds nothing.
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := s.readDir(dir)
	if err != nil {
		return err
	}

	// Look at each name.
	for _, ent := range entries {
		// Skip what the pathspec does not select.
		name := join(dir, ent.Name())
		if ent.Name() == ".git" || ent.IsDir() && !s.paths.entersDir(name) || !ent.IsDir() && !s.paths.matches(name) {
			continue
		}

		// Collect a file that is neither tracked nor ignored.
		if !ent.IsDir() {
			if isFile(ent.Type()) && !s.isTracked(name) && (s.ignored || !scope.Match(strings.Split(name, "/"), false)) {
				s.found = append(s.found, name)
			}
			continue
		}

		// Skip a submodule and an ignored directory.
		if s.isSubmodule(name) {
			continue
		}
		child, err := s.descend(scope, name)
		if err != nil {
			return err
		}
		if child.Excluded() && !s.ignored {
			continue
		}

		// Report another repository, or a directory without tracked files, as
		// one name.
		if !s.holdsTracked(name) {
			if s.isRepository(name) {
				s.addUntrackedDir(name)
				continue
			}
			if s.untracked == untrackedNormal && !s.paths.insideDir(name) {
				found, err := s.holdsFile(ctx, name, child)
				if err != nil {
					return err
				}
				if found {
					s.addUntrackedDir(name)
				}
				continue
			}
		}
		if err := s.walk(ctx, name, child); err != nil {
			return err
		}
	}
	return nil
}

// holdsFile reports whether a directory without tracked files holds a file that
// is not ignored. It stops at the first one.
func (s *scanner) holdsFile(ctx context.Context, dir string, scope *gitignore.Scope) (bool, error) {
	// List the directory.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	entries, err := s.readDir(dir)
	if err != nil {
		return false, err
	}

	// Look for a file here before entering the subdirectories.
	for _, ent := range entries {
		if isFile(ent.Type()) && (s.ignored || !scope.Match(strings.Split(join(dir, ent.Name()), "/"), false)) {
			return true, nil
		}
	}
	for _, ent := range entries {
		// Skip an ignored directory.
		if !ent.IsDir() || ent.Name() == ".git" {
			continue
		}
		name := join(dir, ent.Name())
		child, err := s.descend(scope, name)
		if err != nil {
			return false, err
		}
		if child.Excluded() && !s.ignored {
			continue
		}

		// A nested repository counts as content.
		if s.isRepository(name) {
			return true, nil
		}
		if found, err := s.holdsFile(ctx, name, child); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// readDir lists a directory, which is empty when it no longer exists.
func (s *scanner) readDir(dir string) ([]os.DirEntry, error) {
	// Open the directory itself.
	if dir == "" {
		dir = "."
	}
	f, err := s.root.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Read it in name order.
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, nil
}

// isRepository reports whether a directory is the top of a repository.
func (s *scanner) isRepository(dir string) bool {
	_, err := s.root.Lstat(join(dir, ".git"))
	return err == nil
}

// isFile reports whether Git can track a file of this type.
func isFile(mode os.FileMode) bool {
	return mode.IsRegular() || mode&os.ModeSymlink != 0
}
