package git_remote

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/packfile"
	"github.com/go-git/go-git/v6/plumbing/revlist"
)

// TestDeltaReuseStorerKeepsStoredDeltas checks that a pack encoded through
// DeltaReuseStorer, at the window its configuration reports, copies the
// repository's stored deltas instead of writing each version whole.
func TestDeltaReuseStorerKeepsStoredDeltas(t *testing.T) {
	// Commit versions of a large file that differ by one line, then pack them
	// so Git stores all but one as deltas.
	src := newLocalRepo(t)
	const versions = 20
	commitVersions(t, src, 0, versions)
	gitCmd(t, src, "gc", "-q")

	// Encode every reachable object the way upload-pack does.
	local, err := git.PlainOpen(filepath.Join(src, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	head, err := local.Head()
	if err != nil {
		t.Fatal(err)
	}
	hashes, err := revlist.Objects(local.Storer, []plumbing.Hash{head.Hash()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	st := NewDeltaReuseStorer(local.Storer)
	cfg, err := st.Config()
	if err != nil {
		t.Fatal(err)
	}
	var pack bytes.Buffer
	if _, err := packfile.NewEncoder(&pack, st, false).Encode(hashes, cfg.Pack.Window); err != nil {
		t.Fatal(err)
	}

	// Compare with the skip-delta encode go-git's file transport runs, which
	// writes each version whole.
	var whole bytes.Buffer
	if _, err := packfile.NewEncoder(&whole, local.Storer, false).Encode(hashes, 0); err != nil {
		t.Fatal(err)
	}
	if pack.Len()*4 > whole.Len() {
		t.Fatalf("pack of %d versions is %d bytes, whole objects %d; want stored deltas reused", versions, pack.Len(), whole.Len())
	}
	t.Logf("pack %d bytes; whole objects %d bytes", pack.Len(), whole.Len())
}

// TestHelperPushPackedIncremental checks that a second push from a packed
// repository, whose stored deltas name bases the Space already holds, stores
// a complete history that a fresh clone fetches and verifies.
func TestHelperPushPackedIncremental(t *testing.T) {
	// Push packed versions of a file to an empty World.
	ctx := t.Context()
	engine := newTestWorld(t, ctx)
	src := newLocalRepo(t)
	commitVersions(t, src, 0, 10)
	gitCmd(t, src, "gc", "-q")
	h := NewHelper(engine, testRepoKey, filepath.Join(src, ".git"))
	if got := run(t, ctx, h, "push refs/heads/master:refs/heads/master\n\n"); got != "ok refs/heads/master\n\n" {
		t.Fatalf("first push = %q", got)
	}

	// Repack more versions so new deltas chain onto pushed bases, and push.
	head := commitVersions(t, src, 10, 20)
	gitCmd(t, src, "gc", "-q")
	if got := run(t, ctx, h, "push refs/heads/master:refs/heads/master\n\n"); got != "ok refs/heads/master\n\n" {
		t.Fatalf("second push = %q", got)
	}

	// A fresh clone fetches the history and finds every object intact.
	dst := newLocalRepo(t)
	fetch := NewHelper(engine, testRepoKey, filepath.Join(dst, ".git"))
	if got := run(t, ctx, fetch, "fetch "+head+" refs/heads/master\n\n"); got != "\n" {
		t.Fatalf("fetch = %q", got)
	}
	gitCmd(t, dst, "fsck", "--full", "--no-dangling", head)
	if got := gitCmd(t, dst, "rev-list", "--count", head); got != "20" {
		t.Fatalf("fetched history has %s commits, want 20", got)
	}
}

// commitVersions commits versions [from, to) of file.txt, each a shared body
// plus one line per version, and returns the last commit.
func commitVersions(t *testing.T, dir string, from, to int) string {
	// Rebuild the shared body and the lines of earlier versions.
	t.Helper()
	var body strings.Builder
	for i := range 4096 {
		body.WriteString("line " + strconv.Itoa(i) + " of the shared file body\n")
	}
	for i := range from {
		body.WriteString("version " + strconv.Itoa(i) + "\n")
	}

	// Commit each new version.
	var head string
	for i := from; i < to; i++ {
		body.WriteString("version " + strconv.Itoa(i) + "\n")
		if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte(body.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		gitCmd(t, dir, "add", "file.txt")
		head = commit(t, dir, "version "+strconv.Itoa(i))
	}
	return head
}
