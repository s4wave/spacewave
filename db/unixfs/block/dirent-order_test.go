package unixfs_block

import (
	"context"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	bucket_mock "github.com/s4wave/spacewave/db/bucket/mock"
)

// newDirentOrderTree opens a new empty directory in its own transaction.
func newDirentOrderTree(ctx context.Context, tb testing.TB) (*block.Transaction, *FSTree) {
	tb.Helper()
	btx, bcs := block.NewTransaction(bucket_mock.NewMockBucket("dirent-order", nil), nil, nil, nil)
	bcs.SetBlock(NewFSNode(NodeType_NodeType_DIRECTORY, 0o755, &timestamppb.Timestamp{Seconds: 1}), true)
	root, err := NewFSTree(ctx, bcs, NodeType_NodeType_DIRECTORY)
	if err != nil {
		tb.Fatal(err)
	}
	return btx, root
}

// direntOrders are the orders the benchmarks and tests add names in.
var direntOrders = []struct {
	// name names the sub-test.
	name string
	// apply reorders sorted names.
	apply func(names []string)
}{
	{name: "sorted", apply: func([]string) {}},
	{name: "reversed", apply: slices.Reverse[[]string]},
	{name: "shuffled", apply: func(names []string) {
		rand.New(rand.NewPCG(1, 2)).Shuffle(len(names), func(i, j int) { //nolint:gosec // a fixed order.
			names[i], names[j] = names[j], names[i]
		})
	}},
}

// direntNames returns n names in order.
func direntNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("file-%06d", i)
	}
	return names
}

// TestDirentOrderKeepsRoot checks that a directory's stored root depends only
// on its entries, whatever order they were added, replaced and removed in.
func TestDirentOrderKeepsRoot(t *testing.T) {
	// Store the same directory once per order.
	ctx := context.Background()
	ts := &timestamppb.Timestamp{Seconds: 2}
	var want *block.BlockRef
	for _, order := range direntOrders {
		t.Run(order.name, func(t *testing.T) {
			// Add a mix of files, directories and symlinks.
			btx, root := newDirentOrderTree(ctx, t)
			names := direntNames(100)
			order.apply(names)
			for _, name := range names {
				addOrderedDirent(t, root, name, ts)
			}

			// Remove and add back some entries, and remove others.
			for i, name := range names {
				if i%3 != 0 && name != "file-000000" && name != "file-000099" {
					continue
				}
				if found, err := root.Remove([]string{name}, nil); err != nil || !found {
					t.Fatalf("remove %q: found=%v err=%v", name, found, err)
				}
				addOrderedDirent(t, root, name, ts)
			}
			drop := []string{"file-000000", "file-000050", "file-000051", "file-000099", "missing"}
			if found, err := root.Remove(drop, nil); err != nil || !found {
				t.Fatalf("remove %q: found=%v err=%v", drop, found, err)
			}

			// Find every remaining entry in the same transaction.
			for _, name := range names {
				node, dirent, err := root.LookupFollowDirent(name)
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(drop, name) {
					if node != nil {
						t.Fatalf("%q is still present", name)
					}
					continue
				}
				if node == nil || dirent.GetName() != name || node.node.GetPermissions() != uint32(direntMode(name)) {
					t.Fatalf("lookup %q returned %v with node %v", name, dirent, node)
				}
			}

			// Require the same stored root as every other order.
			ref, _, err := btx.Write(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			if want == nil {
				want = ref
			}
			if !want.EqualsRef(ref) {
				t.Fatalf("root is %s, want %s", ref.MarshalString(), want.MarshalString())
			}
		})
	}
}

// addOrderedDirent adds the entry name to dir with a type and permissions that
// depend only on the name.
func addOrderedDirent(tb testing.TB, dir *FSTree, name string, ts *timestamppb.Timestamp) {
	tb.Helper()
	var err error
	switch mode := direntMode(name); mode % 3 {
	case 0:
		_, err = dir.Mkdir(mode, ts, name)
	case 1:
		_, err = dir.Mknod(name, NodeType_NodeType_FILE, nil, mode, ts)
	default:
		var link *FSTree
		link, err = dir.Symlink(true, name, NewFSSymlink(NewFSPath([]string{name}, false)), ts)
		if err == nil {
			err = link.SetPermissions(mode)
		}
	}
	if err != nil {
		tb.Fatal(err)
	}
}

// direntMode returns permissions that differ between nearby names.
func direntMode(name string) fs.FileMode {
	var sum fs.FileMode
	for _, c := range name {
		sum = sum*7 + fs.FileMode(c)
	}
	return 0o400 | sum&0o377
}

// BenchmarkDirentInsert adds files to one directory in a single transaction,
// as a batch upload's merge does under the World's writer.
func BenchmarkDirentInsert(b *testing.B) {
	benchmarkDirentOrders(b, func(b *testing.B, names []string) {
		_, root := newDirentOrderTree(b.Context(), b)
		for _, name := range names {
			if _, err := root.Mknod(name, NodeType_NodeType_FILE, nil, 0o644, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkDirentReplace adds files to one directory, then removes and adds
// back each of them, as a batch that replaces files does.
func BenchmarkDirentReplace(b *testing.B) {
	benchmarkDirentOrders(b, func(b *testing.B, names []string) {
		_, root := newDirentOrderTree(b.Context(), b)
		if _, err := root.Mkdir(0o755, nil, slices.Clone(names)...); err != nil {
			b.Fatal(err)
		}
		for _, name := range names {
			if _, err := root.Remove([]string{name}, nil); err != nil {
				b.Fatal(err)
			}
			if _, err := root.Mknod(name, NodeType_NodeType_FILE, nil, 0o644, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// benchmarkDirentOrders runs op with each directory size and name order.
func benchmarkDirentOrders(b *testing.B, op func(b *testing.B, names []string)) {
	for _, size := range []int{100, 1000, 4000} {
		for _, order := range direntOrders {
			b.Run(order.name+"/"+strconv.Itoa(size), func(b *testing.B) {
				names := direntNames(size)
				order.apply(names)
				b.ReportAllocs()
				for b.Loop() {
					op(b, names)
				}
			})
		}
	}
}
