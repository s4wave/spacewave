package resource_git

import (
	"strings"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
)

// pathVersion is what a commit holds at a path. The zero value is nothing.
type pathVersion struct {
	hash plumbing.Hash
	mode filemode.FileMode
}

// pathHistory finds the commits that changed one path.
type pathHistory struct {
	repo *git.Repository
	// names are the path's segments. Every commit changes an empty path.
	names []string
	// cuts are the edges where a shallow clone's history ends, as shallowCuts
	// returns them. A commit has no other version there to compare with.
	cuts map[commitEdge]struct{}
	// versions holds what each commit read so far has at the path, since a log
	// reads most commits twice: as a parent, then as itself.
	versions map[plumbing.Hash]pathVersion
}

// commitEdge is the step from a commit to one of its parents.
type commitEdge struct {
	child, parent plumbing.Hash
}

// shallowCuts returns the edges where a shallow clone's history ends: those from
// its shallow commits to parents that repo does not hold. Any other commit that
// lacks a parent is damaged, even when a shallow commit lacks the same one.
func shallowCuts(repo *git.Repository) (map[commitEdge]struct{}, error) {
	// List the shallow commits, of which a whole clone has none.
	shallow, err := repo.Storer.Shallow()
	if err != nil {
		return nil, errors.Wrap(err, "read shallow commits")
	}

	// Collect the edges to parents left out. A pruned commit can stay on the list.
	cuts := make(map[commitEdge]struct{})
	for _, hash := range shallow {
		commit, err := repo.CommitObject(hash)
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			continue
		}
		if err != nil {
			return nil, errors.Wrapf(err, "read shallow commit %s", hash)
		}
		for _, parent := range commit.ParentHashes {
			err := repo.Storer.HasEncodedObject(parent)
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				cuts[commitEdge{child: hash, parent: parent}] = struct{}{}
			} else if err != nil {
				return nil, errors.Wrapf(err, "find parent %s", parent)
			}
		}
	}
	return cuts, nil
}

// newPathHistory follows path, relative to the root of repo, up to cuts.
func newPathHistory(repo *git.Repository, path string, cuts map[commitEdge]struct{}) *pathHistory {
	h := &pathHistory{repo: repo, cuts: cuts, versions: make(map[plumbing.Hash]pathVersion)}
	if path = strings.Trim(path, "/"); path != "" {
		h.names = strings.Split(path, "/")
	}
	return h
}

// changedBy reports whether commit holds something at the path that none of its
// parents holds, as git log decides it. A merge that takes one side's version
// changed nothing, and the commit that made the version is listed instead.
func (h *pathHistory) changedBy(commit *object.Commit) (bool, error) {
	// Without a path, list every commit.
	if len(h.names) == 0 {
		return true, nil
	}

	// Look for the same version in a parent.
	version, err := h.versionIn(commit)
	if err != nil {
		return false, err
	}
	first := true
	for _, hash := range commit.ParentHashes {
		if _, cut := h.cuts[commitEdge{child: commit.Hash, parent: hash}]; cut {
			continue
		}
		first = false
		held, ok := h.versions[hash]
		if !ok {
			parent, err := h.repo.CommitObject(hash)
			if err != nil {
				return false, errors.Wrapf(err, "read parent %s", hash)
			}
			if held, err = h.versionIn(parent); err != nil {
				return false, err
			}
		}
		if held == version {
			return false, nil
		}
	}

	// A first commit, or one where a shallow clone's history starts, changed the
	// path if it has it.
	return !first || version != pathVersion{}, nil
}

// versionIn returns what commit holds at the path.
func (h *pathHistory) versionIn(commit *object.Commit) (pathVersion, error) {
	// Reuse an earlier read.
	if version, ok := h.versions[commit.Hash]; ok {
		return version, nil
	}

	// Walk down one tree per segment, and find nothing below a file.
	version := pathVersion{hash: commit.TreeHash, mode: filemode.Dir}
	for _, name := range h.names {
		if version.mode != filemode.Dir {
			version = pathVersion{}
			break
		}
		tree, err := h.repo.TreeObject(version.hash)
		if err != nil {
			return pathVersion{}, errors.Wrapf(err, "read tree %s", version.hash)
		}
		entry, err := tree.FindEntry(name)
		if errors.Is(err, object.ErrEntryNotFound) {
			version = pathVersion{}
			break
		}
		if err != nil {
			return pathVersion{}, err
		}
		version = pathVersion{hash: entry.Hash, mode: entry.Mode}
	}
	h.versions[commit.Hash] = version
	return version, nil
}
