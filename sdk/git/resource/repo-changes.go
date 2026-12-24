package resource_git

import (
	"context"
	"io"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/pkg/errors"
	git_world "github.com/s4wave/spacewave/db/git/world"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

const (
	// maxReadBlobBytes bounds the content one ReadBlobs response holds.
	maxReadBlobBytes = 4 << 20
	// maxReadBlobs bounds the blobs one ReadBlobs response holds.
	maxReadBlobs = 4096
)

// accessRepo calls cb with the repository and stores the changes cb makes when
// update is set. cb may run more than once.
func (r *GitRepoResource) accessRepo(ctx context.Context, update bool, cb func(repo *git.Repository) error) error {
	_, _, err := git_world.AccessWorldObjectRepo(ctx, r.ws, r.objKey, update, nil, nil, nil, cb)
	return err
}

// ListTreeChanges returns the files that differ between two commits. It reads
// the trees that differ.
func (r *GitRepoResource) ListTreeChanges(
	ctx context.Context,
	req *s4wave_git.ListTreeChangesRequest,
) (*s4wave_git.ListTreeChangesResponse, error) {
	// Collect one page of changes.
	resp := &s4wave_git.ListTreeChangesResponse{}
	err := r.accessRepo(ctx, false, func(repo *git.Repository) error {
		// Resolve both revisions, dropping the result of an earlier run.
		resp.Reset()
		var commits [2]plumbing.Hash
		for i, ref := range []string{req.GetRefA(), req.GetRefB()} {
			if ref == "" {
				continue
			}
			var err error
			commits[i], err = resolveRefToCommit(repo, ref)
			if err != nil {
				return err
			}
		}

		// Compare their trees.
		changes, err := diffCommits(ctx, repo, commits[0], commits[1])
		if err != nil {
			return err
		}
		resp.Changes, resp.HasMore = pageChanges(changes, req.GetStartAfter())
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// ReadBlobs returns the content of blobs, up to a limit per response.
func (r *GitRepoResource) ReadBlobs(ctx context.Context, req *s4wave_git.ReadBlobsRequest) (*s4wave_git.ReadBlobsResponse, error) {
	// Collect the blobs that fit in one response.
	resp := &s4wave_git.ReadBlobsResponse{}
	err := r.accessRepo(ctx, false, func(repo *git.Repository) error {
		// Read blobs until the response is full, dropping the result of an
		// earlier run.
		resp.Reset()
		budget := int64(maxReadBlobBytes)
		offset := req.GetOffset()
		for i, hash := range req.GetHashes() {
			if i > 0 && (budget <= 0 || i >= maxReadBlobs) {
				return nil
			}
			blob, err := readBlob(repo, hash, offset, budget)
			if err != nil {
				return errors.Wrap(err, "blob "+hash)
			}
			resp.Blobs = append(resp.Blobs, blob)
			budget -= int64(len(blob.GetData()))
			offset = 0
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// readBlob reads at most limit bytes of a blob from offset.
func readBlob(repo *git.Repository, hash string, offset uint64, limit int64) (*s4wave_git.BlobData, error) {
	// Open the blob.
	if !plumbing.IsHash(hash) {
		return nil, errors.New("invalid hash")
	}
	obj, err := repo.Storer.EncodedObject(plumbing.BlobObject, plumbing.NewHash(hash))
	if err != nil {
		return nil, err
	}
	size := uint64(max(obj.Size(), 0)) //nolint:gosec // clamped to zero.
	if offset > size {
		return nil, errors.Errorf("offset %d is past the end of %d bytes", offset, size)
	}

	// Skip to the offset and read the range.
	reader, err := obj.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	if seeker, ok := reader.(io.Seeker); ok {
		_, err = seeker.Seek(int64(offset), io.SeekStart) //nolint:gosec // at most the blob size.
	} else {
		_, err = io.CopyN(io.Discard, reader, int64(offset)) //nolint:gosec // at most the blob size.
	}
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return nil, err
	}
	return &s4wave_git.BlobData{Size: size, Data: data}, nil
}

// CreateBranch creates a branch. It writes the repository object.
func (r *GitRepoResource) CreateBranch(ctx context.Context, req *s4wave_git.CreateBranchRequest) (*s4wave_git.CreateBranchResponse, error) {
	// Create the branch and report its commit.
	resp := &s4wave_git.CreateBranchResponse{}
	err := r.accessRepo(ctx, true, func(repo *git.Repository) error {
		commit, err := newBranchCommit(repo, req.GetName(), req.GetStartRef())
		if err != nil {
			return err
		}
		resp.CommitHash = commit.String()
		return repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName(req.GetName()), commit))
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// DeleteBranch deletes a branch that no worktree has checked out. It writes the
// repository object.
func (r *GitRepoResource) DeleteBranch(ctx context.Context, req *s4wave_git.DeleteBranchRequest) (*s4wave_git.DeleteBranchResponse, error) {
	// Require a branch name, so no other reference can be named.
	name := plumbing.NewBranchReferenceName(req.GetName())
	if err := name.Validate(); err != nil {
		return nil, errors.Wrap(err, "branch "+req.GetName())
	}

	// Keep a branch that a worktree commits to.
	if err := checkBranchUnused(ctx, r.ws, r.objKey, req.GetName(), ""); err != nil {
		return nil, err
	}

	// Delete the branch.
	resp := &s4wave_git.DeleteBranchResponse{}
	err := r.accessRepo(ctx, true, func(repo *git.Repository) error {
		// Find the commit it is at.
		ref, err := repo.Reference(name, true)
		if err != nil {
			return errors.Wrap(err, "branch "+req.GetName())
		}
		resp.CommitHash = ref.Hash().String()

		// Keep commits that no other revision contains.
		if into := req.GetMergedInto(); into != "" {
			tip, err := repo.CommitObject(ref.Hash())
			if err != nil {
				return errors.Wrap(err, "commit object")
			}
			target, err := resolveRefToCommitObject(repo, into)
			if err != nil {
				return err
			}
			merged, err := tip.IsAncestor(target)
			if err != nil {
				return err
			}
			if !merged {
				return errors.Errorf("the branch %q is not fully merged", req.GetName())
			}
		}
		return repo.Storer.RemoveReference(name)
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}
