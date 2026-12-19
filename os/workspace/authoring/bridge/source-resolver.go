package os_workspace_authoring_bridge

import (
	"context"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	unixfs_git "github.com/s4wave/spacewave/db/git/unixfs"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	"github.com/sirupsen/logrus"
)

const (
	// sourceKindGit identifies a verified Git Repo or Worktree source checkout.
	sourceKindGit = "git"
	// sourceKindUnixFS identifies a verified UnixFS directory source checkout.
	sourceKindUnixFS = "unixfs"
	// pinMarkerFile records the verified pin beside a staged read-only tree.
	pinMarkerFile = ".s4wave-verified-pin"
	// maxSymlinkHops bounds chained symlink resolution to match OS SYMLOOP_MAX.
	maxSymlinkHops = 40
)

// WorldSourceResolver resolves and verifies pinned Git Repo, Git Worktree, and
// UnixFS directory objects from one Space World into a server-owned read-only
// staging directory.
type WorldSourceResolver struct {
	// le logs checkout and pin verification diagnostics.
	le *logrus.Entry
	// ws reads objects strictly from this Space's World.
	ws world.WorldState
	// stagingRoot holds server-owned content-addressed read-only checkouts.
	stagingRoot string
	// mu serializes concurrent checkouts of the same pinned source.
	mu sync.Mutex
}

// NewWorldSourceResolver constructs a WorldSourceResolver scoped to ws.
func NewWorldSourceResolver(le *logrus.Entry, ws world.WorldState, stagingRoot string) *WorldSourceResolver {
	return &WorldSourceResolver{
		le:          le,
		ws:          ws,
		stagingRoot: stagingRoot,
	}
}

// ResolveAndStage verifies ref against this Space's World and checks out the
// immutable tree into a server-owned read-only staging directory.
func (r *WorldSourceResolver) ResolveAndStage(ctx context.Context, ref SourceRef) (*ResolvedSource, error) {
	// Validate resolver prerequisites and World object key before touching storage.
	if r == nil || r.ws == nil {
		return nil, errors.New("authoring bridge: Space World state is required")
	}
	if strings.TrimSpace(r.stagingRoot) == "" {
		return nil, errors.New("authoring bridge: staging root is required")
	}
	key, err := ValidateWorldObjectKey(ref.ObjectKey)
	if err != nil {
		return nil, err
	}
	pin := strings.TrimSpace(ref.Pin)
	if pin == "" {
		return nil, errors.Wrapf(ErrUnpinnedSource, "source %q", key)
	}
	if !isCleanPinToken(pin) {
		return nil, errors.Wrapf(ErrSourcePinMismatch, "malformed source pin %q for %q", pin, key)
	}

	// Look up the object and its type in this Space World, releasing the handle.
	objState, exists, err := r.ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup source object %q", key)
	}
	if !exists || objState == nil {
		return nil, errors.Wrapf(ErrSourceNotFound, "%s", key)
	}
	rootRef, _, rootErr := objState.GetRootRef(ctx)
	if rootErr != nil {
		return nil, errors.Wrapf(rootErr, "read root ref for %q", key)
	}
	objType, err := world_types.GetObjectType(ctx, r.ws, key)
	if err != nil {
		return nil, errors.Wrapf(err, "read object type for %q", key)
	}

	// Dispatch by Space World object type and enforce exact pin verification.
	switch {
	case objType == git_world.GitRepoTypeID:
		return r.resolveGitRepo(ctx, key, pin)
	case objType == git_world.WorktreeTypeID:
		return r.resolveGitWorktree(ctx, key, pin)
	case isUnixFSObjectType(objType):
		return r.resolveUnixFS(ctx, key, pin, objType, rootRef)
	default:
		return nil, errors.Wrapf(ErrUnsupportedSourceType, "object %q has type %q", key, objType)
	}
}

// resolveGitRepo verifies an exact 40-char commit SHA inside THIS Space's Git
// Repo object BEFORE reusing any cached checkout, then stages its immutable tree.
func (r *WorldSourceResolver) resolveGitRepo(ctx context.Context, key, pin string) (*ResolvedSource, error) {
	// Require a full lowercase hex commit SHA so mutable branch names are refused.
	normPin := strings.ToLower(strings.TrimSpace(pin))
	if !isHexCommitSHA(normPin) {
		return nil, errors.Wrapf(ErrUnpinnedSource, "git repo %q requires 40-char commit SHA, got %q", key, pin)
	}

	// Always verify the pinned commit exists in THIS Space's repo object before
	// checking or reusing any staged cache directory (prevents cross-Space cache theft).
	baseDir := filepath.Join(r.stagingRoot, "git-"+normPin)
	srcDir := filepath.Join(baseDir, "src")
	var stageErr error
	_, _, accessErr := git_world.AccessWorldObjectRepo(ctx, r.ws, key, false, nil, nil, nil, func(repo *git.Repository) error {
		// Verify the pinned commit object exists in THIS Space's repo before touching cache.
		commit, cerr := repo.CommitObject(plumbing.NewHash(normPin))
		if cerr != nil {
			stageErr = errors.Wrapf(ErrSourcePinMismatch, "commit %s not found in repo %q: %v", normPin, key, cerr)
			return nil
		}
		if commit.Hash.String() != normPin {
			stageErr = errors.Wrapf(ErrSourcePinMismatch, "commit hash %s != %s", commit.Hash.String(), normPin)
			return nil
		}

		// Reuse a verified Space-local checkout or materialize the verified commit tree.
		r.mu.Lock()
		defer r.mu.Unlock()
		if isVerifiedStage(baseDir, srcDir, normPin) {
			return nil
		}
		stageErr = stageGitCommitTree(ctx, repo, commit, normPin, baseDir, srcDir)
		return nil
	})
	if accessErr != nil {
		return nil, errors.Wrapf(accessErr, "access git repo %q", key)
	}
	if stageErr != nil {
		return nil, stageErr
	}
	return &ResolvedSource{
		ObjectKey: key,
		Pin:       normPin,
		Kind:      sourceKindGit,
		StageDir:  srcDir,
	}, nil
}

// stageGitCommitTree checks out a verified Git commit's root tree atomically
// into srcDir through production source projection.
func stageGitCommitTree(
	ctx context.Context,
	repo *git.Repository,
	commit *object.Commit,
	normPin string,
	baseDir string,
	srcDir string,
) error {
	// Load the commit's root tree and project it atomically into staging.
	tree, terr := commit.Tree()
	if terr != nil {
		return errors.Wrapf(terr, "load tree for commit %s", normPin)
	}
	gitFS := unixfs_git.NewGitFSCursor(repo.Storer, tree, "")
	handle, herr := unixfs.NewFSHandle(gitFS)
	if herr != nil {
		gitFS.Release()
		return errors.Wrap(herr, "open git tree handle")
	}
	defer handle.Release()
	return stageHandleAtomically(ctx, baseDir, srcDir, normPin, handle)
}

// resolveGitWorktree verifies a Space Git Worktree strictly by its immutable
// workdir UnixFS root BlockRef (never by mutable HEAD commit SHA) and stages
// its verified workdir tree read-only.
func (r *WorldSourceResolver) resolveGitWorktree(ctx context.Context, key, pin string) (*ResolvedSource, error) {
	// Look up the Worktree's checked-out UnixFS workdir ref.
	workdirRef, err := git_world.WorktreeLookupWorkdirRef(ctx, r.ws, key)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup workdir ref for %q", key)
	}
	if workdirRef == nil || strings.TrimSpace(workdirRef.GetObjectKey()) == "" {
		return nil, errors.Wrapf(ErrSourceNotFound, "worktree %q has no checked-out workdir", key)
	}
	if _, perr := validateBlockRefPin(pin); perr != nil {
		return nil, errors.Wrapf(perr, "worktree %q", key)
	}
	workdirKey, err := ValidateWorldObjectKey(workdirRef.GetObjectKey())
	if err != nil {
		return nil, errors.Wrapf(err, "worktree %q workdir key", key)
	}

	// Enforce content-addressed UnixFS workdir type before reading its root ref or cache.
	fsType := workdirRef.GetFsType()
	if fsType == 0 {
		typeID, terr := world_types.GetObjectType(ctx, r.ws, workdirKey)
		if terr != nil {
			return nil, errors.Wrapf(terr, "read workdir object type %q", workdirKey)
		}
		fsType, terr = unixfs_world.TypeIDToFSType(typeID)
		if terr != nil {
			return nil, errors.Wrapf(ErrUnsupportedSourceType, "worktree workdir type %q: %v", typeID, terr)
		}
	}
	if fsType != unixfs_world.FSType_FSType_FS_NODE {
		return nil, errors.Wrapf(ErrUnsupportedSourceType, "worktree workdir %q has unsupported fs type %s", workdirKey, fsType.String())
	}

	// Read the workdir object's immutable root BlockRef from this Space World.
	workdirObj, exists, err := r.ws.GetObject(ctx, workdirKey)
	defer world.ReleaseObjectState(workdirObj)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup workdir object %q", workdirKey)
	}
	if !exists || workdirObj == nil {
		return nil, errors.Wrapf(ErrSourceNotFound, "workdir object %q missing", workdirKey)
	}
	workdirRootRef, _, rootErr := workdirObj.GetRootRef(ctx)
	if rootErr != nil {
		return nil, errors.Wrapf(rootErr, "read workdir root ref %q", workdirKey)
	}
	if workdirRootRef == nil || workdirRootRef.GetRootRef().GetEmpty() {
		return nil, errors.Wrapf(ErrSourceNotFound, "worktree %q workdir %q has empty root", key, workdirKey)
	}

	// Pin strictly against the immutable workdir UnixFS BlockRef, refusing HEAD commit SHAs.
	canonicalPin, matched := matchBlockRefPin(pin, workdirRootRef.GetRootRef())
	if !matched {
		return nil, errors.Wrapf(
			ErrSourcePinMismatch,
			"worktree %q workdir root %q does not match pin %q (Git worktrees must pin the immutable workdir root ref)",
			key, workdirRootRef.GetRootRef().MarshalString(), pin,
		)
	}

	// Reuse a verified Space-local checkout keyed by the immutable workdir root ref.
	r.mu.Lock()
	defer r.mu.Unlock()
	baseDir := filepath.Join(r.stagingRoot, "wt-"+os_kconfig.DigestString(canonicalPin))
	srcDir := filepath.Join(baseDir, "src")
	if isVerifiedStage(baseDir, srcDir, canonicalPin) {
		return &ResolvedSource{
			ObjectKey: key,
			Pin:       canonicalPin,
			Kind:      sourceKindGit,
			StageDir:  srcDir,
		}, nil
	}

	// Validate any optional workdir path prefix before staging.
	var prefixPath []string
	if refPath := workdirRef.GetPath(); len(refPath.GetNodes()) > 0 {
		if verr := refPath.Validate(true, true); verr != nil {
			return nil, errors.Wrapf(verr, "validate workdir path for %q", key)
		}
		prefixPath = refPath.GetNodes()
	}

	// Stage the verified immutable workdir root ref atomically into read-only storage.
	handle, releaseHandle, err := openPinnedUnixFSHandle(ctx, r.ws, workdirRootRef, prefixPath)
	if err != nil {
		return nil, errors.Wrapf(err, "open pinned worktree workdir %q", workdirRef.GetObjectKey())
	}
	defer releaseHandle()
	if err := stageHandleAtomically(ctx, baseDir, srcDir, canonicalPin, handle); err != nil {
		return nil, err
	}
	return &ResolvedSource{
		ObjectKey: key,
		Pin:       canonicalPin,
		Kind:      sourceKindGit,
		StageDir:  srcDir,
	}, nil
}

// resolveUnixFS verifies a Space UnixFS object's root BlockRef against pin and
// checks out its immutable tree into a server-owned read-only staging directory.
func (r *WorldSourceResolver) resolveUnixFS(
	ctx context.Context,
	key string,
	pin string,
	objType string,
	rootRef *bucket.ObjectRef,
) (*ResolvedSource, error) {
	// Verify the Space UnixFS root BlockRef matches the requested pin.
	if _, perr := validateBlockRefPin(pin); perr != nil {
		return nil, errors.Wrapf(perr, "unixfs %q", key)
	}
	if rootRef == nil || rootRef.GetRootRef().GetEmpty() {
		return nil, errors.Wrapf(ErrSourceNotFound, "unixfs object %q has empty root", key)
	}
	canonicalPin, matched := matchBlockRefPin(pin, rootRef.GetRootRef())
	if !matched {
		return nil, errors.Wrapf(ErrSourcePinMismatch, "unixfs %q root %q does not match pin %q", key, rootRef.GetRootRef().MarshalString(), pin)
	}

	// Reuse a verified cached checkout or stage the UnixFS tree atomically.
	r.mu.Lock()
	defer r.mu.Unlock()
	baseDir := filepath.Join(r.stagingRoot, "unixfs-"+os_kconfig.DigestString(canonicalPin))
	srcDir := filepath.Join(baseDir, "src")
	if isVerifiedStage(baseDir, srcDir, canonicalPin) {
		return &ResolvedSource{
			ObjectKey: key,
			Pin:       canonicalPin,
			Kind:      sourceKindUnixFS,
			StageDir:  srcDir,
		}, nil
	}

	// Open the verified immutable UnixFS root BlockRef directly and check it out safely.
	fsType, err := unixfs_world.TypeIDToFSType(objType)
	if err != nil || fsType != unixfs_world.FSType_FSType_FS_NODE {
		return nil, errors.Wrapf(ErrUnsupportedSourceType, "unixfs type %q", objType)
	}
	handle, releaseHandle, err := openPinnedUnixFSHandle(ctx, r.ws, rootRef, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "open pinned unixfs handle for %q", key)
	}
	defer releaseHandle()
	if err := stageHandleAtomically(ctx, baseDir, srcDir, canonicalPin, handle); err != nil {
		return nil, err
	}
	return &ResolvedSource{
		ObjectKey: key,
		Pin:       canonicalPin,
		Kind:      sourceKindUnixFS,
		StageDir:  srcDir,
	}, nil
}

// stageHandleAtomically checks out handle into a temporary sibling directory,
// verifies no symlink escapes the root, and atomically publishes srcDir with
// its pin marker.
func stageHandleAtomically(
	ctx context.Context,
	baseDir string,
	srcDir string,
	canonicalPin string,
	handle *unixfs.FSHandle,
) error {
	// Create baseDir and check out handle into a private temporary sibling dir.
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return errors.Wrap(err, "create staging base dir")
	}
	tmpDir, err := os.MkdirTemp(baseDir, "stage-*")
	if err != nil {
		return errors.Wrap(err, "create staging temp dir")
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	if err := projectUnixFSHandle(ctx, handle, tmpDir); err != nil {
		return err
	}

	// Replace any stale staging copy atomically and stamp the verified pin marker.
	if err := os.RemoveAll(srcDir); err != nil {
		return errors.Wrap(err, "clear previous stage dir")
	}
	if err := os.Rename(tmpDir, srcDir); err != nil {
		return errors.Wrap(err, "publish staged source dir")
	}
	cleanupTmp = false
	markerPath := filepath.Join(baseDir, pinMarkerFile)
	if err := os.WriteFile(markerPath, []byte(canonicalPin+"\n"), 0o600); err != nil {
		return errors.Wrap(err, "write verified pin marker")
	}
	return nil
}

// openPinnedUnixFSHandle opens a read-only UnixFS handle directly over the
// verified immutable ObjectRef without re-reading the live World object key,
// eliminating TOCTOU races between pin verification and checkout.
func openPinnedUnixFSHandle(
	ctx context.Context,
	ws world.WorldState,
	objRef *bucket.ObjectRef,
	prefixPath []string,
) (*unixfs.FSHandle, func(), error) {
	// Open World storage and follow the verified immutable ObjectRef directly.
	stage, err := world.OpenWorldStorage(ctx, ws)
	if err != nil {
		return nil, nil, err
	}
	rootCursor, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		stage.Release()
		return nil, nil, err
	}
	locCursor, err := rootCursor.FollowRef(ctx, objRef)
	if err != nil {
		rootCursor.Release()
		stage.Release()
		return nil, nil, err
	}

	// Build a read-only block filesystem strictly over the pinned immutable root.
	nfs := unixfs_block_fs.NewFS(ctx, 0, locCursor, nil)
	handle, err := unixfs.NewFSHandleWithPrefix(ctx, nfs, prefixPath, false, time.Time{})
	if err != nil {
		nfs.Release()
		rootCursor.Release()
		stage.Release()
		return nil, nil, err
	}
	release := func() {
		handle.Release()
		nfs.Release()
		rootCursor.Release()
		stage.Release()
	}
	return handle, release, nil
}

// validateNoEscapingSymlinks walks root and rejects any absolute symlink,
// symlink loop, or chained relative symlink whose resolution escapes root.
func validateNoEscapingSymlinks(root string) error {
	// Canonicalize root before walking so component-wise Lstat stays consistent.
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return err
	}
	realRoot = filepath.Clean(realRoot)
	return filepath.WalkDir(realRoot, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.Type()&fs.ModeSymlink == 0 {
			return walkErr
		}
		return checkSymlinkWithinRoot(realRoot, curr)
	})
}

// checkSymlinkWithinRoot rejects an absolute symlink, symlink loop, or chained
// relative symlink whose component-by-component resolution escapes absRoot.
func checkSymlinkWithinRoot(absRoot, linkPath string) error {
	// Read the link target and reject absolute symlink paths immediately.
	target, err := os.Readlink(linkPath)
	if err != nil {
		return errors.Wrapf(ErrSymlinkEscape, "readlink %s: %v", linkPath, err)
	}
	if filepath.IsAbs(target) {
		return errors.Wrapf(ErrSymlinkEscape, "absolute symlink %s -> %s", linkPath, target)
	}

	// Seed the resolved directory stack from linkPath's parent inside absRoot.
	relParent, err := filepath.Rel(absRoot, filepath.Dir(linkPath))
	if err != nil || relParent == ".." || strings.HasPrefix(relParent, ".."+string(filepath.Separator)) {
		return errors.Wrapf(ErrSymlinkEscape, "symlink outside root %s", linkPath)
	}
	var stack []string
	if relParent != "." && relParent != "" {
		stack = strings.Split(filepath.ToSlash(relParent), "/")
	}

	// Resolve every path component iteratively, following intermediate symlinks.
	pending := splitSymlinkComponents(target)
	hops := 1
	for len(pending) > 0 {
		comp := pending[0]
		pending = pending[1:]
		if comp == "" || comp == "." {
			continue
		}
		if comp == ".." {
			if len(stack) == 0 {
				return errors.Wrapf(ErrSymlinkEscape, "escaping symlink %s -> %s", linkPath, target)
			}
			stack = stack[:len(stack)-1]
			continue
		}

		// Inspect the next component on disk without following it automatically.
		candidate := filepath.Join(append([]string{absRoot}, append(stack, comp)...)...)
		info, lerr := os.Lstat(candidate)
		if os.IsNotExist(lerr) {
			stack = append(stack, comp)
			continue
		}
		if lerr != nil {
			return errors.Wrapf(ErrSymlinkEscape, "lstat %s while resolving %s -> %s: %v", candidate, linkPath, target, lerr)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			stack = append(stack, comp)
			continue
		}

		// Expand intermediate symlinks within the hop budget and refuse absolute targets.
		hops++
		if hops > maxSymlinkHops {
			return errors.Wrapf(ErrSymlinkEscape, "symlink chain depth exceeded for %s -> %s", linkPath, target)
		}
		subTarget, rerr := os.Readlink(candidate)
		if rerr != nil {
			return errors.Wrapf(ErrSymlinkEscape, "readlink %s while resolving %s -> %s: %v", candidate, linkPath, target, rerr)
		}
		if filepath.IsAbs(subTarget) {
			return errors.Wrapf(ErrSymlinkEscape, "chained absolute symlink %s -> %s via %s -> %s", linkPath, target, candidate, subTarget)
		}
		pending = append(splitSymlinkComponents(subTarget), pending...)
	}
	return nil
}

// splitSymlinkComponents splits a slash-normalized symlink target into path
// segments without collapsing parent-directory traversals.
func splitSymlinkComponents(target string) []string {
	raw := strings.Split(filepath.ToSlash(target), "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg == "" || seg == "." {
			continue
		}
		out = append(out, seg)
	}
	return out
}

// isVerifiedStage reports whether srcDir exists and baseDir's pin marker
// matches expectedPin.
func isVerifiedStage(baseDir, srcDir, expectedPin string) bool {
	// Confirm the staged source directory exists and matches the recorded pin marker.
	info, err := os.Stat(srcDir)
	if err != nil || !info.IsDir() {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(baseDir, pinMarkerFile))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == expectedPin
}

// matchBlockRefPin compares pin against ref's canonical string and raw hex hash.
func matchBlockRefPin(pin string, ref *block.BlockRef) (string, bool) {
	// Match against the canonical BlockRef string first, then the raw hex digest.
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

// validateBlockRefPin rejects empty, whitespace/control-contaminated, or
// syntactically malformed UnixFS BlockRef/hex-digest pins before storage access.
func validateBlockRefPin(raw string) (string, error) {
	// Reject empty pins, whitespace, control characters, and path/ref delimiters.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.Wrap(ErrUnpinnedSource, "immutable UnixFS pin is required")
	}
	if !isCleanPinToken(trimmed) {
		return "", errors.Wrapf(ErrSourcePinMismatch, "malformed UnixFS pin %q", raw)
	}

	// Accept either a valid non-empty base58 BlockRef or a hex hash digest.
	if ref, err := block.UnmarshalBlockRefB58(trimmed); err == nil && ref != nil && ref.Validate(false) == nil {
		return trimmed, nil
	}
	if isHexDigestPin(trimmed) {
		return trimmed, nil
	}
	return "", errors.Wrapf(ErrSourcePinMismatch, "malformed UnixFS pin %q", raw)
}

// isUnixFSObjectType reports whether objType names a content-addressed Space
// World UnixFS tree type, rejecting live FSHostVolume objects.
func isUnixFSObjectType(objType string) bool {
	if objType == "" {
		return false
	}
	fsType, err := unixfs_world.TypeIDToFSType(objType)
	return err == nil && (fsType == unixfs_world.FSType_FSType_FS_NODE || fsType == unixfs_world.FSType_FSType_FS_OBJECT)
}

// isHexCommitSHA reports whether s is a 40-character lowercase hex Git SHA.
func isHexCommitSHA(s string) bool {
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
