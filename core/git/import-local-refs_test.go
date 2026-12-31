package s4wave_git

import (
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/storer"
	git_block "github.com/s4wave/spacewave/db/git/block"
)

// TestImportLocalRepoToRefDropsDeletedBranches imports many branches, deletes
// most of them and imports again. The second snapshot must hold exactly the
// branches left, and the first must keep all of its own.
func TestImportLocalRepoToRefDropsDeletedBranches(t *testing.T) {
	// Import a repository with many branches.
	ctx, ws := localImportWorld(t)
	source, repo, head := createLocalRepo(t)
	const branches = 300
	name := func(i int) plumbing.ReferenceName {
		return plumbing.NewBranchReferenceName("topic/" + strconv.Itoa(i))
	}
	for i := range branches {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(name(i), head)); err != nil {
			t.Fatal(err)
		}
	}
	all, _, _, err := ImportLocalRepoToRef(ctx, ws, source)
	if err != nil {
		t.Fatal(err)
	}

	// Delete all but every tenth, then import again.
	for i := range branches {
		if i%10 != 0 {
			if err := repo.Storer.RemoveReference(name(i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	some, _, _, err := ImportLocalRepoToRef(ctx, ws, source)
	if err != nil {
		t.Fatal(err)
	}

	// Each snapshot lists its own branches, and only the second equals the source.
	names := func(refs storer.ReferenceStorer) map[plumbing.ReferenceName]struct{} {
		got := make(map[plumbing.ReferenceName]struct{})
		forEachReference(t, refs, func(ref *plumbing.Reference) { got[ref.Name()] = struct{}{} })
		return got
	}
	want := names(repo.Storer)
	withImportedStore(t, ctx, ws, some, func(store *git_block.Store) {
		if got := names(store); !maps.Equal(got, want) {
			t.Errorf("%d references after deleting branches, want %d", len(got), len(want))
		}
	})
	withImportedStore(t, ctx, ws, all, func(store *git_block.Store) {
		got := slices.Collect(maps.Keys(names(store)))
		if len(got) != len(want)+branches-branches/10 {
			t.Errorf("the first snapshot has %d references, want %d", len(got), len(want)+branches-branches/10)
		}
	})
}
