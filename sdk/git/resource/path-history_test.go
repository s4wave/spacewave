package resource_git

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/memfs"
	"github.com/go-git/go-billy/v6/util"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// TestLogOfPath checks that a log of a path lists the commits that changed it,
// and pages over those alone.
func TestLogOfPath(t *testing.T) {
	// Open an empty repository.
	fs := memfs.New()
	repo, err := git.Init(memory.NewStorage(), git.WithWorkTree(fs))
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}

	// commit writes files, removing those without content, and names the commit
	// for its message. A clock that ticks once per commit fixes their order.
	var clock int64
	commit := func(message string, files map[string]string, parents ...plumbing.Hash) plumbing.Hash {
		t.Helper()
		for path, content := range files {
			if content == "" {
				if _, err := wt.Remove(path); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := util.WriteFile(fs, path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := wt.Add(path); err != nil {
				t.Fatal(err)
			}
		}
		clock++
		hash, err := wt.Commit(message, &git.CommitOptions{
			Author:            &object.Signature{Name: "Test", Email: "test@example.com", When: time.Unix(clock, 0)},
			AllowEmptyCommits: true,
			Parents:           parents,
		})
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}

	// Edit two recipes on two branches, merge them, and turn a file into a
	// folder.
	commit("add soup", map[string]string{"soup.md": "Serves four."})
	base := commit("add rye", map[string]string{"breads/rye.md": "Rest an hour.", "notes": "Buy flour."})
	side := commit("edit rye", map[string]string{"breads/rye.md": "Rest two hours."})
	if err := wt.Reset(&git.ResetOptions{Commit: base, Mode: git.HardReset}); err != nil {
		t.Fatal(err)
	}
	mainHead := commit("edit soup", map[string]string{"soup.md": "Serves six."})
	commit("merge", map[string]string{"breads/rye.md": "Rest two hours."}, mainHead, side)
	commit("remove soup", map[string]string{"soup.md": ""})
	commit("split notes", map[string]string{"notes": ""})
	commit("add notes folder", map[string]string{"notes/flour.md": "Buy rye flour."})

	// Compare the messages of each log.
	log := func(ctx context.Context, req *s4wave_git.LogRequest) ([]string, bool, error) {
		resp, err := readLog(ctx, repo, req)
		var messages []string
		for _, c := range resp.GetCommits() {
			messages = append(messages, c.GetMessage())
		}
		return messages, resp.GetHasMore(), err
	}
	for name, tc := range map[string]struct {
		req  *s4wave_git.LogRequest
		want []string
		more bool
	}{
		"file with its removal":       {&s4wave_git.LogRequest{Path: "soup.md"}, []string{"remove soup", "edit soup", "add soup"}, false},
		"a merge that takes one side": {&s4wave_git.LogRequest{Path: "/breads/rye.md"}, []string{"edit rye", "add rye"}, false},
		"folder":                      {&s4wave_git.LogRequest{Path: "breads"}, []string{"edit rye", "add rye"}, false},
		"a file that became a folder": {&s4wave_git.LogRequest{Path: "notes"}, []string{"add notes folder", "split notes", "add rye"}, false},
		"a path below a former file":  {&s4wave_git.LogRequest{Path: "notes/flour.md"}, []string{"add notes folder"}, false},
		"a path nobody added":         {&s4wave_git.LogRequest{Path: "cake.md"}, nil, false},
		"first page":                  {&s4wave_git.LogRequest{Path: "soup.md", Limit: 2}, []string{"remove soup", "edit soup"}, true},
		"last page":                   {&s4wave_git.LogRequest{Path: "soup.md", Limit: 2, Offset: 2}, []string{"add soup"}, false},
		"since a commit":              {&s4wave_git.LogRequest{Path: "soup.md", SinceRef: mainHead.String()}, []string{"remove soup"}, false},
	} {
		got, more, err := log(t.Context(), tc.req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(got, tc.want) || more != tc.more {
			t.Errorf("%s: got %q, more %v, want %q, more %v", name, got, more, tc.want, tc.more)
		}
	}

	// A log without a path lists every commit, the merged one in its place.
	all := []string{"add notes folder", "split notes", "remove soup", "merge", "edit soup", "edit rye", "add rye", "add soup"}
	if got, _, err := log(t.Context(), &s4wave_git.LogRequest{}); err != nil || !slices.Equal(got, all) {
		t.Errorf("whole log: got %q, %v, want %q", got, err, all)
	}

	// A caller that left stops the scan.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := log(ctx, &s4wave_git.LogRequest{Path: "cake.md"}); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled log: %v", err)
	}
}
