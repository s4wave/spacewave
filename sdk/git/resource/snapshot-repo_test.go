package resource_git

import (
	"strings"
	"testing"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/storage/memory"
)

// TestSnapshotRepoRemoteBranches checks that a clone lists the branches of its
// remote that no local branch matches.
func TestSnapshotRepoRemoteBranches(t *testing.T) {
	// Lay out the refs of a clone whose main moved on from its remote's old.
	repo, err := git.Init(memory.NewStorage())
	if err != nil {
		t.Fatal(err)
	}
	one := plumbing.NewHash(strings.Repeat("1", 40))
	two := plumbing.NewHash(strings.Repeat("2", 40))
	for _, ref := range []*plumbing.Reference{
		plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/none"),
		plumbing.NewHashReference("refs/heads/main", one),
		plumbing.NewHashReference("refs/heads/old", one),
		plumbing.NewHashReference("refs/remotes/origin/main", one),
		plumbing.NewHashReference("refs/remotes/origin/old", two),
		plumbing.NewHashReference("refs/remotes/origin/holiday", two),
		plumbing.NewSymbolicReference("refs/remotes/origin/HEAD", "refs/remotes/origin/main"),
	} {
		if err := repo.Storer.SetReference(ref); err != nil {
			t.Fatal(err)
		}
	}

	// Count the listed branches, whose order the storage chooses.
	snap := &RepoSnapshot{}
	if err := SnapshotRepo(repo, snap); err != nil {
		t.Fatal(err)
	}
	listed := make(map[string]string)
	for _, branch := range snap.Branches {
		listed[branch.Name] = branch.CommitHash
	}
	if len(snap.Branches) != 4 || listed["main"] != one.String() || listed["old"] != one.String() ||
		listed["origin/old"] != two.String() || listed["origin/holiday"] != two.String() {
		t.Fatalf("unexpected branches: %v", snap.Branches)
	}
}
