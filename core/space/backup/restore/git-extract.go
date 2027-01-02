//go:build !js && !wasm

package space_backup_restore

import (
	"context"
	"os"
	"path/filepath"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/packfile"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/pkg/errors"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/world"
)

// gitRepoTypeID is the World object type ID for git/repo objects.
const gitRepoTypeID = git_block.RepoTypeID

// restoreGitRepoTx extracts one git/repo object from an open read transaction
// into an on-disk Git repository at destDir.
func restoreGitRepoTx(
	ctx context.Context,
	tx world.WorldState,
	objectKey, destDir string,
	bare bool,
) error {
	// Resolve the git/repo object root reference and always release objState.
	objState, found, err := tx.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return err
	}
	if !found {
		return errors.Wrap(world.ErrObjectNotFound, objectKey)
	}
	objRef, _, err := objState.GetRootRef(ctx)
	if err != nil {
		return err
	}

	// Read the repository without mutating the snapshot World and write it to disk.
	return git_world.ReadRepo(ctx, tx.AccessWorldState, objRef, func(repo *git.Repository) error {
		return extractGitRepoToDisk(repo, destDir, bare)
	})
}

// extractGitRepoToDisk initializes a Git repository at destDir and copies all
// objects, references, shallow boundaries, and (unless bare) the HEAD working
// tree from repo.
func extractGitRepoToDisk(repo *git.Repository, destDir string, bare bool) error {
	// Initialize the destination Git repository on disk.
	if err := os.MkdirAll(filepath.Dir(destDir), 0o700); err != nil {
		return errors.Wrap(err, "create git parent directory")
	}
	local, err := git.PlainInit(destDir, bare)
	if err != nil {
		return errors.Wrap(err, "init restored git repository")
	}

	// Collect every loose and packed object hash from the backup repository.
	objIter, err := repo.Storer.IterEncodedObjects(plumbing.AnyObject)
	if err != nil {
		return errors.Wrap(err, "iterate git objects")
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
		return errors.Wrap(err, "collect git object hashes")
	}

	// Encode all objects into one packfile (or fall back to loose writes).
	if len(hashes) > 0 {
		if pw, ok := local.Storer.(storer.PackfileWriter); ok {
			w, err := pw.PackfileWriter()
			if err != nil {
				return errors.Wrap(err, "open destination packfile writer")
			}
			if _, err := packfile.NewEncoder(w, repo.Storer, false).Encode(hashes, 10); err != nil {
				_ = w.Close()
				return errors.Wrap(err, "encode restored git packfile")
			}
			if err := w.Close(); err != nil {
				return errors.Wrap(err, "close restored git packfile")
			}
		} else {
			for _, h := range hashes {
				obj, err := repo.Storer.EncodedObject(plumbing.AnyObject, h)
				if err != nil {
					return errors.Wrapf(err, "read git object %s", h)
				}
				if _, err := local.Storer.SetEncodedObject(obj); err != nil {
					return errors.Wrapf(err, "write git object %s", h)
				}
			}
		}
	}

	// Restore every reference, including HEAD.
	refIter, err := repo.Storer.IterReferences()
	if err != nil {
		return errors.Wrap(err, "iterate git references")
	}
	err = refIter.ForEach(func(ref *plumbing.Reference) error {
		return local.Storer.SetReference(ref)
	})
	refIter.Close()
	if err != nil {
		return errors.Wrap(err, "restore git references")
	}
	headRef, err := repo.Storer.Reference(plumbing.HEAD)
	if err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return errors.Wrap(err, "read git HEAD")
	}
	if err == nil {
		if err := local.Storer.SetReference(headRef); err != nil {
			return errors.Wrap(err, "restore git HEAD")
		}
	}

	// Restore shallow commit markers when present.
	shallow, err := repo.Storer.Shallow()
	if err != nil {
		return errors.Wrap(err, "read git shallow commits")
	}
	if len(shallow) > 0 {
		if err := local.Storer.SetShallow(shallow); err != nil {
			return errors.Wrap(err, "restore git shallow commits")
		}
	}

	// Check out HEAD into the working tree for non-bare repositories.
	if bare {
		return nil
	}
	head, err := local.Head()
	if err != nil || head.Hash().IsZero() {
		return nil
	}
	wt, err := local.Worktree()
	if err != nil {
		return errors.Wrap(err, "open restored git worktree")
	}
	if err := wt.Reset(&git.ResetOptions{Commit: head.Hash(), Mode: git.HardReset}); err != nil {
		return errors.Wrap(err, "checkout restored git worktree")
	}
	return nil
}
