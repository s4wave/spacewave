package backup_restore

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/packfile"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/pkg/errors"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

// WorldCrossSpaceRestorer restores delegated CrossSpaceRef folders by opening
// each owning Space's World engine under the operator's Session.
type WorldCrossSpaceRestorer struct {
	// openSpace resolves spaceID to a live read-only World engine and release func.
	openSpace func(ctx context.Context, spaceID string) (world.Engine, func(), error)
	// le receives diagnostic logs during UnixFS restoration.
	le *logrus.Entry
}

// NewWorldCrossSpaceRestorer constructs a WorldCrossSpaceRestorer backed by openSpace.
func NewWorldCrossSpaceRestorer(
	openSpace func(ctx context.Context, spaceID string) (world.Engine, func(), error),
	le *logrus.Entry,
) *WorldCrossSpaceRestorer {
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	return &WorldCrossSpaceRestorer{
		openSpace: openSpace,
		le:        le,
	}
}

// CheckSpaceAccess probes whether spaceID can currently be opened under the Session.
func (r *WorldCrossSpaceRestorer) CheckSpaceAccess(ctx context.Context, spaceID string) SpaceAccessStatus {
	// Report closed immediately when no opener or Space ID is provided.
	cleanID := strings.TrimSpace(spaceID)
	if r == nil || r.openSpace == nil || cleanID == "" {
		return SpaceAccessStatus{
			SpaceID:   cleanID,
			Available: false,
			Reason:    "no Session connected to access owning Space",
		}
	}
	eng, release, err := r.openSpace(ctx, cleanID)
	if release != nil {
		defer release()
	}
	if err != nil || eng == nil {
		reason := "owning Space is closed or inaccessible"
		if err != nil && strings.TrimSpace(err.Error()) != "" {
			reason = err.Error()
		}
		return SpaceAccessStatus{
			SpaceID:   cleanID,
			Available: false,
			Reason:    reason,
		}
	}
	return SpaceAccessStatus{
		SpaceID:   cleanID,
		Available: true,
	}
}

// RestoreCrossSpace restores ref from its owning Space into destDir. It
// returns ErrSpaceClosed when the owning Space cannot be opened.
func (r *WorldCrossSpaceRestorer) RestoreCrossSpace(
	ctx context.Context,
	ref *s4wave_space.CrossSpaceRef,
	destDir string,
	branch string,
) error {
	// Open the owning Space and convert access failures into typed ErrSpaceClosed.
	spaceID := strings.TrimSpace(ref.GetSpaceId())
	objectKey := strings.TrimSpace(ref.GetObjectKey())
	if r == nil || r.openSpace == nil || spaceID == "" {
		return errors.Wrapf(ErrSpaceClosed, "Space %q is unavailable", spaceID)
	}
	eng, release, err := r.openSpace(ctx, spaceID)
	if release != nil {
		defer release()
	}
	if err != nil || eng == nil {
		if err == nil {
			return errors.Wrapf(ErrSpaceClosed, "Space %q is closed", spaceID)
		}
		return errors.Wrapf(ErrSpaceClosed, "Space %q: %v", spaceID, err)
	}

	// Open one read transaction on the owning Space World and inspect objectKey's type.
	tx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		return errors.Wrapf(err, "open read transaction on Space %q", spaceID)
	}
	defer tx.Discard()
	if err := world_types.CheckObjectType(ctx, tx, objectKey, git_block.RepoTypeID); err == nil {
		return extractCrossSpaceGitRepo(ctx, tx, objectKey, destDir, branch)
	}
	return restoreUnixFSFromWorld(ctx, r.le, tx, objectKey, "", destDir)
}

// extractCrossSpaceGitRepo extracts a git/repo World object from ws into
// destDir and checks out branch (or HEAD when branch is empty).
func extractCrossSpaceGitRepo(
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
	destDir string,
	branch string,
) error {
	// Resolve the git/repo root ref and always release the object handle.
	objState, found, err := ws.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return err
	}
	if !found {
		return errors.Wrapf(world.ErrObjectNotFound, "cross-Space git repo %q", objectKey)
	}
	objRef, _, err := objState.GetRootRef(ctx)
	if err != nil {
		return err
	}

	// Copy objects, refs, and working tree into destDir.
	return git_world.ReadRepo(ctx, ws.AccessWorldState, objRef, func(repo *git.Repository) error {
		return writeCrossSpaceGitRepo(repo, destDir, branch)
	})
}

// writeCrossSpaceGitRepo initializes destDir as a Git repository, writes every
// object and reference from repo, and checks out branch or HEAD.
func writeCrossSpaceGitRepo(repo *git.Repository, destDir, branch string) error {
	// Initialize the Git repository in a sibling staging directory so failures leave no debris.
	parent := filepath.Dir(destDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return errors.Wrap(err, "create cross-Space git parent directory")
	}
	stageParent, err := os.MkdirTemp(parent, ".spacewave-git-*")
	if err != nil {
		return errors.Wrap(err, "create cross-Space git staging directory")
	}
	defer func() { _ = os.RemoveAll(stageParent) }()
	stageDir := filepath.Join(stageParent, "repo")
	local, err := git.PlainInit(stageDir, false)
	if err != nil {
		return errors.Wrap(err, "init cross-Space git repository")
	}

	// Collect and copy every encoded object from repo into local.
	objIter, err := repo.Storer.IterEncodedObjects(plumbing.AnyObject)
	if err != nil {
		return err
	}
	seen := make(map[plumbing.Hash]struct{})
	var hashes []plumbing.Hash
	err = objIter.ForEach(func(obj plumbing.EncodedObject) error {
		h := obj.Hash()
		if _, ok := seen[h]; !ok {
			seen[h] = struct{}{}
			hashes = append(hashes, h)
		}
		return nil
	})
	objIter.Close()
	if err != nil {
		return err
	}
	if len(hashes) > 0 {
		if pw, ok := local.Storer.(storer.PackfileWriter); ok {
			w, err := pw.PackfileWriter()
			if err != nil {
				return err
			}
			if _, err := packfile.NewEncoder(w, repo.Storer, false).Encode(hashes, 10); err != nil {
				_ = w.Close()
				return err
			}
			if err := w.Close(); err != nil {
				return err
			}
		} else {
			for _, h := range hashes {
				obj, err := repo.Storer.EncodedObject(plumbing.AnyObject, h)
				if err != nil {
					return err
				}
				if _, err := local.Storer.SetEncodedObject(obj); err != nil {
					return err
				}
			}
		}
	}

	// Copy all Git references into the local repository.
	refIter, err := repo.Storer.IterReferences()
	if err != nil {
		return err
	}
	err = refIter.ForEach(func(ref *plumbing.Reference) error {
		return local.Storer.SetReference(ref)
	})
	refIter.Close()
	if err != nil {
		return err
	}

	// Check out the requested branch (if present) or HEAD into the worktree.
	wt, err := local.Worktree()
	if err != nil {
		return err
	}
	coOpts := &git.CheckoutOptions{Force: true}
	if cleanBranch := strings.TrimSpace(branch); cleanBranch != "" {
		refName := plumbing.NewBranchReferenceName(cleanBranch)
		if _, refErr := local.Reference(refName, true); refErr == nil {
			coOpts.Branch = refName
		}
	}
	if err := wt.Checkout(coOpts); err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return errors.Wrap(err, "checkout cross-Space git worktree")
	}

	// Atomically move the completed repository into destDir.
	if err := os.Rename(stageDir, destDir); err != nil {
		return errors.Wrap(err, "install cross-Space git repository")
	}
	return nil
}

// _ is a type assertion
var _ CrossSpaceRestorer = ((*WorldCrossSpaceRestorer)(nil))
