package forge_lib_git_clone

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/client"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/pkg/errors"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	"github.com/s4wave/spacewave/forge/testbed"
	"github.com/sirupsen/logrus"
)

// commitFile writes name with body in the source worktree and commits it.
func commitFile(t *testing.T, dir string, wt *git.Worktree, name, body string) plumbing.Hash {
	// Attribute fixture failures to the calling test.
	t.Helper()

	// Stage the file for the next commit.
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err.Error())
	}
	if _, err := wt.Add(name); err != nil {
		t.Fatal(err.Error())
	}

	// Commit the staged file.
	sig := &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()}
	hash, err := wt.Commit(name, &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err.Error())
	}
	return hash
}

// TestCloneOrFetchDepthOne clones a repository at depth one, then fetches it
// again after two upstream commits, and checks which commits each run stored.
func TestCloneOrFetchDepthOne(t *testing.T) {
	// Build a source repository with two commits.
	dir := t.TempDir()
	src, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	srcWt, err := src.Worktree()
	if err != nil {
		t.Fatal(err.Error())
	}
	first := commitFile(t, dir, srcWt, "a.txt", "a\n")
	pinned := commitFile(t, dir, srcWt, "b.txt", "b\n")

	// Start the World testbed.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tb.Release()
	ws, sender := tb.WorldState, tb.Volume.GetPeerID()
	le := logrus.NewEntry(logrus.New())
	host := &forge_hostaccess.Policy{ReadPaths: []string{dir}}

	// Configure a single-branch, tagless, depth-one clone with a worktree.
	conf := &Config{
		ObjectKey: "repo",
		CloneOpts: &git_block.CloneOpts{
			Url:          (&url.URL{Scheme: "file", Path: dir}).String(),
			Depth:        1,
			SingleBranch: true,
			TagMode:      git_block.TagMode_TagMode_NONE,
		},
		WorktreeOpts: &git_world.GitCreateWorktreeOp{
			ObjectKey:     "repo/worktree",
			WorkdirRef:    &unixfs_world.UnixfsRef{ObjectKey: "repo/workdir"},
			CreateWorkdir: true,
		},
	}

	// storedCommits returns the commits held by the repository object.
	storedCommits := func() map[plumbing.Hash]bool {
		commits := make(map[plumbing.Hash]bool)
		_, _, err := git_world.AccessWorldObjectRepo(ctx, ws, "repo", false, nil, nil, nil, func(repo *git.Repository) error {
			iter, err := repo.CommitObjects()
			if err != nil {
				return err
			}
			return iter.ForEach(func(c *object.Commit) error {
				commits[c.Hash] = true
				return nil
			})
		})
		if err != nil {
			t.Fatal(err.Error())
		}
		return commits
	}

	// A single-branch clone of the remote HEAD tracks it as origin/HEAD.
	remoteRef := plumbing.NewRemoteHEADReferenceName("origin")

	// refs returns the worktree's checked-out commit and the remote-tracking tip.
	refs := func() (checkedOut, fetched plumbing.Hash) {
		// Read HEAD through the worktree's own reference store.
		err := git_world.AccessWorldObjectRepoWithWorktree(ctx, le, ws, "repo", "repo/worktree", time.Now(), false, "", func(repo *git.Repository, _ billy.Filesystem) error {
			head, err := repo.Head()
			if err != nil {
				return err
			}
			checkedOut = head.Hash()
			return nil
		})
		if err != nil {
			t.Fatal(err.Error())
		}

		// Read the remote-tracking ref from the repository.
		_, _, err = git_world.AccessWorldObjectRepo(ctx, ws, "repo", false, nil, nil, nil, func(repo *git.Repository) error {
			remote, err := repo.Reference(remoteRef, true)
			if err != nil {
				return errors.Wrap(err, remoteRef.String())
			}
			fetched = remote.Hash()
			return nil
		})
		if err != nil {
			t.Fatal(err.Error())
		}
		return checkedOut, fetched
	}

	// Clone and check that only the tip commit arrived and is checked out.
	if _, err := conf.CloneOrFetch(ctx, le, host, ws, sender, timestamp.Now(), nil, nil); err != nil {
		t.Fatal(err.Error())
	}
	if got := storedCommits(); len(got) != 1 || !got[pinned] || got[first] {
		t.Fatalf("clone stored %v, want only %v", got, pinned)
	}
	if checkedOut, fetched := refs(); checkedOut != pinned || fetched != pinned {
		t.Fatalf("after clone: checked out %v, fetched %v, want %v", checkedOut, fetched, pinned)
	}

	// Add two upstream commits and fetch again.
	skipped := commitFile(t, dir, srcWt, "c.txt", "c\n")
	newest := commitFile(t, dir, srcWt, "d.txt", "d\n")
	if _, err := conf.CloneOrFetch(ctx, le, host, ws, sender, timestamp.Now(), nil, nil); err != nil {
		t.Fatal(err.Error())
	}

	// Check that the fetch added only the new tip and left the worktree pinned.
	got := storedCommits()
	if len(got) != 2 || !got[pinned] || !got[newest] || got[skipped] {
		t.Fatalf("fetch stored %v, want only %v and %v", got, pinned, newest)
	}
	if checkedOut, fetched := refs(); checkedOut != pinned || fetched != newest {
		t.Fatalf("after fetch: checked out %v, fetched %v, want %v and %v", checkedOut, fetched, pinned, newest)
	}
}

// createHostRepository creates a repository with one commit on the host and
// returns its directory.
func createHostRepository(t *testing.T) string {
	// Attribute fixture failures to the calling test.
	t.Helper()

	// Commit one file to a new repository.
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, wt, "private.txt", "private\n")
	return dir
}

// TestCloneOrFetchRefusesHostRepository runs a job that asks for a repository
// on the Worker's host, by its config or by the remote it left in the World.
func TestCloneOrFetchRefusesHostRepository(t *testing.T) {
	// Start the World testbed beside a granted and a private repository.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	ws, sender := tb.WorldState, tb.Volume.GetPeerID()
	le := logrus.NewEntry(logrus.New())
	granted, private := createHostRepository(t), createHostRepository(t)
	fileURL := func(dir string) string { return (&url.URL{Scheme: "file", Path: dir}).String() }
	clone := func(host *forge_hostaccess.Policy, key, repoURL string) error {
		conf := &Config{ObjectKey: key, CloneOpts: &git_block.CloneOpts{Url: repoURL, DisableCheckout: true}}
		_, err := conf.CloneOrFetch(ctx, le, host, ws, sender, timestamp.Now(), nil, nil)
		return err
	}

	// A job reads no repository that the operator did not list for reading.
	host := &forge_hostaccess.Policy{ReadPaths: []string{granted}}
	for name, tc := range map[string]struct {
		host *forge_hostaccess.Policy
		url  string
	}{
		"no policy":       {nil, fileURL(private)},
		"file url":        {host, fileURL(private)},
		"local path":      {host, private},
		"git directory":   {host, fileURL(filepath.Join(private, ".git"))},
		"below a grant":   {host, fileURL(filepath.Join(granted, ".git"))},
		"dotted spelling": {host, fileURL(granted + "/../" + filepath.Base(private))},
		"writable":        {&forge_hostaccess.Policy{WritePaths: []string{private}}, fileURL(private)},
	} {
		if err := clone(tc.host, "refused", tc.url); !errors.Is(err, forge_hostaccess.ErrDenied) {
			t.Errorf("%s: err = %v, want ErrDenied", name, err)
		}
	}
	obj, exists, err := ws.GetObject(ctx, "refused")
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("a refused clone left a repository in the World")
	}

	// A granted repository clones, and fetches again.
	for range 2 {
		if err := clone(host, "repo", fileURL(granted)); err != nil {
			t.Fatal(err)
		}
	}

	// Point the stored remote at the private repository, as a writer can.
	_, _, err = git_world.AccessWorldObjectRepo(ctx, ws, "repo", true, nil, nil, nil, func(repo *git.Repository) error {
		conf, err := repo.Config()
		if err != nil {
			return err
		}
		conf.Remotes["origin"].URLs = []string{fileURL(private)}
		return repo.SetConfig(conf)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := clone(host, "repo", fileURL(granted)); !errors.Is(err, forge_hostaccess.ErrDenied) {
		t.Errorf("fetch from a replaced remote: err = %v, want ErrDenied", err)
	}
}

// TestCloneOrFetchOpensOnlyTheListedDirectory asks for repositories that the
// Git client would find beside a listed directory, or on another host.
func TestCloneOrFetchOpensOnlyTheListedDirectory(t *testing.T) {
	// Start the World testbed.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Put a private bare repository beside a listed directory without one, and
	// beside a listed path that does not exist.
	root, source := t.TempDir(), createHostRepository(t)
	allowed, missing := filepath.Join(root, "allowed_dir"), filepath.Join(root, "missing")
	if err := os.Mkdir(allowed, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{allowed + ".git", missing + ".git", filepath.Join(root, "bare")} {
		if _, err := git.PlainClone(dir, &git.CloneOptions{URL: source, Bare: true}); err != nil {
			t.Fatal(err)
		}
	}

	// Point the .git file of a listed directory at the private repository.
	linked := filepath.Join(root, "linked")
	if err := os.Mkdir(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: "+allowed+".git\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Only a repository in the listed directory itself is cloned.
	bare := filepath.Join(root, "bare")
	host := &forge_hostaccess.Policy{ReadPaths: []string{allowed, missing, linked, bare, source}}
	for name, tc := range map[string]struct {
		url  string
		want error
	}{
		"sibling":            {"file://" + allowed, transport.ErrRepositoryNotFound},
		"sibling path":       {allowed, transport.ErrRepositoryNotFound},
		"sibling of missing": {"file://" + missing, transport.ErrRepositoryNotFound},
		"git file":           {"file://" + linked, forge_hostaccess.ErrDenied},
		"other host":         {"file://elsewhere" + source, forge_hostaccess.ErrDenied},
		"localhost":          {"file://localhost" + source, forge_hostaccess.ErrDenied},
		"worktree":           {"file://" + source, nil},
		"bare":               {"file://" + bare, nil},
	} {
		conf := &Config{ObjectKey: name, CloneOpts: &git_block.CloneOpts{Url: tc.url, DisableCheckout: true}}
		_, err := conf.CloneOrFetch(ctx, logrus.NewEntry(logrus.New()), host, tb.WorldState, tb.Volume.GetPeerID(), timestamp.Now(), nil, nil)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}

	// The loader also refuses a host that the Git client leaves in the URL.
	loader := &hostLoader{host: host}
	if _, err := loader.Load(&url.URL{Scheme: "file", Host: "elsewhere", Path: source}); !errors.Is(err, forge_hostaccess.ErrDenied) {
		t.Errorf("URL with a host: err = %v, want ErrDenied", err)
	}
}

// TestCloneOrFetchRefusesHostSSHKeys runs jobs that name an SSH remote and
// bring no key, and checks that none reaches the Worker's SSH agent or the
// remote.
func TestCloneOrFetchRefusesHostSSHKeys(t *testing.T) {
	// Start the World testbed.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Stand in for the Worker's SSH agent and for the remote.
	socket := filepath.Join(t.TempDir(), "agent")
	t.Setenv("SSH_AUTH_SOCK", socket)
	var reached atomic.Int32
	listen := func(network, addr string) net.Addr {
		lis, err := net.Listen(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lis.Close() })
		go func() {
			for {
				conn, err := lis.Accept()
				if err != nil {
					return
				}
				reached.Add(1)
				_ = conn.Close()
			}
		}()
		return lis.Addr()
	}
	listen("unix", socket)
	remote := "ssh://git@" + listen("tcp", "127.0.0.1:0").String() + "/repo.git"

	// Store a repository whose remote a later fetch follows.
	granted := createHostRepository(t)
	host := &forge_hostaccess.Policy{ReadPaths: []string{granted}}
	run := func(key, repoURL string, auth client.SSHAuth) error {
		conf := &Config{ObjectKey: key, CloneOpts: &git_block.CloneOpts{Url: repoURL, DisableCheckout: true}}
		_, err := conf.CloneOrFetch(ctx, logrus.NewEntry(logrus.New()), host, tb.WorldState, tb.Volume.GetPeerID(), timestamp.Now(), auth, nil)
		return err
	}
	if err := run("repo", granted, nil); err != nil {
		t.Fatal(err)
	}
	_, _, err = git_world.AccessWorldObjectRepo(ctx, tb.WorldState, "repo", true, nil, nil, nil, func(repo *git.Repository) error {
		conf, err := repo.Config()
		if err != nil {
			return err
		}
		conf.Remotes["origin"].URLs = []string{remote}
		return repo.SetConfig(conf)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Resolve the credentials of a job that sets none, and of one that only
	// names a user.
	empty, err := (&git_block.AuthOpts{}).ResolveAuth(ctx, tb.Bus)
	if err != nil {
		t.Fatal(err)
	}
	userOnly, err := (&git_block.AuthOpts{Username: "git"}).ResolveAuth(ctx, tb.Bus)
	if err != nil {
		t.Fatal(err)
	}

	// Every spelling is refused before the Worker contacts anything.
	for _, tc := range []struct {
		name, key, url string
		auth           client.SSHAuth
	}{
		{"ssh url", "refused", remote, empty},
		{"scp-like", "refused", "git@127.0.0.1:repo.git", empty},
		{"stored remote", "repo", granted, empty},
		{"user only", "refused", remote, userOnly},
	} {
		if err := run(tc.key, tc.url, tc.auth); !errors.Is(err, ErrNoSSHKey) {
			t.Errorf("%s: err = %v, want ErrNoSSHKey", tc.name, err)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("refused jobs opened %d connections to the SSH agent or the remote", n)
	}
}
