package resource_git

import (
	"context"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_unixfs "github.com/s4wave/spacewave/core/resource/unixfs"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_unixfs "github.com/s4wave/spacewave/db/git/unixfs"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/world"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	git_repofs "github.com/s4wave/spacewave/sdk/git/repofs"
)

const maxDiffPatchBytes = 512 * 1024

// RepoSnapshot holds a snapshot of repo state collected during factory init.
type RepoSnapshot struct {
	// HeadRef is the short name of HEAD's target reference.
	HeadRef string
	// HeadCommitHash is the commit hash HEAD resolves to.
	HeadCommitHash string
	// ReadmePath is the path to the README file in the root tree.
	ReadmePath string
	// LastCommit contains info about the HEAD commit.
	LastCommit *CommitSnapshot
	// IsEmpty is true if the repo has no commits.
	IsEmpty bool
	// Branches is the list of branch refs.
	Branches []RefSnapshot
	// Tags is the list of tag refs.
	Tags []RefSnapshot
}

// CommitSnapshot holds snapshot data for a single commit.
type CommitSnapshot struct {
	// Hash is the commit hash.
	Hash string
	// Message is the commit message.
	Message string
	// AuthorName is the author name.
	AuthorName string
	// AuthorEmail is the author email.
	AuthorEmail string
	// AuthorTimestamp is the author time as Unix seconds.
	AuthorTimestamp int64
}

// RefSnapshot holds snapshot data for a single reference.
type RefSnapshot struct {
	// Name is the short reference name.
	Name string
	// CommitHash is the commit hash.
	CommitHash string
	// IsHead is true if this ref matches HEAD.
	IsHead bool
}

// GitRepoResource implements GitRepoResourceService for a git/repo object.
// Each RPC call re-opens the repo via AccessWorldObjectRepo for read-only access.
type GitRepoResource struct {
	ws     world.WorldState
	objKey string
	snap   *RepoSnapshot
	mux    srpc.Mux
}

// NewGitRepoResource creates a new GitRepoResource.
func NewGitRepoResource(ws world.WorldState, objKey string, snap *RepoSnapshot) *GitRepoResource {
	r := &GitRepoResource{ws: ws, objKey: objKey, snap: snap}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return s4wave_git.SRPCRegisterGitRepoResourceService(mux, r)
	})
	return r
}

// GetMux returns the srpc mux for this resource.
func (r *GitRepoResource) GetMux() srpc.Mux {
	return r.mux
}

// ListRefs lists the branches and tags in the repository, and the remote
// branches that no local branch matches, named like origin/holiday.
func (r *GitRepoResource) ListRefs(ctx context.Context, req *s4wave_git.ListRefsRequest) (*s4wave_git.ListRefsResponse, error) {
	resp := &s4wave_git.ListRefsResponse{
		HeadRef: r.snap.HeadRef,
	}

	for _, b := range r.snap.Branches {
		resp.Branches = append(resp.Branches, &s4wave_git.RefInfo{
			Name:       b.Name,
			CommitHash: b.CommitHash,
			IsHead:     b.IsHead,
		})
	}
	for _, t := range r.snap.Tags {
		resp.Tags = append(resp.Tags, &s4wave_git.RefInfo{
			Name:       t.Name,
			CommitHash: t.CommitHash,
		})
	}

	return resp, nil
}

// ResolveRef resolves a ref name to a commit hash and tree hash.
func (r *GitRepoResource) ResolveRef(ctx context.Context, req *s4wave_git.ResolveRefRequest) (*s4wave_git.ResolveRefResponse, error) {
	// Require a repository revision before resolving its commit.
	refName := req.GetRefName()
	if refName == "" {
		return nil, errors.New("ref_name is required")
	}

	// Resolve the revision through the saved repository object.
	resp := &s4wave_git.ResolveRefResponse{}
	_, _, err := git_world.AccessWorldObjectRepo(
		ctx, r.ws, r.objKey, false,
		nil, nil, nil,
		func(repo *git.Repository) error {
			// Read the commit and tree hashes for the requested revision.
			commit, err := resolveRefNameToCommitObject(repo, refName)
			if errors.Is(err, errRefNameNotFound) {
				resp.NotFound = true
				return nil
			}
			if err != nil {
				return err
			}
			resp.CommitHash = commit.Hash.String()
			resp.TreeHash = commit.TreeHash.String()
			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

// GetRepoInfo returns repository overview information.
func (r *GitRepoResource) GetRepoInfo(ctx context.Context, req *s4wave_git.GetRepoInfoRequest) (*s4wave_git.GetRepoInfoResponse, error) {
	resp := &s4wave_git.GetRepoInfoResponse{
		HeadRef:        r.snap.HeadRef,
		HeadCommitHash: r.snap.HeadCommitHash,
		ReadmePath:     r.snap.ReadmePath,
		IsEmpty:        r.snap.IsEmpty,
	}

	if r.snap.LastCommit != nil {
		resp.LastCommit = &s4wave_git.CommitInfo{
			Hash:            r.snap.LastCommit.Hash,
			Message:         r.snap.LastCommit.Message,
			AuthorName:      r.snap.LastCommit.AuthorName,
			AuthorEmail:     r.snap.LastCommit.AuthorEmail,
			AuthorTimestamp: r.snap.LastCommit.AuthorTimestamp,
		}
	}

	return resp, nil
}

// GetTreeResource creates a FSHandle sub-resource for a ref's tree.
//
// Uses ConstructChildResource to get a sub-context that outlives the RPC call.
// The persistent block cursors, git store, and FSCursor all use this sub-context
// and are released when the sub-resource is torn down.
func (r *GitRepoResource) GetTreeResource(ctx context.Context, req *s4wave_git.GetTreeResourceRequest) (*s4wave_git.GetTreeResourceResponse, error) {
	// Retain the requested tree revision for the child resource.
	refName := req.GetRefName()

	// Create a tree resource whose persistent storage uses the child context.
	_, resourceID, err := resource_server.ConstructChildResource(ctx,
		func(subCtx context.Context) (srpc.Invoker, *unixfs.FSHandle, func(), error) {
			// Look up the git repo object in the world state.
			objState, objFound, err := r.ws.GetObject(subCtx, r.objKey)
			defer world.ReleaseObjectState(objState)
			if err != nil {
				return nil, nil, nil, err
			}
			if !objFound {
				return nil, nil, nil, errors.New("git repo object not found")
			}
			objRef, _, err := objState.GetRootRef(subCtx)
			if err != nil {
				return nil, nil, nil, errors.Wrap(err, "get root ref")
			}

			// Build persistent cursor chain to the git repo's block storage.
			rootCursor, err := r.ws.BuildStorageCursor(subCtx)
			if err != nil {
				return nil, nil, nil, errors.Wrap(err, "build storage cursor")
			}
			locCursor, err := rootCursor.FollowRef(subCtx, objRef)
			if err != nil {
				rootCursor.Release()
				return nil, nil, nil, errors.Wrap(err, "follow ref")
			}
			_, bcs := locCursor.BuildTransaction(nil)

			// Validate the repo block at the cursor position.
			repob, err := git_block.UnmarshalRepo(subCtx, bcs)
			if err != nil {
				locCursor.Release()
				rootCursor.Release()
				return nil, nil, nil, errors.Wrap(err, "unmarshal repo")
			}
			if err := repob.Validate(); err != nil {
				locCursor.Release()
				rootCursor.Release()
				return nil, nil, nil, errors.Wrap(err, "validate repo")
			}

			// Create a persistent read-only git store (btx=nil).
			// subCtx outlives the RPC. The store stays alive for subsequent
			// FSHandle operations on the child resource.
			store, err := git_block.NewStore(subCtx, nil, bcs, &memory.IndexStorage{}, nil)
			if err != nil {
				locCursor.Release()
				rootCursor.Release()
				return nil, nil, nil, errors.Wrap(err, "create git store")
			}

			// Retain the store and cursor cleanup for the child resource lifetime.
			cleanup := func() {
				store.Close()
				locCursor.Release()
				rootCursor.Release()
			}

			// Open git repository for ref resolution.
			repo, err := git.Open(store, memfs.New())
			if errors.Is(err, git.ErrRepositoryNotExists) {
				repo, err = git.Init(store, git.WithWorkTree(memfs.New()))
			}
			if err != nil {
				cleanup()
				return nil, nil, nil, errors.Wrap(err, "open git repo")
			}

			// Resolve ref to tree hash, then load the tree object.
			treeHash, err := resolveRefToTree(repo, refName)
			if err != nil {
				cleanup()
				return nil, nil, nil, err
			}
			tree, err := object.GetTree(store, treeHash)
			if err != nil {
				cleanup()
				return nil, nil, nil, errors.Wrap(err, "get tree")
			}

			// Create git-backed FSCursor with the persistent store.
			fsCursor := git_unixfs.NewGitFSCursor(store, tree, "")
			fsh, err := unixfs.NewFSHandle(fsCursor)
			if err != nil {
				fsCursor.Release()
				cleanup()
				return nil, nil, nil, errors.Wrap(err, "create fs handle")
			}

			// Expose the tree handle and release its storage with the child resource.
			childMux := resource_unixfs.NewFSHandleResource(fsh).GetMux()
			return childMux, fsh, func() {
				fsh.Release()
				cleanup()
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}

	return &s4wave_git.GetTreeResourceResponse{
		ResourceId: resourceID,
	}, nil
}

// GetRepoFilesystemResource creates a FSHandle sub-resource for the materialized repo filesystem.
func (r *GitRepoResource) GetRepoFilesystemResource(ctx context.Context, req *s4wave_git.GetRepoFilesystemResourceRequest) (*s4wave_git.GetRepoFilesystemResourceResponse, error) {
	// Create a repository filesystem resource with its own child context.
	_, resourceID, err := resource_server.ConstructChildResource(ctx,
		func(subCtx context.Context) (srpc.Invoker, *unixfs.FSHandle, func(), error) {
			// Open the repository filesystem for the child resource lifetime.
			fsCursor, err := git_repofs.OpenRepoFSCursor(subCtx, r.ws, r.objKey, req.GetWritable())
			if err != nil {
				return nil, nil, nil, err
			}

			// Wrap the repository filesystem cursor in a handle.
			fsh, err := unixfs.NewFSHandle(fsCursor)
			if err != nil {
				fsCursor.Release()
				return nil, nil, nil, errors.Wrap(err, "create fs handle")
			}

			// Expose the repository handle and release it with the child resource.
			childMux := resource_unixfs.NewFSHandleResource(fsh).GetMux()
			return childMux, fsh, func() {
				fsh.Release()
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}

	return &s4wave_git.GetRepoFilesystemResourceResponse{
		ResourceId: resourceID,
	}, nil
}

// Log returns a paginated list of commits starting from a ref.
func (r *GitRepoResource) Log(ctx context.Context, req *s4wave_git.LogRequest) (*s4wave_git.LogResponse, error) {
	// Read the requested commit page from the saved repository.
	var resp *s4wave_git.LogResponse
	_, _, err := git_world.AccessWorldObjectRepo(
		ctx, r.ws, r.objKey, false,
		nil, nil, nil,
		func(repo *git.Repository) error {
			var err error
			resp, err = readLog(ctx, repo, req)
			return err
		},
	)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// readLog reads the page of repo's commits that req asks for.
func readLog(ctx context.Context, repo *git.Repository, req *s4wave_git.LogRequest) (*s4wave_git.LogResponse, error) {
	// Choose the page size.
	limit := req.GetLimit()
	if limit == 0 {
		limit = 50
	}

	// Resolve the starting revision for the commit log.
	commitHash, err := resolveRefToCommit(repo, req.GetRefName())
	if err != nil {
		return nil, err
	}

	// End every walk where a shallow clone's history does.
	missing, err := shallowParents(repo)
	if err != nil {
		return nil, err
	}

	// Build exclusion set from since_ref ancestors.
	var excludeSet map[plumbing.Hash]struct{}
	if sinceRef := req.GetSinceRef(); sinceRef != "" {
		sinceHash, err := resolveRefToCommit(repo, sinceRef)
		if err != nil {
			return nil, errors.Wrap(err, "resolve since_ref")
		}
		excludeSet = make(map[plumbing.Hash]struct{})
		sinceCommit, err := repo.CommitObject(sinceHash)
		if err != nil {
			return nil, errors.Wrap(err, "log since_ref")
		}
		sinceIter := object.NewCommitIterCTime(sinceCommit, missing, nil)
		for {
			c, err := sinceIter.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, errors.Wrap(err, "iterate since_ref commits")
			}
			excludeSet[c.Hash] = struct{}{}
		}
	}

	// Open the commit iterator at the requested revision, newest commit first.
	// Another order lists a merged branch after the older commits it is based on.
	start, err := repo.CommitObject(commitHash)
	if err != nil {
		return nil, errors.Wrap(err, "log")
	}
	iter := object.NewCommitIterCTime(start, missing, nil)

	// Collect a page of commits after exclusions and the requested offset.
	resp := &s4wave_git.LogResponse{}
	history := newPathHistory(repo, req.GetPath(), missing)
	var skipped, collected uint32
	for {
		// Stop when the caller left. A path that rarely changes can take the
		// whole history to fill one page.
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Advance the repository log and stop at its end.
		commit, err := iter.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "iterate commits")
		}

		// Omit commits reachable from the excluded revision.
		if _, excluded := excludeSet[commit.Hash]; excluded {
			continue
		}

		// Omit commits that left the requested path alone.
		changed, err := history.changedBy(commit)
		if err != nil {
			return nil, errors.Wrapf(err, "compare %s in commit %s", req.GetPath(), commit.Hash)
		}
		if !changed {
			continue
		}

		// Skip eligible commits before the requested page.
		if skipped < req.GetOffset() {
			skipped++
			continue
		}

		// Mark a remaining commit when the response page is full.
		if collected >= limit {
			resp.HasMore = true
			break
		}

		// Append the eligible commit to the response page.
		resp.Commits = append(resp.Commits, commitToInfo(commit))
		collected++
	}
	return resp, nil
}

// GetCommit returns full metadata for a single commit.
func (r *GitRepoResource) GetCommit(ctx context.Context, req *s4wave_git.GetCommitRequest) (*s4wave_git.GetCommitResponse, error) {
	// Require a commit revision before reading its metadata.
	hash := req.GetHash()
	if hash == "" {
		return nil, errors.New("hash is required")
	}

	// Read the requested commit from the saved repository.
	resp := &s4wave_git.GetCommitResponse{}
	_, _, err := git_world.AccessWorldObjectRepo(
		ctx, r.ws, r.objKey, false,
		nil, nil, nil,
		func(repo *git.Repository) error {
			commit, err := resolveRefToCommitObject(repo, hash)
			if err != nil {
				return err
			}
			resp.Commit = commitToInfo(commit)
			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

// GetDiffStat returns diff stats between two refs.
func (r *GitRepoResource) GetDiffStat(ctx context.Context, req *s4wave_git.GetDiffStatRequest) (*s4wave_git.GetDiffStatResponse, error) {
	// Require the first revision for the repository diff.
	refA := req.GetRefA()
	if refA == "" {
		return nil, errors.New("ref_a is required")
	}
	refB := req.GetRefB()

	// Read the diff statistics from the saved repository.
	resp := &s4wave_git.GetDiffStatResponse{}
	_, _, err := git_world.AccessWorldObjectRepo(
		ctx, r.ws, r.objKey, false,
		nil, nil, nil,
		func(repo *git.Repository) error {
			// Compute the patch between the requested revisions.
			patch, err := diffRefs(ctx, repo, refA, refB)
			if err != nil {
				return err
			}

			// Collect per-file changes and total additions and deletions.
			var totalAdd, totalDel uint32
			for _, fs := range patch.Stats() {
				add := uint32(fs.Addition) //nolint:gosec // git diff statistics are nonnegative counts from the patch parser.
				del := uint32(fs.Deletion) //nolint:gosec // git diff statistics are nonnegative counts from the patch parser.
				resp.Files = append(resp.Files, &s4wave_git.DiffFileStat{
					Path:      fs.Name,
					Additions: add,
					Deletions: del,
				})
				totalAdd += add
				totalDel += del
			}
			resp.TotalAdditions = totalAdd
			resp.TotalDeletions = totalDel
			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

// GetDiffPatch returns a unified diff patch between two refs.
func (r *GitRepoResource) GetDiffPatch(ctx context.Context, req *s4wave_git.GetDiffPatchRequest) (*s4wave_git.GetDiffPatchResponse, error) {
	// Require the first revision for the repository patch.
	refA := req.GetRefA()
	if refA == "" {
		return nil, errors.New("ref_a is required")
	}
	refB := req.GetRefB()

	// Read the bounded patch from the saved repository.
	resp := &s4wave_git.GetDiffPatchResponse{}
	_, _, err := git_world.AccessWorldObjectRepo(
		ctx, r.ws, r.objKey, false,
		nil, nil, nil,
		func(repo *git.Repository) error {
			// Compute the patch and bound its response size.
			patch, err := diffRefs(ctx, repo, refA, refB)
			if err != nil {
				return err
			}
			resp.Patch, resp.Truncated, resp.TotalBytes = boundedDiffPatch(
				patch.String(),
			)
			resp.LimitBytes = maxDiffPatchBytes
			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

// diffRefs returns the patch from refA to refB. Without refB, it returns what
// the commit at refA changed: the patch from its first parent, or from an empty
// tree when it has none or a shallow clone left it out.
func diffRefs(ctx context.Context, repo *git.Repository, refA, refB string) (*object.Patch, error) {
	// Resolve the first revision.
	commitA, err := resolveRefToCommitObject(repo, refA)
	if err != nil {
		return nil, errors.Wrap(err, "resolve ref_a")
	}

	// Order the two sides so the patch reads from the older to the newer.
	var from, to *object.Commit
	switch {
	case refB != "":
		from = commitA
		to, err = resolveRefToCommitObject(repo, refB)
		if err != nil {
			return nil, errors.Wrap(err, "resolve ref_b")
		}
	case len(commitA.ParentHashes) > 0:
		to = commitA
		missing, err := shallowParents(repo)
		if err != nil {
			return nil, err
		}
		if missing[commitA.ParentHashes[0]] {
			break
		}
		from, err = repo.CommitObject(commitA.ParentHashes[0])
		if err != nil {
			return nil, errors.Wrap(err, "parent commit")
		}
	default:
		to = commitA
	}

	// Load the trees, leaving the older one nil for a commit without a parent.
	var fromTree *object.Tree
	if from != nil {
		fromTree, err = from.Tree()
		if err != nil {
			return nil, errors.Wrap(err, "from tree")
		}
	}
	toTree, err := to.Tree()
	if err != nil {
		return nil, errors.Wrap(err, "to tree")
	}

	// Compute the patch between the trees.
	changes, err := object.DiffTreeWithOptions(ctx, fromTree, toTree, object.DefaultDiffTreeOptions)
	if err != nil {
		return nil, errors.Wrap(err, "diff trees")
	}
	patch, err := changes.Patch()
	if err != nil {
		return nil, errors.Wrap(err, "compute patch")
	}
	return patch, nil
}

func boundedDiffPatch(patch string) (string, bool, uint64) {
	// Preserve patches that fit within the response byte limit.
	totalBytes := uint64(len(patch))
	if len(patch) <= maxDiffPatchBytes {
		return patch, false, totalBytes
	}

	// Truncate large patches at a complete line and valid UTF-8 boundary.
	cut := maxDiffPatchBytes
	if idx := strings.LastIndexByte(patch[:maxDiffPatchBytes], '\n'); idx > 0 {
		cut = idx + 1
	}
	for cut > 0 && !utf8.ValidString(patch[:cut]) {
		cut--
	}
	return patch[:cut], true, totalBytes
}

// resolveRefToCommitObject resolves a ref name to a commit object.
func resolveRefToCommitObject(repo *git.Repository, refName string) (*object.Commit, error) {
	// Resolve the revision and load its commit object.
	hash, err := resolveRefToCommit(repo, refName)
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		return nil, errors.Wrap(err, "commit object")
	}
	return commit, nil
}

// errRefNameNotFound reports a full ref name that the repository does not hold.
var errRefNameNotFound = errors.New("ref not found")

// resolveRefNameToCommitObject resolves a revision to its commit object. A
// full ref name (HEAD or refs/...) is read exactly, so errRefNameNotFound means
// the repository holds no such ref, and a failed read stays an error. go-git's
// revision parser reports every failure while resolving a name, including a
// failed storage read, as plumbing.ErrReferenceNotFound, so other revisions go
// through it and never report errRefNameNotFound.
func resolveRefNameToCommitObject(repo *git.Repository, refName string) (*object.Commit, error) {
	// Leave abbreviated revisions to the revision parser.
	name := plumbing.ReferenceName(refName)
	if name != plumbing.HEAD && !strings.HasPrefix(refName, "refs/") {
		return resolveRefToCommitObject(repo, refName)
	}

	// Follow symbolic refs exactly. Only the storer's own not-found is absence.
	ref, err := repo.Reference(name, true)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, errRefNameNotFound
	}
	if err != nil {
		return nil, errors.Wrap(err, "resolve ref "+refName)
	}

	// The ref references the object, so a failure to load the object is a read
	// failure.
	// The block store reports a type mismatch as not found, so try a tag.
	commit, err := repo.CommitObject(ref.Hash())
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		tag, tagErr := repo.TagObject(ref.Hash())
		if tagErr == nil {
			commit, err = tag.Commit()
		}
	}
	if err != nil {
		return nil, errors.Wrap(err, "commit object")
	}
	return commit, nil
}

// tzOffset returns the offset of a time from UTC in seconds.
func tzOffset(ts time.Time) int32 {
	_, offset := ts.Zone()
	return int32(offset) //nolint:gosec // a zone offset is less than a day.
}

// commitToInfo converts a go-git commit to a CommitInfo proto message.
func commitToInfo(c *object.Commit) *s4wave_git.CommitInfo {
	info := &s4wave_git.CommitInfo{
		Hash:            c.Hash.String(),
		Message:         c.Message,
		AuthorName:      c.Author.Name,
		AuthorEmail:     c.Author.Email,
		AuthorTimestamp: c.Author.When.Unix(),
		AuthorTzOffset:  tzOffset(c.Author.When),
		Committer: &s4wave_git.CommitSignature{
			Name:      c.Committer.Name,
			Email:     c.Committer.Email,
			Timestamp: c.Committer.When.Unix(),
			TzOffset:  tzOffset(c.Committer.When),
		},
		TreeHash: c.TreeHash.String(),
	}
	for _, ph := range c.ParentHashes {
		info.ParentHashes = append(info.ParentHashes, ph.String())
	}
	return info
}

// resolveRefToCommit resolves a revision string to a commit hash.
// Supports full/short hashes, branch/tag names, and rev-parse syntax (HEAD~3, master^2, etc).
// Empty string resolves to HEAD.
func resolveRefToCommit(repo *git.Repository, rev string) (plumbing.Hash, error) {
	if rev == "" {
		rev = "HEAD"
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return plumbing.ZeroHash, errors.Wrap(err, "resolve ref "+rev)
	}
	return *hash, nil
}

// resolveRefToTree resolves a ref name, commit hash, or HEAD (if empty) to a tree hash.
func resolveRefToTree(repo *git.Repository, refName string) (plumbing.Hash, error) {
	// Resolve the revision and read its commit tree hash.
	commitHash, err := resolveRefToCommit(repo, refName)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	commit, err := repo.CommitObject(commitHash)
	if err != nil {
		return plumbing.ZeroHash, errors.Wrap(err, "commit object")
	}
	return commit.TreeHash, nil
}

var _ s4wave_git.SRPCGitRepoResourceServiceServer = (*GitRepoResource)(nil)
