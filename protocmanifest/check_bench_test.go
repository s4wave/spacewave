//go:build !js

package protocmanifest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	protogen_cache "github.com/aperturerobotics/common/protogen/cache"
)

func BenchmarkMismatchedPackages(b *testing.B) {
	dir := b.TempDir()
	const modPath = "github.com/s4wave/spacewave"
	run := &protogen_cache.RunCache{
		Packages: make(map[string]*protogen_cache.PackageInfo, 24),
	}
	files := make([]string, 0, 48)
	for i := range 24 {
		pkgRel := fmt.Sprintf("pkg%02d", i)
		pkgDir := filepath.Join(dir, pkgRel)
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			b.Fatal(err)
		}
		var group []string
		for j := range 2 {
			rel := filepath.Join(pkgRel, fmt.Sprintf("file%d.proto", j))
			if err := os.WriteFile(filepath.Join(dir, rel), []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
				b.Fatal(err)
			}
			files = append(files, rel)
			group = append(group, rel)
		}
		pkgKey := protogen_cache.GetPackageKey(modPath, group[0])
		run.Packages[pkgKey] = &protogen_cache.PackageInfo{
			ProtoFiles: group,
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		stale, err := mismatchedPackages(dir, modPath, run, files)
		if err != nil || len(stale) != 24 {
			b.Fatalf("mismatchedPackages: len=%d err=%v", len(stale), err)
		}
	}
}
