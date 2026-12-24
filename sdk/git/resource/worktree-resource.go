package resource_git

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_unixfs "github.com/s4wave/spacewave/core/resource/unixfs"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// errNoLinkedRepo is returned when the worktree links no repository.
var errNoLinkedRepo = errors.New("no linked repo object")

// WorktreeSnapshot holds a snapshot of worktree state collected during factory init.
type WorktreeSnapshot struct {
	// RepoObjectKey is the object key of the linked git/repo.
	RepoObjectKey string
	// WorkdirObjectKey is the object key of the linked workdir.
	WorkdirObjectKey string
	// WorkdirRef is the unixfs reference to the workdir.
	WorkdirRef *unixfs_world.UnixfsRef
	// CheckedOutRef is the short name of the checked-out ref.
	CheckedOutRef string
	// HeadCommitHash is the commit hash of the checked-out ref.
	HeadCommitHash string
	// HasWorkdir is true if a workdir is linked.
	HasWorkdir bool
	// HeadRef is the full name of the checked-out branch, which may have no
	// commits, or empty when HEAD is detached.
	HeadRef string
}

// GitWorktreeResource implements GitWorktreeResourceService for a git/worktree object.
type GitWorktreeResource struct {
	ws     world.WorldState
	engine world.Engine
	objKey string
	snap   *WorktreeSnapshot
	mux    srpc.Mux
}

// NewGitWorktreeResource creates a new GitWorktreeResource.
func NewGitWorktreeResource(ws world.WorldState, engine world.Engine, objKey string, snap *WorktreeSnapshot) *GitWorktreeResource {
	r := &GitWorktreeResource{ws: ws, engine: engine, objKey: objKey, snap: snap}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return s4wave_git.SRPCRegisterGitWorktreeResourceService(mux, r)
	})
	return r
}

// GetMux returns the srpc mux for this resource.
func (r *GitWorktreeResource) GetMux() srpc.Mux {
	return r.mux
}

// GetWorktreeInfo returns worktree metadata.
func (r *GitWorktreeResource) GetWorktreeInfo(ctx context.Context, req *s4wave_git.GetWorktreeInfoRequest) (*s4wave_git.GetWorktreeInfoResponse, error) {
	return &s4wave_git.GetWorktreeInfoResponse{
		RepoObjectKey:    r.snap.RepoObjectKey,
		WorkdirObjectKey: r.snap.WorkdirObjectKey,
		CheckedOutRef:    r.snap.CheckedOutRef,
		HeadCommitHash:   r.snap.HeadCommitHash,
		HasWorkdir:       r.snap.HasWorkdir,
		HeadRef:          r.snap.HeadRef,
	}, nil
}

// GetRepoResource creates a GitRepoResource sub-resource for the linked git/repo object.
func (r *GitWorktreeResource) GetRepoResource(ctx context.Context, req *s4wave_git.GetRepoResourceRequest) (*s4wave_git.GetRepoResourceResponse, error) {
	// Require a linked repository before constructing its child resource.
	repoObjKey := r.snap.RepoObjectKey
	if repoObjKey == "" {
		return nil, errNoLinkedRepo
	}

	// Create a repository resource whose snapshot uses the child context.
	_, resourceID, err := resource_server.ConstructChildResource(ctx,
		func(subCtx context.Context) (srpc.Invoker, *GitRepoResource, func(), error) {
			// Read the linked repository into the child resource snapshot.
			var repoSnap RepoSnapshot
			_, _, err := git_world.AccessWorldObjectRepo(
				subCtx, r.ws, repoObjKey, false,
				nil, nil, nil,
				func(repo *git.Repository) error {
					return SnapshotRepo(repo, &repoSnap)
				},
			)
			if err != nil {
				return nil, nil, nil, errors.Wrap(err, "access repo")
			}

			// Expose the repository snapshot through the child resource mux.
			resource := NewGitRepoResource(r.ws, repoObjKey, &repoSnap)
			return resource.GetMux(), resource, func() {}, nil
		},
	)
	if err != nil {
		return nil, err
	}

	return &s4wave_git.GetRepoResourceResponse{
		ResourceId: resourceID,
	}, nil
}

// GetWorkdirResource creates a FSHandle sub-resource for the mutable workdir.
func (r *GitWorktreeResource) GetWorkdirResource(ctx context.Context, req *s4wave_git.GetWorkdirResourceRequest) (*s4wave_git.GetWorkdirResourceResponse, error) {
	// Require a linked workdir before constructing its filesystem resource.
	if !r.snap.HasWorkdir {
		return nil, errors.New("no workdir linked to this worktree")
	}

	// Create a workdir resource whose handle uses the child context.
	_, resourceID, err := resource_server.ConstructChildResource(ctx,
		func(subCtx context.Context) (srpc.Invoker, *unixfs.FSHandle, func(), error) {
			// Open the linked workdir cursor for the child resource lifetime.
			fsCursor, err := unixfs_world.FollowUnixfsRef(subCtx, nil, r.ws, r.snap.WorkdirRef, "", false)
			if err != nil {
				return nil, nil, nil, errors.Wrap(err, "follow workdir ref")
			}

			// Wrap the workdir cursor in a filesystem handle.
			fsh, err := unixfs.NewFSHandle(fsCursor)
			if err != nil {
				fsCursor.Release()
				return nil, nil, nil, errors.Wrap(err, "create fs handle")
			}

			// Expose the workdir handle and release it with the child resource.
			childMux := resource_unixfs.NewFSHandleResource(fsh).GetMux()
			return childMux, fsh, func() {
				fsh.Release()
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}

	return &s4wave_git.GetWorkdirResourceResponse{
		ResourceId: resourceID,
	}, nil
}

// WatchStatus streams git index state as the worktree changes.
func (r *GitWorktreeResource) WatchStatus(
	req *s4wave_git.WatchStatusRequest,
	strm s4wave_git.SRPCGitWorktreeResourceService_WatchStatusStream,
) error {
	ctx := strm.Context()
	var prev *s4wave_git.WatchStatusResponse
	for {
		// Read the roots and links the status depends on through a read set,
		// after the seqno the wait below starts from.
		seqno, err := r.ws.GetSeqno(ctx)
		if err != nil {
			return err
		}
		reads := world.NewReadSet()
		if err := r.readStatusInputs(ctx, reads.Track(r.ws)); err != nil {
			return err
		}
		resp, err := r.statusSnapshot(ctx)
		if err != nil {
			return err
		}

		// Send the status only when it changed.
		if prev == nil || !prev.EqualVT(resp) {
			if err := strm.Send(resp); err != nil {
				return err
			}
			prev = resp.CloneVT()
		}

		// Wait for one of the objects or the workdir link to change.
		if _, err := reads.WaitChange(ctx, r.ws, seqno); err != nil {
			return err
		}
	}
}

// readStatusInputs reads, through ws, what the worktree status depends on: the
// worktree's record, its workdir link, and the workdir and repository records.
// ws is a read-set tracked state, so a change to any of them, relinking the
// workdir included, touches the reads.
func (r *GitWorktreeResource) readStatusInputs(ctx context.Context, ws world.WorldState) error {
	// Require a linked repository.
	repoObjKey := r.snap.RepoObjectKey
	if repoObjKey == "" {
		return errNoLinkedRepo
	}

	// Read the worktree root, the workdir it links, and the workdir and
	// repository roots.
	if _, err := world.GetObjectRootRefsBatch(ctx, ws, []string{r.objKey}); err != nil {
		return err
	}
	workdirRef, err := git_world.WorktreeLookupWorkdirRef(ctx, ws, r.objKey)
	if err != nil {
		return err
	}
	_, err = world.GetObjectRootRefsBatch(ctx, ws, []string{workdirRef.GetObjectKey(), repoObjKey})
	return err
}

func (r *GitWorktreeResource) statusSnapshot(ctx context.Context) (*s4wave_git.WatchStatusResponse, error) {
	// Require a linked repository before reading worktree status.
	repoObjKey := r.snap.RepoObjectKey
	if repoObjKey == "" {
		return nil, errNoLinkedRepo
	}

	// Read the current worktree status into the stream response.
	resp := &s4wave_git.WatchStatusResponse{}
	err := git_world.AccessWorldObjectRepoWithWorktree(
		ctx,
		nil,
		r.ws,
		repoObjKey, r.objKey,
		time.Time{},
		false,
		"",
		func(repo *git.Repository, workDir billy.Filesystem) error {
			// Open the repository worktree for status inspection.
			wt, err := repo.Worktree()
			if err != nil {
				return errors.Wrap(err, "worktree")
			}

			// Read the staging and workdir status of each path.
			status, err := wt.Status()
			if err != nil {
				return errors.Wrap(err, "status")
			}

			// Collect paths with staging or workdir changes.
			for path, fs := range status {
				if fs.Staging == git.Unmodified && fs.Worktree == git.Unmodified {
					continue
				}
				resp.Entries = append(resp.Entries, &s4wave_git.StatusEntry{
					FilePath:       path,
					StagingStatus:  mapStatusCode(fs.Staging),
					WorktreeStatus: mapStatusCode(fs.Worktree),
				})
			}

			// Order the status entries by file path.
			slices.SortFunc(resp.Entries, func(a, b *s4wave_git.StatusEntry) int {
				return strings.Compare(a.GetFilePath(), b.GetFilePath())
			})

			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

// StageFiles stages files in the git index. It writes the repository object
// with the new blobs and then the worktree object, each once.
func (r *GitWorktreeResource) StageFiles(ctx context.Context, req *s4wave_git.StageFilesRequest) (*s4wave_git.StageFilesResponse, error) {
	// Finish empty staging requests without opening the repository.
	paths := req.GetPaths()
	files, removed := req.GetFiles(), req.GetRemovedPaths()
	if len(paths) == 0 && len(files) == 0 && len(removed) == 0 {
		return &s4wave_git.StageFilesResponse{}, nil
	}
	if err := checkStageRequest(req); err != nil {
		return nil, err
	}

	// Stage supplied content without opening the workdir.
	if len(paths) == 0 {
		err := r.accessIndex(ctx, true, func(repo *git.Repository) error {
			return stageContent(repo, files, removed)
		})
		if err != nil {
			return nil, err
		}
		return &s4wave_git.StageFilesResponse{}, nil
	}

	// Require the linked repository before staging files.
	repoObjKey := r.snap.RepoObjectKey
	if repoObjKey == "" {
		return nil, errNoLinkedRepo
	}

	// Stage the requested paths in a writable worktree transaction.
	err := git_world.AccessWorldObjectRepoWithWorktree(
		ctx,
		nil,
		r.ws,
		repoObjKey, r.objKey,
		time.Time{},
		true,
		"",
		func(repo *git.Repository, workDir billy.Filesystem) error {
			// Open the repository worktree for staging.
			wt, err := repo.Worktree()
			if err != nil {
				return errors.Wrap(err, "worktree")
			}

			// Add each requested path to the worktree index.
			for _, p := range paths {
				if _, err := wt.Add(p); err != nil {
					return errors.Wrap(err, "stage "+p)
				}
			}
			return stageContent(repo, files, removed)
		},
	)
	if err != nil {
		return nil, err
	}

	return &s4wave_git.StageFilesResponse{}, nil
}

// UnstageFiles returns index entries to their version in HEAD: those at the
// paths and beneath them. It reads the index and the trees that differ from it,
// and writes the worktree object.
func (r *GitWorktreeResource) UnstageFiles(ctx context.Context, req *s4wave_git.UnstageFilesRequest) (*s4wave_git.UnstageFilesResponse, error) {
	// Finish empty unstaging requests without opening the repository.
	paths := req.GetPaths()
	if len(paths) == 0 {
		return &s4wave_git.UnstageFilesResponse{}, nil
	}
	selected := make(map[string]struct{}, len(paths))
	for _, name := range paths {
		selected[name] = struct{}{}
	}

	// Undo what is staged at those paths.
	err := r.accessIndex(ctx, true, func(repo *git.Repository) error {
		// Find what is staged.
		head, err := headCommit(repo)
		if err != nil {
			return err
		}
		idx, err := repo.Storer.Index()
		if err != nil {
			return errors.Wrap(err, "index")
		}
		staged, err := diffCommitWithIndex(ctx, repo, head, idx)
		if err != nil {
			return err
		}

		// Reverse the selected changes.
		var undo []*s4wave_git.FileChange
		for _, fc := range staged {
			_, ok := selected[fc.GetPath()]
			for dir := range parentDirs(fc.GetPath()) {
				if _, inDir := selected[dir]; inDir {
					ok = true
				}
			}
			if ok {
				undo = append(undo, &s4wave_git.FileChange{Path: fc.GetPath(), NewHash: fc.GetOldHash(), NewMode: fc.GetOldMode()})
			}
		}
		if err := applyChanges(idx, undo); err != nil {
			return err
		}
		return repo.Storer.SetIndex(idx)
	})
	if err != nil {
		return nil, err
	}
	return &s4wave_git.UnstageFilesResponse{}, nil
}

// CommitFiles commits staged files in the git index. It compares the index with
// HEAD and never reads the workdir. It writes the repository object with the
// commit and then the worktree object, each once.
func (r *GitWorktreeResource) CommitFiles(ctx context.Context, req *s4wave_git.CommitFilesRequest) (*s4wave_git.CommitFilesResponse, error) {
	// Require a nonempty message for the staged commit.
	message := strings.TrimSpace(req.GetMessage())
	if message == "" {
		return nil, errors.New("commit message cannot be empty")
	}

	// Require the commit author name.
	authorName := strings.TrimSpace(req.GetAuthorName())
	if authorName == "" {
		return nil, errors.New("author name cannot be empty")
	}

	// Require the commit author email.
	authorEmail := strings.TrimSpace(req.GetAuthorEmail())
	if authorEmail == "" {
		return nil, errors.New("author email cannot be empty")
	}

	// Choose the commit author time from the request or the current clock.
	authorTime := time.Now()
	if req.GetAuthorTimestamp() > 0 {
		authorTime = timeAtOffset(req.GetAuthorTimestamp(), req.GetAuthorTzOffset())
	}
	author := &object.Signature{Name: authorName, Email: authorEmail, When: authorTime}

	// Identify the committer, who is the author unless the request names one.
	committer := author
	sig := req.GetCommitter()
	committerName, committerEmail := strings.TrimSpace(sig.GetName()), strings.TrimSpace(sig.GetEmail())
	if (committerName == "") != (committerEmail == "") {
		return nil, errors.New("committer needs both a name and an email")
	}
	if committerName != "" {
		committer = &object.Signature{Name: committerName, Email: committerEmail, When: authorTime}
		if sig.GetTimestamp() > 0 {
			committer.When = timeAtOffset(sig.GetTimestamp(), sig.GetTzOffset())
		}
	}

	// Commit the staged paths and collect the resulting commit metadata.
	paths := cleanPathList(req.GetPaths())
	resp := &s4wave_git.CommitFilesResponse{}
	err := r.accessIndex(ctx, true, func(repo *git.Repository) error {
		// Record the current HEAD as the commit base and branch.
		head, err := headCommit(repo)
		if err != nil {
			return err
		}
		resp.BaseCommitHash, resp.BranchRef = "", ""
		if head != plumbing.ZeroHash {
			headRef, err := repo.Head()
			if err != nil {
				return errors.Wrap(err, "head")
			}
			resp.BaseCommitHash = head.String()
			resp.BranchRef = headRef.Name().Short()
		}
		if expected := req.GetExpectedHead(); expected != "" {
			if err := checkExpectedHead(head, expected); err != nil {
				return err
			}
		}

		// Read what is staged, and refuse to commit an unresolved conflict.
		idx, err := repo.Storer.Index()
		if err != nil {
			return errors.Wrap(err, "index")
		}
		for _, ent := range idx.Entries {
			if isUnmerged(ent) {
				return errors.Errorf("path has an unresolved conflict: %s", ent.Name)
			}
		}
		staged, err := diffCommitWithIndex(ctx, repo, head, idx)
		if err != nil {
			return err
		}

		// Validate the requested paths against the complete staged index.
		affected, err := stagedPathsForCommit(staged, paths)
		if err != nil {
			return err
		}
		if len(affected) == 0 && !req.GetAllowEmpty() {
			return errors.New("no staged paths to commit")
		}

		// Create the commit with the requested message and identities.
		wt, err := repo.Worktree()
		if err != nil {
			return errors.Wrap(err, "worktree")
		}
		hash, err := wt.Commit(message, &git.CommitOptions{
			Author:            author,
			Committer:         committer,
			AllowEmptyCommits: req.GetAllowEmpty(),
		})
		if err != nil {
			return errors.Wrap(err, "commit")
		}

		// Record the new commit hash and affected paths.
		resp.CommitHash = hash.String()
		resp.AffectedPaths = affected
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// timeAtOffset returns a time in the zone offset seconds east of UTC.
func timeAtOffset(unix int64, offset int32) time.Time {
	return time.Unix(unix, 0).In(time.FixedZone("", int(offset)))
}

// mapStatusCode maps a go-git StatusCode to a proto FileStatusCode.
func mapStatusCode(sc git.StatusCode) s4wave_git.FileStatusCode {
	switch sc {
	case git.Unmodified:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_UNMODIFIED
	case git.Untracked:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_UNTRACKED
	case git.Modified:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_MODIFIED
	case git.Added:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_ADDED
	case git.Deleted:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_DELETED
	case git.Renamed:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_RENAMED
	case git.Copied:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_COPIED
	case git.UpdatedButUnmerged:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_UPDATED_BUT_UNMERGED
	default:
		return s4wave_git.FileStatusCode_FILE_STATUS_CODE_UNMODIFIED
	}
}

func cleanPathList(paths []string) []string {
	// Discard empty path lists before normalizing commit selections.
	if len(paths) == 0 {
		return nil
	}

	// Trim the path names and drop the empty ones.
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}

	// Order the paths and keep each one once.
	slices.Sort(out)
	return slices.Compact(out)
}

// stagedPathsForCommit returns the sorted paths of the staged changes. When
// requested, a sorted list, is not empty, it must name exactly those paths.
func stagedPathsForCommit(staged []*s4wave_git.FileChange, requested []string) ([]string, error) {
	// Collect the staged paths, which are sorted.
	out := make([]string, 0, len(staged))
	for _, fc := range staged {
		out = append(out, fc.GetPath())
	}
	if len(requested) == 0 {
		return out, nil
	}

	// Compare them with the explicit selection.
	for _, p := range requested {
		if _, ok := slices.BinarySearch(out, p); !ok {
			return nil, errors.Errorf("path is not staged: %s", p)
		}
	}
	for _, p := range out {
		if _, ok := slices.BinarySearch(requested, p); !ok {
			return nil, errors.Errorf("unexpected staged path: %s", p)
		}
	}
	return out, nil
}

var _ s4wave_git.SRPCGitWorktreeResourceServiceServer = (*GitWorktreeResource)(nil)
