package resource_git

import (
	"context"
	"slices"
	"strings"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/index"
	"github.com/pkg/errors"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// Checkout moves HEAD and the Git index of the worktree to another commit.
//
// It reads the index and the trees that differ between the two commits, and
// writes the worktree object. Creating a branch also writes the repository
// object, first. A dry run reads the same and writes nothing.
func (r *GitWorktreeResource) Checkout(ctx context.Context, req *s4wave_git.CheckoutRequest) (*s4wave_git.CheckoutResponse, error) {
	// Refuse a branch another worktree has checked out: committing in one
	// would move the branch beneath the other.
	branch := req.GetBranch()
	if branch != "" && !req.GetForce() {
		if err := checkBranchUnused(ctx, r.ws, r.snap.RepoObjectKey, branch, r.objKey); err != nil {
			return nil, err
		}
	}

	// Move the index and then HEAD.
	resp := &s4wave_git.CheckoutResponse{}
	err := r.accessIndex(ctx, !req.GetDryRun(), func(repo *git.Repository) error {
		// Require the HEAD the caller prepared its files against.
		resp.HeadCommitHash = ""
		head, err := headCommit(repo)
		if err != nil {
			return err
		}
		if err := checkExpectedHead(head, req.GetExpectedHead()); err != nil {
			return err
		}

		// Rename the unborn branch when there is nothing to check out.
		name := plumbing.NewBranchReferenceName(branch)
		if head == plumbing.ZeroHash && branch != "" && req.GetCreateBranchAt() == "HEAD" {
			if err := name.Validate(); err != nil {
				return errors.Wrap(err, "branch "+branch)
			}
			if req.GetDryRun() {
				return nil
			}
			return repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, name))
		}

		// Find the commit and the index to move to. A dry run ends here.
		target, err := checkoutTarget(repo, req)
		if err != nil {
			return err
		}
		idx, err := movedIndex(ctx, repo, head, target, req.GetForce())
		if err != nil {
			return err
		}
		resp.HeadCommitHash = target.String()
		if req.GetDryRun() {
			return nil
		}

		// Store the new branch and the index.
		if req.GetCreateBranchAt() != "" {
			if err := repo.Storer.SetReference(plumbing.NewHashReference(name, target)); err != nil {
				return err
			}
		}
		if err := repo.Storer.SetIndex(idx); err != nil {
			return err
		}

		// Attach HEAD to the branch, or detach it at the commit.
		if branch != "" {
			return repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, name))
		}
		return repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, target))
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// checkoutTarget returns the commit req checks out. A branch to create has to be
// a new one.
func checkoutTarget(repo *git.Repository, req *s4wave_git.CheckoutRequest) (plumbing.Hash, error) {
	// Resolve the commit of a detached checkout.
	branch := req.GetBranch()
	if branch == "" {
		if req.GetCommit() == "" {
			return plumbing.ZeroHash, errors.New("checkout target is required")
		}
		return resolveRefToCommit(repo, req.GetCommit())
	}

	// Resolve the start of a new branch, or the existing one.
	if at := req.GetCreateBranchAt(); at != "" {
		return newBranchCommit(repo, branch, at)
	}
	ref, err := repo.Reference(plumbing.NewBranchReferenceName(branch), true)
	if err != nil {
		return plumbing.ZeroHash, errors.Wrap(err, "branch "+branch)
	}
	return ref.Hash(), nil
}

// newBranchCommit returns the commit of the revision at, where a branch can be
// created. The branch must have a valid name that is not taken.
func newBranchCommit(repo *git.Repository, branch, at string) (plumbing.Hash, error) {
	// Check the name.
	name := plumbing.NewBranchReferenceName(branch)
	if err := name.Validate(); err != nil {
		return plumbing.ZeroHash, errors.Wrap(err, "branch "+branch)
	}
	_, err := repo.Reference(name, false)
	if err == nil {
		return plumbing.ZeroHash, errors.Errorf("a branch named %q already exists", branch)
	}
	if !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return plumbing.ZeroHash, errors.Wrap(err, "branch "+branch)
	}

	// Find the commit.
	return resolveRefToCommit(repo, at)
}

// movedIndex returns the index with the changes between two commits applied. It
// keeps the staged changes the commits do not touch, and rejects the move when
// they touch one. With force it drops every staged change instead.
func movedIndex(ctx context.Context, repo *git.Repository, from, to plumbing.Hash, force bool) (*index.Index, error) {
	// Read the index and what is staged in it.
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, errors.Wrap(err, "index")
	}
	staged, err := diffCommitWithIndex(ctx, repo, from, idx)
	if err != nil {
		return nil, err
	}

	// Find the changes to apply. A forced move goes from the index itself, and
	// replaces unresolved conflicts, which a comparison would not show.
	var changes []*s4wave_git.FileChange
	unmerged := slices.IndexFunc(idx.Entries, isUnmerged)
	switch {
	case force:
		idx.Entries = nil
		changes, err = diffCommits(ctx, repo, plumbing.ZeroHash, to)
	case unmerged >= 0:
		return nil, errors.Errorf("path has an unresolved conflict: %s", idx.Entries[unmerged].Name)
	default:
		changes, err = diffCommits(ctx, repo, from, to)
	}
	if err != nil {
		return nil, err
	}
	if !force {
		if conflicts := stagedConflicts(staged, changes); len(conflicts) != 0 {
			return nil, errors.Errorf("the checkout would overwrite staged changes to: %s", strings.Join(conflicts, ", "))
		}
	}

	// Apply them.
	return idx, applyChanges(idx, changes)
}

// stagedConflicts returns the staged files that changes would overwrite. A file
// that is already staged as its changed version is no conflict.
func stagedConflicts(staged, changes []*s4wave_git.FileChange) []string {
	// Look up the changes and every directory they touch by path.
	byPath := make(map[string]*s4wave_git.FileChange, len(changes))
	dirs := make(map[string]struct{})
	for _, fc := range changes {
		byPath[fc.GetPath()] = fc
		if fc.GetNewHash() == "" {
			continue
		}
		for dir := range parentDirs(fc.GetPath()) {
			dirs[dir] = struct{}{}
		}
	}

	// Compare each staged change.
	var out []string
	for _, st := range staged {
		fc := byPath[st.GetPath()]
		conflict := fc != nil && (fc.GetNewHash() != st.GetNewHash() || fc.GetNewMode() != st.GetNewMode())

		// A staged file also conflicts with a directory or a parent file that
		// takes its place.
		if st.GetNewHash() != "" {
			_, isDir := dirs[st.GetPath()]
			conflict = conflict || isDir
			for dir := range parentDirs(st.GetPath()) {
				conflict = conflict || byPath[dir].GetNewHash() != ""
			}
		}
		if conflict {
			out = append(out, st.GetPath())
		}
	}
	return out
}

// checkBranchUnused returns an error when a worktree of the repository, other
// than exceptKey, has the branch checked out. A worktree without a HEAD of its
// own has the branch of the repository checked out.
func checkBranchUnused(ctx context.Context, ws world.WorldState, repoKey, branch, exceptKey string) error {
	// List the worktrees of the repository.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(repoKey, git_world.GitRepoWorktreePred, "", ""), 0)
	if err != nil {
		return errors.Wrap(err, "lookup worktrees")
	}

	// Compare the branch each one has checked out.
	name := plumbing.NewBranchReferenceName(branch)
	for _, quad := range quads {
		key, err := world.GraphValueToKey(quad.GetObj())
		if err != nil {
			return errors.Wrap(err, "parse worktree object key")
		}
		if key == exceptKey {
			continue
		}
		checkedOut, err := git_world.LookupWorktreeBranch(ctx, ws, key, repoKey)
		if err != nil {
			return errors.Wrap(err, "worktree "+key)
		}
		if checkedOut == name {
			return errors.Errorf("branch %q is checked out in worktree %q", branch, key)
		}
	}
	return nil
}
