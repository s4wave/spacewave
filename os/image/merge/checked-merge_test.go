package os_image_merge

import (
	"io"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// TestMergePackageTreesCheckedReportsCollisions verifies ordered precedence and
// deterministic collision reporting without copying blocks.
func TestMergePackageTreesCheckedReportsCollisions(t *testing.T) {
	// Compose three package trees where the third overrides a file from the first.
	ctx := t.Context()
	base := makeTarCursor(t, map[string][]byte{
		"bin/busybox": []byte("bb-base"),
		"etc/profile": []byte("base-profile"),
	})
	netPkg := makeTarCursor(t, map[string][]byte{
		"usr/bin/ip": []byte("iproute2"),
	})
	override := makeTarCursor(t, map[string][]byte{
		"etc/profile": []byte("override-profile"),
	})
	res, err := MergePackageTreesChecked(ctx, []NamedTree{
		{Name: "busybox", Cursor: base},
		{Name: "iproute2", Cursor: netPkg},
		{Name: "skiff-override", Cursor: override},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()

	// Confirm the collision record names the overridden and winning packages.
	wantCollisions := []MergeCollision{
		{Path: "etc/profile", OverriddenTree: "busybox", WinningTree: "skiff-override"},
	}
	if !slices.Equal(res.Collisions, wantCollisions) {
		t.Fatalf("collisions = %+v, want %+v", res.Collisions, wantCollisions)
	}
	if res.FileCount != 3 {
		t.Fatalf("file count = %d, want 3", res.FileCount)
	}

	// Confirm reading etc/profile from the merged cursor yields the winning bytes.
	h, err := unixfs.NewFSHandle(res.Root)
	if err != nil {
		t.Fatal(err)
	}
	f, err := unixfs_iofs.NewFS(ctx, h).Open("etc/profile")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "override-profile" {
		t.Fatalf("merged etc/profile = %q, want %q", string(data), "override-profile")
	}
}
