package resource_git

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/index"
	"github.com/pkg/errors"
	git_world "github.com/s4wave/spacewave/db/git/world"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// accessIndex calls cb with the linked repository and the HEAD and index of
// the worktree, and stores the changes cb makes when update is set. cb may run
// more than once.
func (r *GitWorktreeResource) accessIndex(ctx context.Context, update bool, cb func(repo *git.Repository) error) error {
	repoObjKey := r.snap.RepoObjectKey
	if repoObjKey == "" {
		return errNoLinkedRepo
	}
	return git_world.AccessWorldObjectRepoWithIndex(ctx, r.ws, repoObjKey, r.objKey, update, cb)
}

// ListIndexEntries returns entries of the Git index. It reads the whole index
// and nothing else.
func (r *GitWorktreeResource) ListIndexEntries(
	ctx context.Context,
	req *s4wave_git.ListIndexEntriesRequest,
) (*s4wave_git.ListIndexEntriesResponse, error) {
	// Collect one page of entries.
	resp := &s4wave_git.ListIndexEntriesResponse{}
	err := r.accessIndex(ctx, false, func(repo *git.Repository) error {
		// Read the index in path order, dropping the result of an earlier run.
		resp.Reset()
		idx, err := repo.Storer.Index()
		if err != nil {
			return errors.Wrap(err, "index")
		}
		entries := slices.SortedFunc(slices.Values(idx.Entries), func(a, b *index.Entry) int {
			return strings.Compare(a.Name, b.Name)
		})

		// Select the requested entries.
		selectIndexEntries(entries, req, resp)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// selectIndexEntries fills resp with one page of the sorted entries that req
// selects.
func selectIndexEntries(entries []*index.Entry, req *s4wave_git.ListIndexEntriesRequest, resp *s4wave_git.ListIndexEntriesResponse) {
	// Look up the selected paths and the probed directories by name.
	paths := make(map[string]struct{}, len(req.GetPaths()))
	for _, name := range req.GetPaths() {
		paths[name] = struct{}{}
	}
	probes := make(map[string]struct{}, len(req.GetProbeDirs()))
	for _, name := range req.GetProbeDirs() {
		probes[name] = struct{}{}
	}
	all := len(paths) == 0 && len(probes) == 0

	// Walk the entries once, matching each by its own path and its parents.
	var size int
	for _, ent := range entries {
		_, selected := paths[ent.Name]
		for dir := range parentDirs(ent.Name) {
			if _, ok := paths[dir]; ok {
				selected = true
			}
			if _, ok := probes[dir]; ok {
				delete(probes, dir)
				resp.TrackedDirs = append(resp.TrackedDirs, dir)
			}
		}
		if !all && !selected || resp.GetHasMore() || ent.Name <= req.GetStartAfter() {
			continue
		}

		// End the page between two paths, never between two stages of one.
		size += len(ent.Name) + listEntryBytes
		if last := len(resp.Entries) - 1; size > maxListBytes && last >= 0 && resp.Entries[last].GetPath() != ent.Name {
			resp.HasMore = true
			continue
		}
		resp.Entries = append(resp.Entries, &s4wave_git.IndexEntry{
			Path:  ent.Name,
			Hash:  ent.Hash.String(),
			Mode:  uint32(ent.Mode),
			Stage: uint32(ent.Stage), //nolint:gosec // a stage is between zero and three.
		})
	}
	slices.Sort(resp.TrackedDirs)
}

// ListStagedChanges compares a commit with the Git index. It reads the index
// and the trees that differ from it.
func (r *GitWorktreeResource) ListStagedChanges(
	ctx context.Context,
	req *s4wave_git.ListStagedChangesRequest,
) (*s4wave_git.ListStagedChangesResponse, error) {
	// Collect one page of changes.
	resp := &s4wave_git.ListStagedChangesResponse{}
	err := r.accessIndex(ctx, false, func(repo *git.Repository) error {
		// Resolve the base commit, dropping the result of an earlier run.
		resp.Reset()
		var base plumbing.Hash
		var err error
		if req.GetBaseRef() == "" {
			base, err = headCommit(repo)
		} else {
			base, err = resolveRefToCommit(repo, req.GetBaseRef())
		}
		if err != nil {
			return err
		}

		// Compare its tree with the index.
		idx, err := repo.Storer.Index()
		if err != nil {
			return errors.Wrap(err, "index")
		}
		changes, err := diffCommitWithIndex(ctx, repo, base, idx)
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

// stageContent stores the files in the repository and stages them, and removes
// the removed paths from the index.
func stageContent(repo *git.Repository, files []*s4wave_git.StageFile, removed []string) error {
	// Store each file as a blob.
	now := time.Now()
	entries := make([]*index.Entry, 0, len(files))
	for _, file := range files {
		hash, err := storeBlob(repo, file.GetContent())
		if err != nil {
			return errors.Wrap(err, "stage "+file.GetPath())
		}
		mode, err := checkFileMode(file.GetMode())
		if err != nil {
			return errors.Wrap(err, "stage "+file.GetPath())
		}
		entries = append(entries, &index.Entry{
			Name:       file.GetPath(),
			Hash:       hash,
			Mode:       mode,
			Size:       uint32(min(len(file.GetContent()), math.MaxUint32)), //nolint:gosec // bounded by min.
			CreatedAt:  now,
			ModifiedAt: now,
		})
	}

	// Replace the index entries.
	idx, err := repo.Storer.Index()
	if err != nil {
		return errors.Wrap(err, "index")
	}
	if err := updateIndex(idx, entries, removed); err != nil {
		return err
	}
	return repo.Storer.SetIndex(idx)
}

// storeBlob stores content as a blob and returns its hash.
func storeBlob(repo *git.Repository, content []byte) (plumbing.Hash, error) {
	// Encode the content before storing it.
	obj := &plumbing.MemoryObject{}
	obj.SetType(plumbing.BlobObject)
	if _, err := obj.Write(content); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(obj)
}

// checkStageRequest rejects a request that names invalid or too large files, or
// one file twice, before any change is made.
func checkStageRequest(req *s4wave_git.StageFilesRequest) error {
	seen := make(map[string]struct{}, len(req.GetFiles()))
	for _, file := range req.GetFiles() {
		// Require a new path that can name a file.
		if err := checkFilePath(file.GetPath()); err != nil {
			return err
		}
		if _, ok := seen[file.GetPath()]; ok {
			return errors.Errorf("duplicate path: %q", file.GetPath())
		}
		seen[file.GetPath()] = struct{}{}

		// Require content that Git can store and one call can carry.
		if size := len(file.GetContent()); size > s4wave_git.MaxStageFileBytes {
			return errors.Errorf("stage %s: %d bytes exceed the limit of %d", file.GetPath(), size, s4wave_git.MaxStageFileBytes)
		}
		if _, err := checkFileMode(file.GetMode()); err != nil {
			return errors.Wrap(err, "stage "+file.GetPath())
		}
	}
	return nil
}
