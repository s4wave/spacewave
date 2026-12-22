package packcopy_world

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/block/packcopy"
	git_block "github.com/s4wave/spacewave/db/git/block"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/sirupsen/logrus"
)

// writePageTreeModules stores a git Repo whose module references are a page
// tree of count Submodule values, each a block that references a Repo of its
// own, and returns the Repo's ref. The values are typed blocks only the
// tree's owner names, so a walk types them only by carrying the owner's value
// type through the tree's root and every page above a leaf.
func writePageTreeModules(t *testing.T, store block.StoreOps, count int) *block.BlockRef {
	// Start a Repo whose module reference tree is a page tree.
	t.Helper()
	ctx := t.Context()
	tx, cursor := block.NewTransaction(store, nil, nil, nil)
	root := git_block.NewRepo()
	root.ModuleReferencesStore.KvtxRoot = kvtx_block.NewKeyValueStore(kvtx_block.KVImplType_KV_IMPL_TYPE_PAGE_TREE)
	cursor.SetBlock(root, true)

	// Build the tree's transaction at the Repo's module reference store.
	mods, modsCursor, err := root.FollowModuleReferencesStore(ctx, cursor)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := mods.BuildModRefTree(ctx, modsCursor)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Discard()

	// Store each Submodule with a Repo no other Submodule shares.
	for i := range count {
		name := "module-" + strconv.Itoa(i)
		_, value := block.NewTransaction(store, nil, nil, nil)
		value.SetBlock(git_block.NewSubmodule(name, nil), true)
		sub := git_block.NewRepo()
		sub.GitConfig = "[user]\n\tname = " + name + "\n"
		value.FollowRef(2, nil).SetBlock(sub, true)
		if err := tree.SetCursorAtKey(ctx, []byte(name), value, false); err != nil {
			t.Fatal(err)
		}
	}

	// Commit the tree into the Repo and write the Repo.
	if err := tree.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ref, _, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestTyperTypesPageTreeValues checks that the Typer types the values of a
// page tree by the store that owns the tree: the tree's root and its pages
// pass the value type down to every leaf, so each Submodule is typed and the
// Repo it references is typed below it, and the pages report their own kind.
// A Typer that dropped the value type at the root or at a page returned the
// values with no type, and a copy took them for blocks it could not descend.
func TestTyperTypesPageTreeValues(t *testing.T) {
	// Store enough Submodules that an internal page sits over the leaves.
	const modules = 600
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	root := writePageTreeModules(t, store, modules)

	// Decode every block from the Repo down under the type its holder gave.
	typer := &Typer{le: logrus.NewEntry(logrus.New()), untyped: make(map[string]uint64)}
	queue := []packcopy.TypedRef{{Ref: root, Type: &nodeType{ctor: git_block.NewRepoBlock}}}
	seen := map[string]struct{}{root.MarshalString(): {}}
	kinds := make(map[string]int)
	var submodules, repos int
	for len(queue) != 0 {
		// Count the block by its kind and by its git type.
		next := queue[0]
		queue = queue[1:]
		kinds[typer.Kind(next.Type)]++
		switch next.Type.(*nodeType).ctor().(type) {
		case *git_block.Submodule:
			submodules++
		case *git_block.Repo:
			repos++
		}

		// Read the block and take its typed refs.
		data, found, err := store.GetBlock(ctx, next.Ref)
		if err != nil || !found {
			t.Fatalf("block %s: found %v, err %v", next.Ref.MarshalString(), found, err)
		}
		dec, ok, err := typer.Decode(ctx, next.Type, next.Ref, data)
		if err != nil || !ok {
			t.Fatalf("decode %s as %s: ok %v, err %v", next.Ref.MarshalString(), typer.Kind(next.Type), ok, err)
		}

		// Queue each ref once, and refuse one the holder left untyped.
		for _, ref := range dec.Refs {
			if _, ok := ref.Type.(*nodeType); !ok {
				t.Fatalf("%s block %s holds the untyped ref %s", typer.Kind(next.Type), next.Ref.MarshalString(), ref.Ref.MarshalString())
			}
			key := ref.Ref.MarshalString()
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			queue = append(queue, ref)
		}
	}

	// Every Submodule and its Repo was typed, below a tree of several pages,
	// which only an internal page joins, and no ref was counted untyped.
	if submodules != modules || repos != modules+1 {
		t.Fatalf("typed %d submodules and %d repos, want %d and %d", submodules, repos, modules, modules+1)
	}
	if kinds[KindPageTreePage] < 3 || kinds[KindOther] != submodules+repos {
		t.Fatalf("kinds: %v, want several page tree pages and the git blocks as other", kinds)
	}
	if untyped := typer.Untyped(); len(untyped) != 0 {
		t.Fatalf("untyped refs: %v", untyped)
	}
}
