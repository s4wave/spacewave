package resource_git

import (
	"strings"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
)

// SnapshotRepo reads the initial state of the repo into a RepoSnapshot.
func SnapshotRepo(repo *git.Repository, snap *RepoSnapshot) error {
	// Resolve repository HEAD or mark the snapshot as empty. Its worktrees may
	// still have commits on other branches.
	headRef, err := repo.Head()
	switch {
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		snap.IsEmpty = true
	case err != nil:
		return errors.Wrap(err, "head")
	default:
		if err := snapshotHead(repo, headRef, snap); err != nil {
			return err
		}
	}

	// Collect repository branch and tag references for the snapshot. A clone
	// holds one local branch and its remote's others only as remote refs.
	var remotes []RefSnapshot
	refs, err := repo.References()
	if err != nil {
		return errors.Wrap(err, "references")
	}
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		// Classify each named reference as a branch or tag.
		name := ref.Name()
		if name == plumbing.HEAD {
			return nil
		}
		hash := ref.Hash()
		info := RefSnapshot{
			Name:       name.Short(),
			CommitHash: hash.String(),
			IsHead:     headRef != nil && hash == headRef.Hash() && name == headRef.Name(),
		}
		switch {
		case name.IsBranch():
			snap.Branches = append(snap.Branches, info)
		case name.IsTag():
			snap.Tags = append(snap.Tags, info)
		case name.IsRemote() && ref.Type() == plumbing.HashReference:
			remotes = append(remotes, info)
		}
		return nil
	})
	if err != nil {
		return errors.Wrap(err, "iterate references")
	}

	// Append each remote branch unless a local branch of the same name is at
	// the same commit.
	local := make(map[string]string, len(snap.Branches))
	for _, branch := range snap.Branches {
		local[branch.Name] = branch.CommitHash
	}
	for _, remote := range remotes {
		_, branch, _ := strings.Cut(remote.Name, "/")
		if local[branch] != remote.CommitHash {
			snap.Branches = append(snap.Branches, remote)
		}
	}

	return nil
}

// snapshotHead reads the commit HEAD is at into snap.
func snapshotHead(repo *git.Repository, headRef *plumbing.Reference, snap *RepoSnapshot) error {
	// Record the checked-out reference and commit hash.
	snap.HeadRef = headRef.Name().Short()
	snap.HeadCommitHash = headRef.Hash().String()

	// Read the HEAD commit for the repository overview.
	commit, err := repo.CommitObject(headRef.Hash())
	if err != nil {
		return errors.Wrap(err, "head commit")
	}

	// Capture the HEAD commit message and author in the snapshot.
	snap.LastCommit = &CommitSnapshot{
		Hash:            commit.Hash.String(),
		Message:         commit.Message,
		AuthorName:      commit.Author.Name,
		AuthorEmail:     commit.Author.Email,
		AuthorTimestamp: commit.Author.When.Unix(),
	}

	// Find the README path in the HEAD commit tree.
	tree, err := commit.Tree()
	if err != nil {
		return errors.Wrap(err, "head tree")
	}
	snap.ReadmePath = findReadme(tree)
	return nil
}

// readmeNames is the list of README filenames to search for, in priority order.
var readmeNames = []string{
	"readme.md",
	"readme.rst",
	"readme.txt",
	"readme",
}

// findReadme searches the root tree for a README file.
// Follows GitHub's heuristic: case-insensitive matching with .md, .rst, .txt, or no extension.
func findReadme(tree *object.Tree) string {
	allowed := make(map[string]struct{}, len(readmeNames))
	for _, name := range readmeNames {
		allowed[name] = struct{}{}
	}
	for _, entry := range tree.Entries {
		lower := strings.ToLower(entry.Name)
		if _, ok := allowed[lower]; ok {
			return entry.Name
		}
	}
	return ""
}
