//go:build !js

package bldr_plugin_compiler_go

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestBuildDefAssetHrefsRejectsSiblingPrefixTraversal verifies sibling-prefix
// paths like ../assets-evil/file cannot bypass outAssetsPath containment.
func TestBuildDefAssetHrefsRejectsSiblingPrefixTraversal(t *testing.T) {
	root := t.TempDir()
	outAssets := filepath.Join(root, "assets")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(root, "pkg", "a.go"), "package pkg\nvar x string\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	codeFiles := map[string][]*ast.File{"example.com/pkg": {file}}
	pkgs := map[string]map[string]*AssetHrefArgs{
		"example.com/pkg": {
			"x": {AssetPath: "../assets-evil/leak.js"},
		},
	}

	if defs, err := BuildDefAssetHrefs(logrus.NewEntry(logrus.New()), codeFiles, fset, pkgs, outAssets, "demo", false); err == nil {
		t.Fatalf("expected sibling-prefix traversal error, got %+v", defs)
	}
}

// TestBuildDefAssetsRejectsSiblingPrefixTraversal verifies sibling-prefix
// source and destination paths are rejected by BuildDefAssets.
func TestBuildDefAssetsRejectsSiblingPrefixTraversal(t *testing.T) {
	root := t.TempDir()
	outAssets := filepath.Join(root, "assets")
	pkgDir := filepath.Join(root, "pkg")
	evilSrc := filepath.Join(root, "pkg-evil")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(evilSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evilSrc, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(pkgDir, "a.go"), "package pkg\nvar x string\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	codeFiles := map[string][]*ast.File{"example.com/pkg": {file}}

	// Reject sibling-prefix destination traversal.
	toBad := map[string]map[string]*AssetArgs{
		"example.com/pkg": {"x": {FromPath: "ok.txt", ToPath: "../assets-evil/out.txt"}},
	}
	if _, _, err := BuildDefAssets(logrus.NewEntry(logrus.New()), codeFiles, fset, toBad, outAssets, "demo", false); err == nil {
		t.Fatal("expected destination sibling-prefix traversal error")
	}

	// Reject sibling-prefix source traversal.
	fromBad := map[string]map[string]*AssetArgs{
		"example.com/pkg": {"x": {FromPath: "../pkg-evil/secret.txt", ToPath: "out.txt"}},
	}
	if _, _, err := BuildDefAssets(logrus.NewEntry(logrus.New()), codeFiles, fset, fromBad, outAssets, "demo", false); err == nil {
		t.Fatal("expected source sibling-prefix traversal error")
	}
}
