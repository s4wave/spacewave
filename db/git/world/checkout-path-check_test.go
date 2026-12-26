package git_world

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	git_block "github.com/s4wave/spacewave/db/git/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/hash"
)

func TestUnsafeCheckoutPathReason(t *testing.T) {
	rejected := []string{
		".git",
		".GIT/config",
		"sub/.git/hooks/pre-commit",
		"git~1/config",
		".g\u200cit/config",
		".\ufeffgit/config",
		"dir/.gi\u200dt/HEAD",
		".git./config",
		".git /config",
		".git::$INDEX_ALLOCATION/config",
		"git~1 /config",
		"a\\b",
		"dir/a\\b.txt",
		"CON",
		"con.txt",
		"sub/NUL",
		"sub/AUX:stream",
		"COM1",
		"LPT9.log",
		"CONIN$",
		"C:foo",
		"d:bar/baz",
		"sub/C:foo",
	}
	for _, p := range rejected {
		if reason := unsafeCheckoutPathReason(p); reason == "" {
			t.Errorf("unsafeCheckoutPathReason(%q) = empty, want rejection", p)
		}
	}

	allowed := []string{
		"README.md",
		"dir/sub/file.go",
		".gitignore",
		".github/workflows/ci.yml",
		"console.txt",
		"aux_helper.go",
		"foo:bar.txt",
	}
	for _, p := range allowed {
		if reason := unsafeCheckoutPathReason(p); reason != "" {
			t.Errorf("unsafeCheckoutPathReason(%q) = %q, want allowed", p, reason)
		}
	}
}

// storeCommitWithTreePath creates a commit in repo whose tree contains a file
// at the exact slash-separated path (creating nested tree objects directly in
// the Git object store so names forbidden by host OSes can be tested).
func storeCommitWithTreePath(t *testing.T, repo *git.Repository, filePath string) plumbing.Hash {
	t.Helper()
	return storeCommitWithTreeEntry(t, repo, filePath, "100644")
}

// storeCommitWithTreeEntry is storeCommitWithTreePath for an entry with the
// octal Git mode, such as 120000 for a symbolic link.
func storeCommitWithTreeEntry(t *testing.T, repo *git.Repository, filePath, mode string) plumbing.Hash {
	t.Helper()
	st := repo.Storer

	// Write a small blob.
	blobObj := st.NewEncodedObject()
	blobObj.SetType(plumbing.BlobObject)
	w, err := blobObj.Writer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("payload\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	blobHash, err := st.SetEncodedObject(blobObj)
	if err != nil {
		t.Fatal(err)
	}

	// Build nested trees bottom-up as raw Git tree objects so names that
	// go-git's encoder refuses can still be stored as a peer might push them.
	parts := strings.Split(filePath, "/")
	curHash := blobHash
	curMode := mode
	for _, part := range slices.Backward(parts) {
		enc := st.NewEncodedObject()
		enc.SetType(plumbing.TreeObject)
		w, err := enc.Writer()
		if err != nil {
			t.Fatal(err)
		}
		entry := append([]byte(curMode+" "+part+"\x00"), curHash.Bytes()...)
		if _, err := w.Write(entry); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		curHash, err = st.SetEncodedObject(enc)
		if err != nil {
			t.Fatal(err)
		}
		curMode = "40000"
	}

	// Write the commit pointing to the root tree.
	sig := object.Signature{Name: "test", Email: "test@example.com", When: time.Unix(1700000000, 0)}
	commit := &object.Commit{
		Author:    sig,
		Committer: sig,
		Message:   "commit with " + filePath,
		TreeHash:  curHash,
	}
	enc := st.NewEncodedObject()
	if err := commit.Encode(enc); err != nil {
		t.Fatal(err)
	}
	commitHash, err := st.SetEncodedObject(enc)
	if err != nil {
		t.Fatal(err)
	}
	return commitHash
}

func TestWorktreeCheckoutRefusesPlatformDependentNames(t *testing.T) {
	ctx, _, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()

	repoDir, _, _ := createSourceRepo(t)
	repoKey := "repo/unsafe-names"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	if _, err := GitClone(
		ctx,
		ws,
		repoKey,
		sender,
		&git_block.CloneOpts{Url: repoDir, DisableCheckout: true},
		nil,
		nil,
		nil,
		opTs,
	); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		path string
	}{
		{"hfs-dotgit", ".g\u200cit/config"},
		{"ntfs-dotgit-dot", ".git./config"},
		{"ntfs-git-tilde1", "git~1 /config"},
		{"ntfs-dotgit-ads", ".git::$INDEX_ALLOCATION/config"},
		{"backslash", "a\\b"},
		{"win-reserved", "sub/CON.txt"},
		{"win-drive", "C:foo"},
	}

	// Store one commit per unsafe path inside the World repository.
	commits := make(map[string]plumbing.Hash, len(cases))
	if _, _, err := AccessWorldObjectRepo(ctx, ws, repoKey, true, nil, nil, nil, func(repo *git.Repository) error {
		for _, tc := range cases {
			commits[tc.name] = storeCommitWithTreePath(t, repo, tc.path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify GitCreateWorktreeOp refuses every unsafe commit deterministically.
	for _, tc := range cases {
		t.Run("create-"+tc.name, func(t *testing.T) {
			wtKey := "wt/create-" + tc.name
			wdRef := &unixfs_world.UnixfsRef{ObjectKey: wtKey + "/workdir", FsType: unixfs_world.FSType_FSType_FS_NODE}
			op := NewGitCreateWorktreeOp(
				wtKey,
				repoKey,
				wdRef,
				true,
				&git_block.CheckoutOpts{Commit: &hash.Hash{HashType: git_block.GitHashType, Hash: commits[tc.name].Bytes()}, Force: true},
				false,
				opTs.AsTime(),
			)
			_, sysErr, err := ws.ApplyWorldOp(ctx, op, sender)
			if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, ErrUnsafeCheckoutPath) {
				t.Fatalf("create worktree %s = (sysErr=%v, err=%v), want (false, OpRefusedError(ErrUnsafeCheckoutPath))", tc.path, sysErr, err)
			}
		})
	}

	// Create one valid worktree, then verify GitWorktreeCheckoutOp refuses every unsafe commit.
	validWtKey := "wt/valid"
	validWdRef := &unixfs_world.UnixfsRef{ObjectKey: validWtKey + "/workdir", FsType: unixfs_world.FSType_FSType_FS_NODE}
	if err := GitCreateWorktree(ctx, ws, sender, validWtKey, repoKey, validWdRef, true, &git_block.CheckoutOpts{Force: true}, false, opTs.AsTime()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run("checkout-"+tc.name, func(t *testing.T) {
			op := NewGitWorktreeCheckoutOp(
				validWtKey,
				repoKey,
				&git_block.CheckoutOpts{Commit: &hash.Hash{HashType: git_block.GitHashType, Hash: commits[tc.name].Bytes()}, Force: true},
				opTs.AsTime(),
			)
			_, sysErr, err := ws.ApplyWorldOp(ctx, op, sender)
			if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, ErrUnsafeCheckoutPath) {
				t.Fatalf("checkout %s = (sysErr=%v, err=%v), want (false, OpRefusedError(ErrUnsafeCheckoutPath))", tc.path, sysErr, err)
			}
		})
	}
}

// TestUnsafeSymlinkPathReason checks the names that Git takes for .gitmodules on
// some OS, and names beside them.
func TestUnsafeSymlinkPathReason(t *testing.T) {
	// Refuse every spelling, also as a directory of the link.
	for _, p := range []string{
		".gitmodules",
		".GitModules",
		".git\u200cmodules",
		"\ufeff.gitmodules",
		"sub/.gitmodu\u200dles",
		".git\u200cmodules/link",
		".gitmodules .",
		".gitmodules::$DATA",
		"gitmod~1",
		"GITMOD~4 .",
		"gi7eba~1",
		"gi7eb~12",
		"GI7E~123:stream",
		"~1234567",
	} {
		if reason := unsafeSymlinkPathReason(p); reason == "" {
			t.Errorf("unsafeSymlinkPathReason(%q) = empty, want rejection", p)
		}
	}

	// Allow names that no OS takes for it.
	for _, p := range []string{
		"gitmodules",
		".gitmodules2",
		".gitmodules.txt",
		".gitignore",
		"gitmod~5",
		"gitmod~12",
		"gi7eba~0",
		"gi7eb~1x",
		"gi7eba12",
		"gi7ebb~1",
		"link",
	} {
		if reason := unsafeSymlinkPathReason(p); reason != "" {
			t.Errorf("unsafeSymlinkPathReason(%q) = %q, want allowed", p, reason)
		}
	}
}

// TestWorktreeCheckoutValidatesResolvedCommit checks that an unsafe tree is
// refused however go-git comes to select it: through an annotated tag, by
// falling back to master, or as a link. go-git refuses the drive name only on
// Windows and the link only on macOS.
func TestWorktreeCheckoutValidatesResolvedCommit(t *testing.T) {
	// Clone a repository into the World.
	ctx, _, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()
	repoDir, safeCommit, _ := createSourceRepo(t)
	repoKey := "repo/resolved"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	cloneOpts := &git_block.CloneOpts{Url: repoDir, DisableCheckout: true}
	if _, err := GitClone(ctx, ws, repoKey, sender, cloneOpts, nil, nil, nil, opTs); err != nil {
		t.Fatal(err)
	}

	// Tag a safe and an unsafe commit, point master at the unsafe one, and
	// leave HEAD on a branch without commits.
	const unsafeTag, safeTag = "refs/tags/unsafe", "refs/tags/safe"
	var unsafeTagHash, linkCommit plumbing.Hash
	if _, _, err := AccessWorldObjectRepo(ctx, ws, repoKey, true, nil, nil, nil, func(repo *git.Repository) error {
		unsafeCommit := storeCommitWithTreePath(t, repo, "C:foo")
		linkCommit = storeCommitWithTreeEntry(t, repo, ".git\u200cmodules", "120000")
		unsafeTagHash = storeAnnotatedTag(t, repo, "unsafe", unsafeCommit)
		for _, ref := range []*plumbing.Reference{
			plumbing.NewHashReference(unsafeTag, unsafeTagHash),
			plumbing.NewHashReference(safeTag, storeAnnotatedTag(t, repo, "safe", safeCommit)),
			plumbing.NewHashReference(plumbing.Master, unsafeCommit),
			plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/unborn"),
		} {
			if err := repo.Storer.SetReference(ref); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// create runs one create operation with the checkout options.
	create := func(name string, opts *git_block.CheckoutOpts) (bool, error) {
		workdirRef := &unixfs_world.UnixfsRef{ObjectKey: "wt/" + name + "/workdir", FsType: unixfs_world.FSType_FSType_FS_NODE}
		op := NewGitCreateWorktreeOp("wt/"+name, repoKey, workdirRef, true, opts, false, opTs.AsTime())
		_, sysErr, err := ws.ApplyWorldOp(ctx, op, sender)
		return sysErr, err
	}

	// Refuse the unsafe tree on every path to it.
	for name, opts := range map[string]*git_block.CheckoutOpts{
		"tag-ref":            {Branch: unsafeTag},
		"tag-hash":           {Commit: &hash.Hash{HashType: git_block.GitHashType, Hash: unsafeTagHash.Bytes()}},
		"unborn-head":        {},
		"unborn-head-forced": {Force: true},
		"gitmodules-link":    {Commit: &hash.Hash{HashType: git_block.GitHashType, Hash: linkCommit.Bytes()}},
	} {
		t.Run(name, func(t *testing.T) {
			sysErr, err := create(name, opts)
			if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, ErrUnsafeCheckoutPath) {
				t.Fatalf("create = (sysErr=%v, err=%v), want (false, OpRefusedError(ErrUnsafeCheckoutPath))", sysErr, err)
			}
		})
	}

	// Check out a safe commit through its annotated tag.
	if _, err := create("safe", &git_block.CheckoutOpts{Branch: safeTag}); err != nil {
		t.Fatalf("create from a safe annotated tag: %v", err)
	}
}

// storeAnnotatedTag stores a tag object that names the commit target.
func storeAnnotatedTag(t *testing.T, repo *git.Repository, name string, target plumbing.Hash) plumbing.Hash {
	// Encode the tag.
	t.Helper()
	tag := &object.Tag{
		Name:       name,
		Tagger:     object.Signature{Name: "test", Email: "test@example.com", When: time.Unix(1700000000, 0)},
		Message:    name + "\n",
		TargetType: plumbing.CommitObject,
		Target:     target,
	}
	enc := repo.Storer.NewEncodedObject()
	if err := tag.Encode(enc); err != nil {
		t.Fatal(err)
	}

	// Store it.
	tagHash, err := repo.Storer.SetEncodedObject(enc)
	if err != nil {
		t.Fatal(err)
	}
	return tagHash
}
