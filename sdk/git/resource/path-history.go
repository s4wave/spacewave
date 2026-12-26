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
	// versions holds what each commit read so far has at the path, since a log
	// reads most commits twice: as a parent, then as itself.
	versions map[plumbing.Hash]pathVersion
}

// newPathHistory follows path, relative to the root of repo.
func newPathHistory(repo *git.Repository, path string) *pathHistory {
	h := &pathHistory{repo: repo, versions: make(map[plumbing.Hash]pathVersion)}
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

	// A first commit changed the path if it has it.
	version, err := h.versionIn(commit)
	if err != nil {
		return false, err
	}
	if len(commit.ParentHashes) == 0 {
		return version != pathVersion{}, nil
	}

	// Look for the same version in a parent.
	for _, hash := range commit.ParentHashes {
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
	return true, nil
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
