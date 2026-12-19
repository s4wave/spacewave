package os_sources_service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_git "github.com/s4wave/spacewave/db/git/unixfs"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

const (
	// sourceKindUnixFS identifies a pinned Space World UnixFS tree object.
	sourceKindUnixFS = "unixfs"
	// sourceKindGitRepo identifies a pinned Space World Git repository commit.
	sourceKindGitRepo = "git-repo"
	// sourceKindGitWorktree identifies a pinned Space World Git worktree object.
	sourceKindGitWorktree = "git-worktree"
	// maxPinnedReadTotalBytes caps total bytes loaded in memory from one pinned Space tree.
	maxPinnedReadTotalBytes = 128 << 20
	// maxPinnedReadFileBytes caps any single metadata or archive file loaded into memory.
	maxPinnedReadFileBytes = 64 << 20
)

// VerifiedSpaceSource holds the verified identity of one pinned Space World
// Git Repo, Git Worktree, or UnixFS object.
type VerifiedSpaceSource struct {
	// ObjectKey is the validated parent Space World object key.
	ObjectKey string
	// Kind is sourceKindUnixFS, sourceKindGitRepo, or sourceKindGitWorktree.
	Kind string
	// CanonicalPin is the verified 40-hex commit SHA or canonical BlockRef string.
	CanonicalPin string
	// Subpath is the optional validated relative subpath inside ObjectKey.
	Subpath string
	// ExpectedSHA256 is the optional pinned SHA-256 hex digest of the target file.
	ExpectedSHA256 string
	// RootRef holds the verified immutable UnixFS root BlockRef (preserving
	// encryption TransformId) when Kind is sourceKindUnixFS.
	RootRef *block.BlockRef
	// RootObjectRef holds the full verified immutable ObjectRef (preserving
	// inline TransformConf and TransformId) when Kind is sourceKindUnixFS.
	RootObjectRef *bucket.ObjectRef
	// WorkdirRef holds the verified Git Worktree UnixfsRef when Kind is sourceKindGitWorktree.
	WorkdirRef *unixfs_world.UnixfsRef
	// WorkdirRootRef holds the verified immutable workdir UnixFS BlockRef when
	// a Git Worktree is pinned by its workdir root ref.
	WorkdirRootRef *block.BlockRef
	// WorkdirObjectRef holds the full verified immutable workdir ObjectRef
	// (preserving inline TransformConf and TransformId) for Git Worktrees.
	WorkdirObjectRef *bucket.ObjectRef
	// RepoObjectKey holds the linked Git repository key when a Git Worktree is
	// pinned by a clean HEAD commit SHA so reads stream the immutable commit tree.
	RepoObjectKey string
}

// ValidateWorkspaceProviderPins verifies every pinned Space World source
// referenced by ws.SystemSources (and workspace board sources when present)
// against parentWS without touching the host filesystem.
func ValidateWorkspaceProviderPins(
	ctx context.Context,
	parentWS world.WorldState,
	ws *os_workspace.SkiffOSWorkspace,
) (*VerifiedWorkspacePins, error) {
	// Validate workspace structure before reading any Space World objects.
	if parentWS == nil || ws == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "parent world state and workspace are required")
	}
	if err := ws.Validate(); err != nil {
		return nil, err
	}
	readKeys := make(map[string]struct{})
	verified := make(map[string]*VerifiedSpaceSource)
	checkInput := func(label string, in *os_workspace.PinnedSpaceInput, required bool) error {
		// Skip empty optional inputs and verify non-empty Space pins against parentWS.
		if in == nil || (strings.TrimSpace(in.GetObjectKey()) == "" && strings.TrimSpace(in.GetPin()) == "") {
			if required {
				return errors.Wrapf(ErrUnpinnedSource, "%s requires a pinned Space input", label)
			}
			return nil
		}
		v, err := VerifyPinnedSpaceInput(ctx, parentWS, in)
		if err != nil {
			return errors.Wrapf(err, "%s", label)
		}
		readKeys[v.ObjectKey] = struct{}{}
		verified[label] = v
		return nil
	}

	// Verify pinned Space inputs for base_root and kernel provider selections.
	sys := ws.GetSystemSources()
	if baseSel := sys.GetBaseRoot(); baseSel.GetProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		req := baseSel.GetProvider().IsExternalDistribution()
		if err := checkInput("base_root:snapshot", baseSel.GetSnapshotInput(), req); err != nil {
			return nil, err
		}
		if err := checkInput("base_root:keyring", baseSel.GetKeyringInput(), req); err != nil {
			return nil, err
		}
	}
	if kernSel := sys.GetKernel(); kernSel.GetProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		req := kernSel.GetProvider().IsExternalDistribution()
		if err := checkInput("kernel:snapshot", kernSel.GetSnapshotInput(), req); err != nil {
			return nil, err
		}
		if err := checkInput("kernel:keyring", kernSel.GetKeyringInput(), req); err != nil {
			return nil, err
		}
	}

	// Verify top-level SkiffOS and Buildroot workspace source pins when present.
	if skKey := strings.TrimSpace(ws.GetSkiffosSourceKey()); skKey != "" {
		in := &os_workspace.PinnedSpaceInput{ObjectKey: skKey, Pin: ws.GetSkiffosRevision()}
		if err := checkInput("board:skiffos", in, true); err != nil {
			return nil, err
		}
	}
	if brKey := strings.TrimSpace(ws.GetBuildrootSourceKey()); brKey != "" {
		in := &os_workspace.PinnedSpaceInput{ObjectKey: brKey, Pin: ws.GetBuildrootRevision()}
		if err := checkInput("board:buildroot", in, true); err != nil {
			return nil, err
		}
	}

	// Fold canonical active SystemSourcesConfig build inputs plus all verified
	// Space object pins so package, flag, kernel-mode, and target-profile edits
	// always produce a distinct ProviderPinsDigest.
	h := sha256.New()
	_, _ = h.Write([]byte("board=" + strings.TrimSpace(ws.GetBoard()) + "\x00"))
	_, _ = h.Write([]byte("board_adapter=" + ws.EffectiveBoardAdapterProvider().String() + "\x00"))
	_, _ = h.Write([]byte("skiffos=" + strings.TrimSpace(ws.GetSkiffosSourceKey()) + "@" + strings.TrimSpace(ws.GetSkiffosRevision()) + "\x00"))
	_, _ = h.Write([]byte("buildroot=" + strings.TrimSpace(ws.GetBuildrootSourceKey()) + "@" + strings.TrimSpace(ws.GetBuildrootRevision()) + "\x00"))
	_, _ = h.Write([]byte("sys_cfg=" + ws.GetSystemSources().ActiveConfigDigest() + "\x00"))

	// Hash every verified Space object pin in deterministic label order.
	labels := make([]string, 0, len(verified))
	for lbl := range verified {
		labels = append(labels, lbl)
	}
	slices.Sort(labels)
	for _, lbl := range labels {
		v := verified[lbl]
		_, _ = h.Write([]byte(lbl + "|" + v.ObjectKey + "|" + v.Kind + "|" + v.CanonicalPin + "|" + v.Subpath + "|" + v.ExpectedSHA256 + "\x00"))
	}
	return &VerifiedWorkspacePins{
		ReadInputKeys: readKeys,
		PinsDigest:    hex.EncodeToString(h.Sum(nil)),
		Sources:       verified,
	}, nil
}

// VerifyPinnedSpaceInput validates in against parentWS, refusing host paths,
// missing pins, unknown Space objects, unsupported object types, and pin drift.
func VerifyPinnedSpaceInput(
	ctx context.Context,
	parentWS world.WorldState,
	in *os_workspace.PinnedSpaceInput,
) (*VerifiedSpaceSource, error) {
	// Reject nil, host paths, missing pins, and escaping subpaths before World lookup.
	if parentWS == nil || in == nil {
		return nil, errors.Wrap(ErrUnpinnedSource, "pinned Space input is required")
	}
	cleanKey, err := ValidateWorldObjectKey(in.GetObjectKey())
	if err != nil {
		return nil, err
	}
	pin := strings.TrimSpace(in.GetPin())
	if pin == "" {
		return nil, errors.Wrapf(ErrUnpinnedSource, "object %q", cleanKey)
	}
	if err := os_workspace.ValidateRelativeSubpath(in.GetSubpath()); err != nil {
		return nil, errors.Wrap(ErrHostPathDenied, err.Error())
	}

	// Look up the object and its type/root ref in parentWS, releasing its handle before return.
	obj, exists, err := parentWS.GetObject(ctx, cleanKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup Space object %q", cleanKey)
	}
	if !exists || obj == nil {
		return nil, errors.Wrapf(ErrSourceNotFound, "%q", cleanKey)
	}
	objType, typeErr := world_types.GetObjectType(ctx, parentWS, cleanKey)
	if typeErr != nil {
		return nil, errors.Wrapf(typeErr, "read type for %q", cleanKey)
	}
	rootRef, _, rootErr := obj.GetRootRef(ctx)
	if rootErr != nil {
		return nil, errors.Wrapf(rootErr, "read root ref for %q", cleanKey)
	}

	// Verify the immutable pin according to the Space World object type.
	sub := strings.TrimSpace(in.GetSubpath())
	expSHA := strings.ToLower(strings.TrimSpace(in.GetExpectedSha256()))
	switch {
	case objType == git_world.GitRepoTypeID:
		normPin, err := verifyGitRepoCommitPin(ctx, parentWS, cleanKey, pin)
		if err != nil {
			return nil, err
		}
		return &VerifiedSpaceSource{
			ObjectKey:      cleanKey,
			Kind:           sourceKindGitRepo,
			CanonicalPin:   normPin,
			Subpath:        sub,
			ExpectedSHA256: expSHA,
		}, nil
	case objType == git_world.WorktreeTypeID:
		normPin, workdirRef, workdirObjRef, repoKey, err := verifyGitWorktreePin(ctx, parentWS, cleanKey, pin)
		if err != nil {
			return nil, err
		}
		return &VerifiedSpaceSource{
			ObjectKey:        cleanKey,
			Kind:             sourceKindGitWorktree,
			CanonicalPin:     normPin,
			Subpath:          sub,
			ExpectedSHA256:   expSHA,
			WorkdirRef:       workdirRef,
			WorkdirRootRef:   workdirObjRef.GetRootRef().CloneVT(),
			WorkdirObjectRef: workdirObjRef,
			RepoObjectKey:    repoKey,
		}, nil
	case isUnixFSObjectType(objType):
		canonical, ref, err := verifyUnixFSSourcePin(cleanKey, pin, rootRef)
		if err != nil {
			return nil, err
		}
		return &VerifiedSpaceSource{
			ObjectKey:      cleanKey,
			Kind:           sourceKindUnixFS,
			CanonicalPin:   canonical,
			Subpath:        sub,
			ExpectedSHA256: expSHA,
			RootRef:        ref,
			RootObjectRef:  rootRef.Clone(),
		}, nil
	default:
		return nil, errors.Wrapf(ErrUnsupportedSource, "%q has type %q", cleanKey, objType)
	}
}

// ReadPinnedSourceFiles reads all regular files under src (or its optional
// Subpath) strictly from parentWS into a clean relative-path byte map with
// bounded size limits and zero host filesystem access.
func ReadPinnedSourceFiles(
	ctx context.Context,
	parentWS world.WorldState,
	src *VerifiedSpaceSource,
) (map[string][]byte, error) {
	// Require a verified Space source descriptor and parent WorldState.
	if parentWS == nil || src == nil {
		return nil, errors.Wrap(ErrUnpinnedSource, "verified Space source is required")
	}

	// Dispatch by verified Space object kind without ever touching host disk.
	switch src.Kind {
	case sourceKindUnixFS:
		return readUnixFSObjectRefFiles(ctx, parentWS, src.ObjectKey, src.RootObjectRef, src.RootRef, src.Subpath, src.ExpectedSHA256)
	case sourceKindGitRepo:
		return readGitRepoSourceFiles(ctx, parentWS, src.ObjectKey, src.CanonicalPin, src.Subpath, src.ExpectedSHA256)
	case sourceKindGitWorktree:
		if strings.TrimSpace(src.RepoObjectKey) != "" {
			return readGitRepoSourceFiles(ctx, parentWS, src.RepoObjectKey, src.CanonicalPin, src.Subpath, src.ExpectedSHA256)
		}
		return readUnixFSObjectRefFiles(ctx, parentWS, src.ObjectKey, src.WorkdirObjectRef, src.WorkdirRootRef, src.Subpath, src.ExpectedSHA256)
	default:
		return nil, errors.Wrapf(ErrUnsupportedSource, "kind %q", src.Kind)
	}
}

// readUnixFSObjectRefFiles reads regular files strictly from the verified
// immutable UnixFS ObjectRef/BlockRef (never re-resolving a mutable ObjectKey)
// while preserving both inline TransformConf and BlockRef.TransformId.
func readUnixFSObjectRefFiles(
	ctx context.Context,
	parentWS world.WorldState,
	label string,
	objRef *bucket.ObjectRef,
	rootRef *block.BlockRef,
	subpath string,
	expectedSHA string,
) (map[string][]byte, error) {
	// Fail closed if both the verified ObjectRef and immutable BlockRef are absent.
	if (objRef == nil || objRef.GetRootRef().GetEmpty()) && (rootRef == nil || rootRef.GetEmpty()) {
		return nil, errors.Wrapf(ErrUnpinnedSource, "unixfs source %q requires verified immutable root ref", label)
	}
	var files map[string][]byte
	err := parentWS.AccessWorldState(ctx, objRef, func(cs *bucket_lookup.Cursor) error {
		// Open a read-only UnixFS handle over the immutable ref and collect files.
		treeCS := cs.Clone()
		if objRef == nil || objRef.GetRootRef().GetEmpty() {
			treeCS.SetRootRef(rootRef)
		}
		rfs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCS, nil)
		defer rfs.Release()
		handle, herr := unixfs.NewFSHandle(rfs)
		if herr != nil {
			return herr
		}
		defer handle.Release()

		// Collect bounded files strictly under subpath without touching host disk.
		var cerr error
		files, cerr = collectBoundedFiles(unixfs_iofs.NewFS(ctx, handle), subpath, expectedSHA)
		return cerr
	})
	if err != nil {
		return nil, errors.Wrapf(err, "read pinned unixfs source %q", label)
	}
	return files, nil
}

// readGitRepoSourceFiles reads regular files from a verified Git commit tree in parentWS.
func readGitRepoSourceFiles(
	ctx context.Context,
	parentWS world.WorldState,
	repoKey string,
	commitSHA string,
	subpath string,
	expectedSHA string,
) (map[string][]byte, error) {
	// Open the Space Git Repo read-only and walk commitSHA's tree.
	var files map[string][]byte
	_, _, err := git_world.AccessWorldObjectRepo(ctx, parentWS, repoKey, false, nil, nil, nil, func(repo *git.Repository) error {
		// Load the verified commit and its root Git tree.
		commit, cerr := repo.CommitObject(plumbing.NewHash(commitSHA))
		if cerr != nil {
			return errors.Wrapf(ErrSourcePinMismatch, "commit %s not found: %v", commitSHA, cerr)
		}
		tree, terr := commit.Tree()
		if terr != nil {
			return errors.Wrapf(terr, "load git tree for %s", commitSHA)
		}

		// Wrap the Git tree in a read-only UnixFS handle and collect bounded files.
		gitFS := unixfs_git.NewGitFSCursor(repo.Storer, tree, "")
		handle, herr := unixfs.NewFSHandle(gitFS)
		if herr != nil {
			gitFS.Release()
			return errors.Wrap(herr, "open git tree handle")
		}
		defer handle.Release()
		var rerr error
		files, rerr = collectBoundedFiles(unixfs_iofs.NewFS(ctx, handle), subpath, expectedSHA)
		return rerr
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// collectBoundedFiles walks fsys under subpath (file or directory) with hard
// per-file and cumulative byte limits and verifies expectedSHA when targeting
// a single file.
func collectBoundedFiles(fsys fs.FS, subpath, expectedSHA string) (map[string][]byte, error) {
	// Determine root path to walk (default ".").
	root := "."
	if clean := strings.TrimSpace(subpath); clean != "" {
		root = path.Clean(clean)
	}
	info, err := fs.Stat(fsys, root)
	if err != nil {
		return nil, errors.Wrapf(ErrSourceNotFound, "subpath %q: %v", root, err)
	}
	if !info.IsDir() {
		data, rerr := readBoundedFile(fsys, root)
		if rerr != nil {
			return nil, rerr
		}
		if expectedSHA != "" {
			if _, err := os_sources.VerifyDigestSHA256(root, data, expectedSHA); err != nil {
				return nil, err
			}
		}
		return map[string][]byte{path.Base(root): data}, nil
	}
	if strings.TrimSpace(expectedSHA) != "" {
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "expected_sha256 %q is only valid for a single file, not directory %q", expectedSHA, root)
	}

	// Walk regular files beneath root enforcing cumulative byte limits.
	out := make(map[string][]byte)
	var total int64
	err = fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, werr error) error {
		// Skip directories and symlinks while enforcing per-file and cumulative byte limits.
		if werr != nil {
			return werr
		}
		if d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		data, rerr := readBoundedFile(fsys, p)
		if rerr != nil {
			return rerr
		}
		total += int64(len(data))
		if total > maxPinnedReadTotalBytes {
			return errors.Wrapf(os_sources.ErrArtifactTooLarge, "pinned source exceeds %d bytes", maxPinnedReadTotalBytes)
		}

		// Store file bytes keyed by clean path relative to root.
		rel := p
		if root != "." {
			rel = strings.TrimPrefix(p, root+"/")
		}
		out[strings.TrimPrefix(rel, "./")] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readBoundedFile reads a single file from fsys up to maxPinnedReadFileBytes.
func readBoundedFile(fsys fs.FS, relPath string) ([]byte, error) {
	// Open relPath and read up to maxPinnedReadFileBytes+1 to detect overflows.
	f, err := fsys.Open(relPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxPinnedReadFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxPinnedReadFileBytes {
		return nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "file %q exceeds %d bytes", relPath, maxPinnedReadFileBytes)
	}
	return data, nil
}

// verifyUnixFSSourcePin verifies that rootRef matches pin for a Space UnixFS object.
func verifyUnixFSSourcePin(
	key string,
	pin string,
	rootRef *bucket.ObjectRef,
) (string, *block.BlockRef, error) {
	ref := rootRef.GetRootRef()
	canonical, matched := matchBlockRefPin(pin, ref)
	if !matched {
		return "", nil, errors.Wrapf(
			ErrSourcePinMismatch,
			"unixfs source %q root %q does not match pin %q",
			key,
			ref.MarshalString(),
			pin,
		)
	}
	return canonical, ref.CloneVT(), nil
}

// verifyGitRepoCommitPin confirms that a 40-char commit SHA exists inside repoKey.
func verifyGitRepoCommitPin(ctx context.Context, parentWS world.WorldState, key, pin string) (string, error) {
	// Enforce 40-char lowercase hex commit SHA syntax before opening repoKey.
	normPin := strings.ToLower(strings.TrimSpace(pin))
	if !isHexSHA40(normPin) {
		return "", errors.Wrapf(ErrSourcePinMismatch, "git repo %q pin %q must be a 40-char commit SHA", key, pin)
	}

	// Verify commit normPin exists inside the Space Git repository.
	_, _, err := git_world.AccessWorldObjectRepo(ctx, parentWS, key, false, nil, nil, nil, func(repo *git.Repository) error {
		commit, cerr := repo.CommitObject(plumbing.NewHash(normPin))
		if cerr != nil {
			return errors.Wrapf(ErrSourcePinMismatch, "commit %s not found in repo %q: %v", normPin, key, cerr)
		}
		if commit.Hash.String() != normPin {
			return errors.Wrapf(ErrSourcePinMismatch, "commit hash %s != %s", commit.Hash.String(), normPin)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return normPin, nil
}

// verifyGitWorktreePin verifies a Space Git Worktree's clean HEAD commit SHA
// or immutable workdir root BlockRef against pin, returning the immutable
// workdir BlockRef (with encryption TransformId) or linked repo object key.
func verifyGitWorktreePin(
	ctx context.Context,
	parentWS world.WorldState,
	key string,
	pin string,
) (string, *unixfs_world.UnixfsRef, *bucket.ObjectRef, string, error) {
	// Look up optional linked repo key and resolve HEAD (detached or symbolic branch).
	repoKey, _ := lookupWorktreeRepoKey(ctx, parentWS, key)
	headHash := ""
	if repoKey != "" {
		if headRef, herr := git_world.LookupWorktreeHead(ctx, parentWS, key, repoKey); herr == nil && headRef != nil {
			headHash = strings.ToLower(headRef.Hash().String())
		}
	}
	if headHash == "" {
		_, _, err := git_world.AccessWorldObjectWorktree(ctx, parentWS, key, false, nil, func(_ *block.Cursor, wt *git_world.Worktree) error {
			if raw := wt.GetHeadRefStore().GetHeadRef().GetHash().GetHash(); len(raw) > 0 {
				headHash = strings.ToLower(hex.EncodeToString(raw))
			}
			return nil
		})
		if err != nil {
			return "", nil, nil, "", errors.Wrapf(err, "access git worktree %q", key)
		}
	}
	workdirRef, err := git_world.WorktreeLookupWorkdirRef(ctx, parentWS, key)
	if err != nil {
		return "", nil, nil, "", errors.Wrapf(err, "lookup workdir ref for %q", key)
	}
	if workdirRef == nil || strings.TrimSpace(workdirRef.GetObjectKey()) == "" {
		return "", nil, nil, "", errors.Wrapf(ErrSourcePinMismatch, "worktree %q has no checked-out workdir", key)
	}

	// Read the workdir object's transform-complete root BlockRef and release its handle.
	workdirObj, exists, err := parentWS.GetObject(ctx, workdirRef.GetObjectKey())
	defer world.ReleaseObjectState(workdirObj)
	if err != nil {
		return "", nil, nil, "", errors.Wrapf(err, "lookup workdir object %q", workdirRef.GetObjectKey())
	}
	if !exists || workdirObj == nil {
		return "", nil, nil, "", errors.Wrapf(ErrSourcePinMismatch, "workdir object %q missing", workdirRef.GetObjectKey())
	}
	workdirRootRef, _, rootErr := workdirObj.GetRootRef(ctx)
	if rootErr != nil {
		return "", nil, nil, "", errors.Wrapf(rootErr, "read workdir root ref %q", workdirRef.GetObjectKey())
	}
	objClone := workdirRootRef.Clone()
	rootClone := objClone.GetRootRef()

	// Match immutable workdir root ref pins directly, or require a clean worktree for HEAD SHA pins.
	trimmed := strings.TrimSpace(pin)
	if canonical, ok := matchBlockRefPin(trimmed, rootClone); ok {
		return canonical, workdirRef, objClone, "", nil
	}
	if headHash != "" && strings.EqualFold(trimmed, headHash) {
		repoKey, cerr := verifyCleanWorktreeCommit(ctx, parentWS, key, headHash)
		if cerr != nil {
			return "", nil, nil, "", cerr
		}
		return headHash, workdirRef, objClone, repoKey, nil
	}
	return "", nil, nil, "", errors.Wrapf(
		ErrSourcePinMismatch,
		"worktree %q head=%q workdir=%q does not match pin %q",
		key,
		headHash,
		rootClone.MarshalString(),
		pin,
	)
}

// verifyCleanWorktreeCommit resolves the Git repository linked to worktreeKey,
// checks that the checked-out worktree has zero uncommitted edits, and verifies
// headHash exists as a commit in that repository.
func verifyCleanWorktreeCommit(
	ctx context.Context,
	parentWS world.WorldState,
	worktreeKey string,
	headHash string,
) (string, error) {
	// Look up the Git repository linked to worktreeKey via GitRepoPred.
	repoKey, err := lookupWorktreeRepoKey(ctx, parentWS, worktreeKey)
	if err != nil {
		return "", errors.Wrapf(ErrSourcePinMismatch, "worktree %q has no linked git repository for commit pin %s: %v", worktreeKey, headHash, err)
	}

	// Verify the commit exists and the worktree has no dirty or untracked changes.
	err = git_world.AccessWorldObjectRepoWithWorktree(
		ctx, nil, parentWS, repoKey, worktreeKey, time.Time{}, false, "",
		func(repo *git.Repository, _ billy.Filesystem) error {
			// Confirm headHash exists and the checked-out worktree has zero dirty files.
			if _, cerr := repo.CommitObject(plumbing.NewHash(headHash)); cerr != nil {
				return errors.Wrapf(ErrSourcePinMismatch, "commit %s not found in worktree repo %q: %v", headHash, repoKey, cerr)
			}
			wt, werr := repo.Worktree()
			if werr != nil {
				return errors.Wrapf(ErrSourcePinMismatch, "open worktree %q status: %v", worktreeKey, werr)
			}
			st, serr := wt.Status()
			if serr != nil {
				return errors.Wrapf(ErrSourcePinMismatch, "inspect worktree %q status: %v", worktreeKey, serr)
			}
			if !st.IsClean() {
				return errors.Wrapf(ErrSourcePinMismatch, "worktree %q has uncommitted changes and does not match commit pin %s", worktreeKey, headHash)
			}
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	return repoKey, nil
}

// lookupWorktreeRepoKey resolves the Space Git Repo object key linked to worktreeKey.
func lookupWorktreeRepoKey(ctx context.Context, parentWS world.WorldState, worktreeKey string) (string, error) {
	// Query the git/repo graph quad attached to worktreeKey.
	gqs, err := parentWS.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(worktreeKey, git_world.GitRepoPred, "", ""), 1)
	if err != nil || len(gqs) == 0 {
		return "", errors.New("missing git/repo quad")
	}
	repoKey, err := world.GraphValueToKey(gqs[0].GetObj())
	if err != nil || strings.TrimSpace(repoKey) == "" {
		return "", errors.New("invalid git/repo quad target")
	}
	return repoKey, nil
}

// matchBlockRefPin checks whether pin matches ref's canonical string or hex hash digest.
func matchBlockRefPin(pin string, ref *block.BlockRef) (string, bool) {
	// Match canonical BlockRef string first, then raw hex digest.
	trimmed := strings.TrimSpace(pin)
	if trimmed == "" || ref == nil || ref.GetEmpty() {
		return "", false
	}
	canonical := ref.MarshalString()
	if trimmed == canonical {
		return canonical, true
	}
	if digest := hex.EncodeToString(ref.GetHash().MarshalDigest()); digest != "" && strings.EqualFold(trimmed, digest) {
		return canonical, true
	}
	return "", false
}

// isUnixFSObjectType reports whether objType is a Space World UnixFS tree type.
func isUnixFSObjectType(objType string) bool {
	return objType == unixfs_block.FSNodeTypeID || objType == unixfs_block.FSObjectTypeID
}

// isHexSHA40 reports whether s is a 40-character lowercase hex commit SHA.
func isHexSHA40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
