package git_remote

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// testRepoKey is the World key of the test Repo object.
const testRepoKey = "repo"

// TestHelperPushListFetch checks a push, a list, and a fetch into a fresh clone.
func TestHelperPushListFetch(t *testing.T) {
	// Commit to a local repository backed by an empty World.
	ctx := t.Context()
	engine := newTestWorld(t, ctx)
	src := newLocalRepo(t)
	head := commit(t, src, "one")

	// The helper advertises its capabilities and lists no refs before a push.
	push := NewHelper(engine, testRepoKey, filepath.Join(src, ".git"))
	if got := run(t, ctx, push, "capabilities\n"); got != "fetch\npush\noption\n\n" {
		t.Fatalf("capabilities = %q", got)
	}
	if got := run(t, ctx, push, "list for-push\n"); got != "\n" {
		t.Fatalf("list before the first push = %q", got)
	}

	// A push stores master, and the list reports its head.
	if got := run(t, ctx, push, "push refs/heads/master:refs/heads/master\n\n"); got != "ok refs/heads/master\n\n" {
		t.Fatalf("push = %q", got)
	}
	if got := run(t, ctx, push, "list for-push\n"); !strings.Contains(got, head+" refs/heads/master\n") {
		t.Fatalf("list = %q, want %s", got, head)
	}

	// A fresh clone receives the objects and no refs, which Git writes itself.
	dst := newLocalRepo(t)
	fetch := NewHelper(engine, testRepoKey, filepath.Join(dst, ".git"))
	if got := run(t, ctx, fetch, "fetch "+head+" refs/heads/master\n\n"); got != "\n" {
		t.Fatalf("fetch = %q", got)
	}
	gitCmd(t, dst, "cat-file", "-e", head+"^{commit}")
	if refs := gitCmd(t, dst, "for-each-ref"); refs != "" {
		t.Fatalf("fetch wrote refs: %q", refs)
	}
}

// TestHelperRejectsNonFastForward checks that only a forced push replaces
// unrelated history.
func TestHelperRejectsNonFastForward(t *testing.T) {
	// Commit to a local repository backed by an empty World.
	ctx := t.Context()
	engine := newTestWorld(t, ctx)
	src := newLocalRepo(t)
	commit(t, src, "one")

	// Push the first commit to master.
	h := NewHelper(engine, testRepoKey, filepath.Join(src, ".git"))
	run(t, ctx, h, "push refs/heads/master:refs/heads/master\n\n")

	// Replace the branch with an unrelated history.
	gitCmd(t, src, "checkout", "-q", "--orphan", "other")
	gitCmd(t, src, "branch", "-q", "-D", "master")
	gitCmd(t, src, "checkout", "-q", "-b", "master")
	rewritten := commit(t, src, "two")

	// A plain push fails, and a forced push replaces master.
	if got := run(t, ctx, h, "push refs/heads/master:refs/heads/master\n\n"); got != "error refs/heads/master non-fast-forward\n\n" {
		t.Fatalf("push = %q", got)
	}
	if got := run(t, ctx, h, "push +refs/heads/master:refs/heads/master\n\n"); got != "ok refs/heads/master\n\n" {
		t.Fatalf("forced push = %q", got)
	}
	if got := run(t, ctx, h, "list\n"); !strings.Contains(got, rewritten+" refs/heads/master\n") {
		t.Fatalf("list = %q, want %s", got, rewritten)
	}
}

// TestHelperForceWithLease checks that a lease forces a non-fast-forward
// update only while the ref still holds the expected hash.
func TestHelperForceWithLease(t *testing.T) {
	// Push a first commit to master.
	ctx := t.Context()
	engine := newTestWorld(t, ctx)
	src := newLocalRepo(t)
	first := commit(t, src, "one")
	h := NewHelper(engine, testRepoKey, filepath.Join(src, ".git"))
	run(t, ctx, h, "push refs/heads/master:refs/heads/master\n\n")

	// Replace the branch with an unrelated history.
	gitCmd(t, src, "checkout", "-q", "--orphan", "other")
	gitCmd(t, src, "branch", "-q", "-D", "master")
	gitCmd(t, src, "checkout", "-q", "-b", "master")
	rewritten := commit(t, src, "two")

	// A stale lease is refused, as Git sends it: options, then an unforced push.
	stale := strings.Repeat("1", 40)
	if got := run(t, ctx, h, "option cas refs/heads/master:"+stale+"\npush refs/heads/master:refs/heads/master\n\n"); got != "ok\nerror refs/heads/master stale info\n\n" {
		t.Fatalf("stale lease push = %q", got)
	}

	// A lease on the current hash replaces master.
	if got := run(t, ctx, h, "option cas refs/heads/master:"+first+"\npush refs/heads/master:refs/heads/master\n\n"); got != "ok\nok refs/heads/master\n\n" {
		t.Fatalf("leased push = %q", got)
	}
	if got := run(t, ctx, h, "list\n"); !strings.Contains(got, rewritten+" refs/heads/master\n") {
		t.Fatalf("list = %q, want %s", got, rewritten)
	}
}

// TestHelperDeletesRef checks that pushing an empty source deletes a ref.
func TestHelperDeletesRef(t *testing.T) {
	// Commit to a local repository backed by an empty World.
	ctx := t.Context()
	engine := newTestWorld(t, ctx)
	src := newLocalRepo(t)
	commit(t, src, "one")

	// Push master and topic.
	h := NewHelper(engine, testRepoKey, filepath.Join(src, ".git"))
	run(t, ctx, h, "push refs/heads/master:refs/heads/master\npush refs/heads/master:refs/heads/topic\n\n")

	// Delete topic and keep master.
	if got := run(t, ctx, h, "push :refs/heads/topic\n\n"); got != "ok refs/heads/topic\n\n" {
		t.Fatalf("delete = %q", got)
	}
	if got := run(t, ctx, h, "list\n"); strings.Contains(got, "refs/heads/topic") || !strings.Contains(got, "refs/heads/master") {
		t.Fatalf("list = %q", got)
	}
}

// TestHelperPushFromWorktree checks a push from a linked worktree of HEAD and
// of an abbreviated hash, the sources Git passes through as typed.
func TestHelperPushFromWorktree(t *testing.T) {
	// Commit in a linked worktree of a local repository.
	ctx := t.Context()
	engine := newTestWorld(t, ctx)
	src := newLocalRepo(t)
	commit(t, src, "one")
	wt := filepath.Join(t.TempDir(), "wt")
	gitCmd(t, src, "worktree", "add", "-q", "-b", "topic", wt)
	head := commit(t, wt, "two")
	gitDir := gitCmd(t, wt, "rev-parse", "--absolute-git-dir")

	// Push HEAD and an abbreviated hash from the worktree's Git directory.
	h := NewHelper(engine, testRepoKey, gitDir)
	if got := run(t, ctx, h, "push HEAD:refs/heads/topic\npush "+head[:9]+":refs/heads/short\n\n"); got != "ok refs/heads/topic\nok refs/heads/short\n\n" {
		t.Fatalf("push = %q", got)
	}
	list := run(t, ctx, h, "list\n")
	if !strings.Contains(list, head+" refs/heads/topic\n") || !strings.Contains(list, head+" refs/heads/short\n") {
		t.Fatalf("list = %q, want %s", list, head)
	}

	// A source that selects no object is refused for that ref alone.
	if got := run(t, ctx, h, "push refs/heads/missing:refs/heads/missing\n\n"); got != "error refs/heads/missing src refspec refs/heads/missing does not match any\n\n" {
		t.Fatalf("missing source push = %q", got)
	}
}

// TestHelperPushAnnotatedTags checks that a pushed annotated tag, packed or
// loose, keeps its tag object rather than the commit it peels to.
func TestHelperPushAnnotatedTags(t *testing.T) {
	// Tag one commit and pack the ref, then tag a second one and leave it loose.
	ctx := t.Context()
	engine := newTestWorld(t, ctx)
	src := newLocalRepo(t)
	commit(t, src, "one")
	gitCmd(t, src, "-c", "user.name=Test", "-c", "user.email=test@example.com", "tag", "-a", "-m", "packed", "packed")
	gitCmd(t, src, "pack-refs", "--all")
	commit(t, src, "two")
	gitCmd(t, src, "-c", "user.name=Test", "-c", "user.email=test@example.com", "tag", "-a", "-m", "loose", "loose")
	packed := gitCmd(t, src, "rev-parse", "refs/tags/packed")
	loose := gitCmd(t, src, "rev-parse", "refs/tags/loose")

	// Push both tags; the list reports each tag object.
	h := NewHelper(engine, testRepoKey, filepath.Join(src, ".git"))
	if got := run(t, ctx, h, "push refs/tags/packed:refs/tags/packed\npush refs/tags/loose:refs/tags/loose\n\n"); got != "ok refs/tags/packed\nok refs/tags/loose\n\n" {
		t.Fatalf("push = %q", got)
	}
	list := run(t, ctx, h, "list\n")
	if !strings.Contains(list, packed+" refs/tags/packed\n") || !strings.Contains(list, loose+" refs/tags/loose\n") {
		t.Fatalf("list = %q, want tag objects %s and %s", list, packed, loose)
	}

	// A fresh clone fetches the tag objects themselves.
	dst := newLocalRepo(t)
	fetch := NewHelper(engine, testRepoKey, filepath.Join(dst, ".git"))
	run(t, ctx, fetch, "fetch "+packed+" refs/tags/packed\nfetch "+loose+" refs/tags/loose\n\n")
	for _, hash := range []string{packed, loose} {
		if typ := gitCmd(t, dst, "cat-file", "-t", hash); typ != "tag" {
			t.Fatalf("%s fetched as %s, want tag", hash, typ)
		}
	}
}

// TestHelperAdoptRootSnapshot keeps the prepared read root across publication
// and clears the result of an attempt superseded at commit. The commit hook
// below models the ordered winner; the adapter run-through covers real replay.
func TestHelperAdoptRootSnapshot(t *testing.T) {
	for _, reorder := range []bool{false, true} {
		t.Run(map[bool]string{false: "same revision replacement", true: "superseded commit"}[reorder], func(t *testing.T) {
			// Prepare an immutable root on the first incarnation of the Repo.
			t.Setenv(world.ObjectSetExpectEnv, "on")
			ctx := t.Context()
			engine := newTestWorld(t, ctx)
			base := &bucket.ObjectRef{BucketId: "base"}
			winner := &bucket.ObjectRef{BucketId: "winner"}
			next := &bucket.ObjectRef{BucketId: "prepared"}
			state := world.NewEngineWorldState(engine, true)
			obj, err := state.CreateObject(ctx, testRepoKey, base)
			if err != nil {
				t.Fatal(err)
			}
			defer world.ReleaseObjectState(obj)
			base, rev, err := obj.GetRootRef(ctx)
			if err != nil {
				t.Fatal(err)
			}

			// A different root may have the same revision after recreation.
			installWinner := func() error {
				return world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
					if _, err := ws.DeleteObject(ctx, testRepoKey); err != nil {
						return err
					}
					created, err := ws.CreateObject(ctx, testRepoKey, winner)
					world.ReleaseObjectState(created)
					return err
				})
			}
			adopter := engine
			if reorder {
				adopter = &adoptionOrderEngine{Engine: engine, beforeRefusal: installWinner}
			} else if err := installWinner(); err != nil {
				t.Fatal(err)
			}

			// Neither a same-revision winner nor a discarded attempt is applied.
			h := NewHelper(adopter, testRepoKey, "")
			applied, err := h.adoptRoot(ctx, base, rev, next)
			if err != nil || applied {
				t.Fatalf("stale adoption = %v, %v; want not applied", applied, err)
			}
			got, _, err := obj.GetRootRef(ctx)
			if err != nil || !got.EqualsRef(winner) {
				t.Fatalf("winner = %v, %v", got, err)
			}
		})
	}
}

// adoptionOrderEngine injects one commit-time winner into the helper test.
// It stubs ordering only; both candidates use the real World transaction.
type adoptionOrderEngine struct {
	world.Engine
	// beforeRefusal installs the winner after discarding the first candidate.
	beforeRefusal func() error
}

// NewTransaction wraps only the first write's commit decision.
func (e *adoptionOrderEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || !write || e.beforeRefusal == nil {
		return tx, err
	}
	beforeRefusal := e.beforeRefusal
	e.beforeRefusal = nil
	return &adoptionOrderTx{Tx: tx, beforeRefusal: beforeRefusal}, nil
}

// adoptionOrderTx supersedes a fully prepared candidate before it publishes.
type adoptionOrderTx struct {
	world.Tx
	// beforeRefusal publishes the competing root on the real engine.
	beforeRefusal func() error
}

// Commit discards this attempt, installs the ordered winner, and refuses it.
func (t *adoptionOrderTx) Commit(context.Context) error {
	t.Discard()
	if err := t.beforeRefusal(); err != nil {
		return err
	}
	return world.ErrSuperseded
}

// newTestWorld returns an empty World. The first push creates the Repo object.
func newTestWorld(t *testing.T, ctx context.Context) world.Engine {
	t.Helper()
	return world_testbed.MustDefault(t, ctx).Engine
}

// newLocalRepo initializes a local repository on master.
func newLocalRepo(t *testing.T) string {
	// Isolate git from the host configuration.
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	// Initialize the repository on master.
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-q", "-b", "master")
	return dir
}

// commit records an empty commit and returns its hash.
func commit(t *testing.T, dir, msg string) string {
	t.Helper()
	gitCmd(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", msg)
	return gitCmd(t, dir, "rev-parse", "HEAD")
}

// gitCmd runs git in dir and returns its trimmed output.
func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// run sends input to the helper and returns its output.
func run(t *testing.T, ctx context.Context, h *Helper, input string) string {
	t.Helper()
	var out bytes.Buffer
	if err := h.Run(ctx, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
