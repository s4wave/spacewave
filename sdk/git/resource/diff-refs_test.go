package resource_git

import (
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/memfs"
	"github.com/go-git/go-billy/v6/util"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/storage/memory"
)

// TestDiffRefsReadsOldToNew checks that a commit's own patch adds what the
// commit added, that a first commit has a patch, and that two named revisions
// keep the order the caller gave.
func TestDiffRefsReadsOldToNew(t *testing.T) {
	// Commit one line, then replace it.
	fs := memfs.New()
	repo, err := git.Init(memory.NewStorage(), git.WithWorkTree(fs))
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, line := range []string{"Serves four.", "Serves six."} {
		if err := util.WriteFile(fs, "soup.md", []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add("soup.md"); err != nil {
			t.Fatal(err)
		}
		hash, err := wt.Commit(line, &git.CommitOptions{
			Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Unix(1, 0)},
		})
		if err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, hash.String())
	}

	// Read each patch for the lines it adds and removes.
	for _, tc := range []struct {
		name, refA, refB string
		has, lacks       []string
	}{
		{"commit", hashes[1], "", []string{"-Serves four.", "+Serves six."}, nil},
		{"first commit", hashes[0], "", []string{"+Serves four."}, []string{"-Serves four."}},
		{"two refs", hashes[1], hashes[0], []string{"-Serves six.", "+Serves four."}, nil},
	} {
		patch, err := diffRefs(t.Context(), repo, tc.refA, tc.refB)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		text := patch.String()
		for _, want := range tc.has {
			if !strings.Contains(text, want) {
				t.Errorf("%s: patch lacks %q:\n%s", tc.name, want, text)
			}
		}
		for _, reject := range tc.lacks {
			if strings.Contains(text, reject) {
				t.Errorf("%s: patch has %q:\n%s", tc.name, reject, text)
			}
		}
	}
}
