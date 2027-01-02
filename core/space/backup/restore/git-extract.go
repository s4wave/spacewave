//go:build !js && !wasm

package space_backup_restore

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/packfile"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/pkg/errors"
	space_backup_browse "github.com/s4wave/spacewave/core/space/backup/browse"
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

// inspectGitRepoTx reads HEAD and all references of one git/repo object from
// an open read transaction without writing anything to disk.
func inspectGitRepoTx(
	ctx context.Context,
	tx world.WorldState,
	objectKey string,
) (*space_backup_browse.GitRepoSummary, error) {
	// Resolve the git/repo object root reference and always release objState.
	objState, found, err := tx.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.Wrap(world.ErrObjectNotFound, objectKey)
	}
	objRef, _, err := objState.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}

	// Read HEAD and every stored reference from the read-only repository.
	summary := &space_backup_browse.GitRepoSummary{ObjectKey: objectKey}
	err = git_world.ReadRepo(ctx, tx.AccessWorldState, objRef, func(repo *git.Repository) error {
		// Read HEAD as a symbolic target or detached commit hash.
		if headRef, headErr := repo.Storer.Reference(plumbing.HEAD); headErr == nil {
			if headRef.Type() == plumbing.SymbolicReference {
				summary.Head = "-> " + headRef.Target().String()
			} else {
				summary.Head = headRef.Hash().String()
			}
		}

		// Collect every other reference and sort by name.
		refIter, iterErr := repo.Storer.IterReferences()
		if iterErr != nil {
			return errors.Wrap(iterErr, "iterate git references")
		}
		iterErr = refIter.ForEach(func(ref *plumbing.Reference) error {
			// Skip HEAD and record each branch, tag, or symbolic reference.
			if ref.Name() == plumbing.HEAD {
				return nil
			}
			target := ref.Hash().String()
			if ref.Type() == plumbing.SymbolicReference {
				target = "-> " + ref.Target().String()
			}
			summary.Refs = append(summary.Refs, space_backup_browse.GitRefEntry{
				Name:   ref.Name().String(),
				Target: target,
			})
			return nil
		})
		refIter.Close()
		if iterErr != nil {
			return errors.Wrap(iterErr, "read git references")
		}
		slices.SortFunc(summary.Refs, func(a, b space_backup_browse.GitRefEntry) int {
			return cmp.Compare(a.Name, b.Name)
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return summary, nil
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
