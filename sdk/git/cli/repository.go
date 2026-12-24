//go:build !js

package git_cli

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
	git_unixfs "github.com/s4wave/spacewave/db/git/unixfs"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// errNoConnection is returned when nothing serves the Git RPCs. A read-only
// checkout has none.
var errNoConnection = errors.New("this checkout is read-only: no Spacewave connection serves it")

// checkout is a directory with the files of a Spacewave Git worktree.
type checkout struct {
	// root is the absolute path of the top directory.
	root string
	// prefix is the working directory relative to root, with slashes and
	// without a trailing one. It is empty at the top.
	prefix string
	// worktreeKey is the object key of the worktree.
	worktreeKey string

	// worktree serves the worktree once connected.
	worktree s4wave_git.SRPCGitWorktreeResourceServiceClient
	// repo serves the repository of the worktree once connected.
	repo s4wave_git.SRPCGitRepoResourceServiceClient
	// rels releases the connection, in acquisition order.
	rels []func()
}

// findCheckout returns the checkout that contains dir. It returns nil when dir
// is in no repository, or in one that is not a Spacewave worktree.
func findCheckout(dir string) (*checkout, error) {
	// Resolve symlinks, as a process sees its working directory.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}

	// Find the closest .git.
	root := dir
	for {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			return nil, nil
		}
		root = parent
	}

	// The configuration of a projected .git names its worktree.
	cfg, err := loadConfig([]string{filepath.Join(root, ".git", "config")}, nil)
	if err != nil {
		return nil, nil //nolint:nilerr // the real Git reports a broken repository.
	}
	key := cfg.get(git_unixfs.DotGitConfigSection + "." + git_unixfs.DotGitConfigWorktreeKey)
	if key == "" {
		return nil, nil
	}
	prefix, err := filepath.Rel(root, dir)
	if err != nil {
		return nil, err
	}
	if prefix == "." {
		prefix = ""
	}
	return &checkout{root: root, prefix: filepath.ToSlash(prefix), worktreeKey: key}, nil
}

// gitDir returns the path of the .git directory.
func (co *checkout) gitDir() string {
	return filepath.Join(co.root, ".git")
}

// release closes the connection.
func (co *checkout) release() {
	for _, rel := range slices.Backward(co.rels) {
		rel()
	}
	co.rels = nil
}

// relative returns a path of the checkout relative to the working directory.
func (co *checkout) relative(name string) string {
	// Keep the trailing slash of a directory.
	rel, err := filepath.Rel("/"+co.prefix, "/"+name)
	if err != nil {
		return name
	}
	rel = filepath.ToSlash(rel)
	if strings.HasSuffix(name, "/") {
		rel += "/"
	}
	return rel
}

// head is what the worktree has checked out.
type head struct {
	// ref is the full name of the branch, or empty when HEAD is detached.
	ref string
	// commit is the commit of HEAD, or empty when the branch has none.
	commit string
}

// branch returns the short name of the branch, or an empty string when HEAD is
// detached.
func (h *head) branch() string {
	return strings.TrimPrefix(h.ref, "refs/heads/")
}

// readHead returns what the worktree has checked out.
func (co *checkout) readHead(ctx context.Context) (*head, error) {
	info, err := co.worktree.GetWorktreeInfo(ctx, &s4wave_git.GetWorktreeInfoRequest{})
	if err != nil {
		return nil, err
	}
	return &head{ref: info.GetHeadRef(), commit: info.GetHeadCommitHash()}, nil
}

// revision rewrites a revision that starts at the HEAD of the worktree, because
// the repository has a HEAD of its own.
func (h *head) revision(rev string) (string, error) {
	// Find the part that names HEAD.
	rest, ok := strings.CutPrefix(rev, "HEAD")
	if !ok {
		rest, ok = strings.CutPrefix(rev, "@")
	}
	if !ok || rest != "" && !strings.ContainsRune("^~", rune(rest[0])) {
		if strings.Contains(rev, "@{") || strings.Contains(rev, ":") {
			return "", unsupportedError("revision " + rev)
		}
		return rev, nil
	}

	// Replace it with the commit.
	if h.commit == "" {
		return "", unknownRevision(rev)
	}
	return h.commit + rest, nil
}

// unknownRevision returns the error for a name that is no revision.
func unknownRevision(rev string) error {
	return fatalf("ambiguous argument '%s': unknown revision or path not in the working tree.", rev)
}

// resolve returns the commit of a revision and the tree of that commit.
func (co *checkout) resolve(ctx context.Context, h *head, rev string) (*s4wave_git.ResolveRefResponse, error) {
	// Name the commit of HEAD.
	name, err := h.revision(rev)
	if err != nil {
		return nil, err
	}

	// Resolve the revision.
	resp, err := co.repo.ResolveRef(ctx, &s4wave_git.ResolveRefRequest{RefName: name})
	if err != nil || resp.GetNotFound() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, unknownRevision(rev)
	}
	return resp, nil
}

// indexEntries returns the index entries that req selects, by path.
func (co *checkout) indexEntries(ctx context.Context, req *s4wave_git.ListIndexEntriesRequest) ([]*s4wave_git.IndexEntry, []string, error) {
	// Read page after page.
	var entries []*s4wave_git.IndexEntry
	var tracked []string
	for {
		resp, err := co.worktree.ListIndexEntries(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		page := resp.GetEntries()
		entries = append(entries, page...)
		tracked = append(tracked, resp.GetTrackedDirs()...)
		if !resp.GetHasMore() || len(page) == 0 {
			return entries, tracked, nil
		}
		req = &s4wave_git.ListIndexEntriesRequest{Paths: req.GetPaths(), StartAfter: page[len(page)-1].GetPath()}
	}
}

// stagedChanges returns the changes from a commit to the index. An empty base
// is HEAD.
func (co *checkout) stagedChanges(ctx context.Context, base string) ([]*s4wave_git.FileChange, error) {
	return allChanges(func(startAfter string) (changePage, error) {
		return co.worktree.ListStagedChanges(ctx, &s4wave_git.ListStagedChangesRequest{BaseRef: base, StartAfter: startAfter})
	})
}

// treeChanges returns the changes between two commits. An empty commit is the
// empty tree.
func (co *checkout) treeChanges(ctx context.Context, from, to string) ([]*s4wave_git.FileChange, error) {
	return allChanges(func(startAfter string) (changePage, error) {
		return co.repo.ListTreeChanges(ctx, &s4wave_git.ListTreeChangesRequest{RefA: from, RefB: to, StartAfter: startAfter})
	})
}

// changePage is one page of changes.
type changePage interface {
	// GetChanges returns the changes of the page.
	GetChanges() []*s4wave_git.FileChange
	// GetHasMore reports whether another page follows.
	GetHasMore() bool
}

// allChanges reads every page of a list of changes.
func allChanges(read func(startAfter string) (changePage, error)) ([]*s4wave_git.FileChange, error) {
	var changes []*s4wave_git.FileChange
	var startAfter string
	for {
		page, err := read(startAfter)
		if err != nil {
			return nil, err
		}
		changes = append(changes, page.GetChanges()...)
		if !page.GetHasMore() || len(page.GetChanges()) == 0 {
			return changes, nil
		}
		startAfter = changes[len(changes)-1].GetPath()
	}
}

// readBlobs calls fn with the content of each blob, in order.
func (co *checkout) readBlobs(ctx context.Context, hashes []string, fn func(i int, content []byte) error) error {
	// Request the blobs that remain, from the middle of a partly read one.
	var content []byte
	for done := 0; done < len(hashes); {
		batch := hashes[done:min(len(hashes), done+maxBlobsPerCall)]
		resp, err := co.repo.ReadBlobs(ctx, &s4wave_git.ReadBlobsRequest{Hashes: batch, Offset: uint64(len(content))})
		if err != nil {
			return err
		}
		if len(resp.GetBlobs()) == 0 {
			return errors.New("the repository returned no content")
		}

		// Hand over the blobs that are complete. Only the last one can be
		// partial.
		for _, blob := range resp.GetBlobs() {
			before := len(content)
			content = append(content, blob.GetData()...)
			if uint64(len(content)) < blob.GetSize() {
				if len(content) == before {
					return errors.Errorf("blob %s ends early", hashes[done])
				}
				break
			}
			if err := fn(done, content); err != nil {
				return err
			}
			content = nil
			done++
		}
	}
	return nil
}

// maxBlobsPerCall bounds the blobs requested at once.
const maxBlobsPerCall = 4096

// checkPath rejects a path that would leave the checkout or enter .git, which
// git~1 also names on some file systems. The worktree refuses to stage the same
// paths.
func checkPath(name string) error {
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0) ||
			strings.EqualFold(part, ".git") || strings.EqualFold(part, "git~1") {
			return errors.Errorf("invalid path '%s'", name)
		}
	}
	return nil
}

// parents yields the parent directories of a path, from the outermost to the
// closest.
func parents(name string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for i := range len(name) {
			if name[i] == '/' && !yield(name[:i]) {
				return
			}
		}
	}
}

// join joins a directory of the checkout, empty for the top, with a name.
func join(dir, name string) string {
	return path.Join(dir, name)
}
