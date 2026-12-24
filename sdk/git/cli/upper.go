//go:build !js

package git_cli

import (
	"context"
	"slices"
	"strings"

	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/gitignore"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

const (
	// upperVar names the upper directory of the overlay that is mounted at the
	// top of the checkout, or is "auto" to read it from the mount table.
	//
	// Whoever mounts the overlay sets it to state that the layers below hold
	// exactly the files of the commit in lowerVar. Every other file is then in
	// the upper directory, so status reads only that.
	upperVar = "SPACEWAVE_GIT_UPPERDIR"
	// lowerVar is the commit the layers below hold. Without it they must hold
	// the files of the index as it was when the overlay was mounted, and only
	// commands in this checkout may change the index.
	lowerVar = "SPACEWAVE_GIT_LOWER"
)

// upperEntry is one name in the upper directory of an overlay.
type upperEntry struct {
	// name is the file name.
	name string
	// kind is what the overlay shows there.
	kind upperKind
	// file is whether Git can track an entry that is no directory.
	file bool
}

// upperKind is what an entry of the upper directory does to the layers below.
type upperKind int

const (
	// upperFile replaces whatever the layers below hold.
	upperFile upperKind = iota
	// upperWhiteout hides what the layers below hold.
	upperWhiteout
	// upperMerged is a directory shown together with the one below.
	upperMerged
	// upperOpaque is a directory that hides the one below.
	upperOpaque
	// upperRedirect is a directory shown together with another one below.
	upperRedirect
)

// upperLayer lists the upper directory of the overlay at the top of the
// checkout.
type upperLayer interface {
	// list returns the entries of a directory, empty for the top.
	list(dir string) ([]upperEntry, error)
	// close releases the layer.
	close()
}

// upperScan collects what the upper directory changes.
type upperScan struct {
	// files are the files that can be untracked.
	files []string
	// paths are the paths whose index entries, at the path and beneath it, can
	// differ from the files.
	paths []string
}

// scanUpper finds the changed files through the upper directory of an overlay.
// It returns the tracked files to compare and never lists a directory that the
// overlay leaves alone.
func (s *scanner) scanUpper(ctx context.Context, upper upperLayer) ([]*s4wave_git.IndexEntry, error) {
	// Collect the changed paths.
	defer upper.close()
	scope, err := s.rootScope()
	if err != nil {
		return nil, err
	}
	scan := &upperScan{}
	if err := s.walkUpper(ctx, upper, scan, "", scope); err != nil {
		return nil, err
	}

	// The files below match one commit, so an entry that differs from that
	// commit can differ from its file too.
	if lower := s.c.vars[lowerVar]; lower != "" {
		changes, err := s.c.co.stagedChanges(ctx, lower)
		if err != nil {
			return nil, err
		}
		for _, change := range changes {
			scan.paths = append(scan.paths, change.GetPath())
			if change.GetNewHash() != "" {
				continue
			}
			ignored, err := s.isIgnored(scope, change.GetPath())
			if err != nil {
				return nil, err
			}
			if !ignored {
				scan.files = append(scan.files, change.GetPath())
			}
		}
	}

	// Look up the index entries at those paths.
	paths := slices.Concat(scan.files, scan.paths)
	slices.Sort(paths)
	entries, err := s.changedEntries(ctx, slices.Compact(paths))
	if err != nil {
		return nil, err
	}
	s.setTracked(entries)
	if s.untracked == untrackedNone {
		return entries, nil
	}
	return entries, s.collectUntracked(ctx, scan.files)
}

// isIgnored reports whether a file is ignored, starting at the patterns of the
// top directory.
func (s *scanner) isIgnored(scope *gitignore.Scope, name string) (bool, error) {
	// Ignored files are reported like the others on request.
	if s.ignored {
		return false, nil
	}
	for dir := range parents(name) {
		var err error
		scope, err = s.descend(scope, dir)
		if err != nil {
			return false, err
		}
	}
	return scope.Match(strings.Split(name, "/"), false), nil
}

// changedEntries returns the index entries at the paths and beneath them.
func (s *scanner) changedEntries(ctx context.Context, paths []string) ([]*s4wave_git.IndexEntry, error) {
	// Split a long list over several calls. An entry beneath one path can also
	// be another path, so drop the duplicates.
	var entries []*s4wave_git.IndexEntry
	for batch := range slices.Chunk(paths, maxPathsPerCall) {
		page, _, err := s.c.co.indexEntries(ctx, &s4wave_git.ListIndexEntriesRequest{Paths: batch})
		if err != nil {
			return nil, err
		}
		entries = append(entries, page...)
	}
	slices.SortStableFunc(entries, func(a, b *s4wave_git.IndexEntry) int {
		if c := strings.Compare(a.GetPath(), b.GetPath()); c != 0 {
			return c
		}
		return int(a.GetStage()) - int(b.GetStage())
	})
	return slices.CompactFunc(entries, func(a, b *s4wave_git.IndexEntry) bool {
		return a.GetPath() == b.GetPath() && a.GetStage() == b.GetStage()
	}), nil
}

// maxPathsPerCall bounds the paths one call sends.
const maxPathsPerCall = 16384

// walkUpper collects the changes beneath a directory that the overlay merges.
func (s *scanner) walkUpper(ctx context.Context, upper upperLayer, scan *upperScan, dir string, scope *gitignore.Scope) error {
	// List only the upper directory.
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := upper.list(dir)
	if err != nil {
		return err
	}

	// Look at each name.
	for _, ent := range entries {
		// Skip what the pathspec does not select.
		name := join(dir, ent.name)
		isDir := ent.kind != upperFile && ent.kind != upperWhiteout
		if ent.name == ".git" || !s.paths.entersDir(name) {
			continue
		}

		// A file can be new, and replaces what was there.
		if !isDir {
			scan.paths = append(scan.paths, name)
			if ent.file && (s.ignored || !scope.Match(strings.Split(name, "/"), false)) {
				scan.files = append(scan.files, name)
			}
			continue
		}

		// The tracked files of an ignored directory can still change.
		child, err := s.descend(scope, name)
		if err != nil {
			return err
		}
		if child.Excluded() && !s.ignored {
			scan.paths = append(scan.paths, name)
			continue
		}

		// A directory that hides the one below deletes its files.
		if ent.kind != upperMerged {
			scan.paths = append(scan.paths, name)
		}
		if ent.kind == upperRedirect {
			err = s.walkMerged(ctx, scan, name, child)
		} else {
			err = s.walkUpper(ctx, upper, scan, name, child)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// walkMerged collects every file beneath a directory that the overlay moved.
func (s *scanner) walkMerged(ctx context.Context, scan *upperScan, dir string, scope *gitignore.Scope) error {
	// List the directory as the overlay shows it.
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := s.readDir(dir)
	if err != nil {
		return err
	}

	// Collect the files that are not ignored.
	for _, ent := range entries {
		name := join(dir, ent.Name())
		if !ent.IsDir() {
			if isFile(ent.Type()) && (s.ignored || !scope.Match(strings.Split(name, "/"), false)) {
				scan.files = append(scan.files, name)
			}
			continue
		}
		child, err := s.descend(scope, name)
		if err != nil {
			return err
		}
		if ent.Name() == ".git" || child.Excluded() && !s.ignored {
			continue
		}
		if err := s.walkMerged(ctx, scan, name, child); err != nil {
			return err
		}
	}
	return nil
}

// collectUntracked reports the files that are not in the index.
func (s *scanner) collectUntracked(ctx context.Context, files []string) error {
	// Find the untracked files that still exist, and their directories.
	var untracked []string
	dirs := make(map[string]struct{})
	for _, name := range files {
		// Skip the files that are tracked, gone or not selected.
		if s.isTracked(name) || !s.paths.matches(name) {
			continue
		}
		info, err := s.root.Lstat(name)
		if err != nil || !isFile(info.Mode().Type()) {
			continue
		}

		// Remember the directories it is in.
		untracked = append(untracked, name)
		for dir := range parents(name) {
			dirs[dir] = struct{}{}
		}
	}
	if len(untracked) == 0 {
		return nil
	}

	// Ask which of the directories hold a tracked file.
	holdsTracked := make(map[string]bool, len(dirs))
	probes := make([]string, 0, len(dirs))
	for dir := range dirs {
		probes = append(probes, dir)
	}
	slices.Sort(probes)
	for batch := range slices.Chunk(probes, maxPathsPerCall) {
		_, tracked, err := s.c.co.indexEntries(ctx, &s4wave_git.ListIndexEntriesRequest{ProbeDirs: batch})
		if err != nil {
			return err
		}
		for _, dir := range tracked {
			holdsTracked[dir] = true
		}
	}

	// Learn which directories are submodules. Their entries are above the
	// changed paths, so they were not looked up yet.
	repositories := slices.DeleteFunc(probes, func(dir string) bool { return !s.isRepository(dir) })
	entries, err := s.changedEntries(ctx, repositories)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		if filemode.FileMode(ent.GetMode()) == filemode.Submodule {
			s.submodules[ent.GetPath()] = struct{}{}
		}
	}

	// Report the outermost directory without tracked files, or the file.
	for _, name := range untracked {
		s.addUntracked(name, holdsTracked)
	}
	return nil
}

// addUntracked reports an untracked file, or the directory that stands for it.
func (s *scanner) addUntracked(name string, holdsTracked map[string]bool) {
	for dir := range parents(name) {
		// The files of a submodule are its own.
		if s.isSubmodule(dir) {
			return
		}
		if holdsTracked[dir] {
			continue
		}
		collapse := s.untracked == untrackedNormal && !s.paths.insideDir(dir)
		if collapse || s.isRepository(dir) {
			s.addUntrackedDir(dir)
			return
		}
	}
	s.found = append(s.found, name)
}
