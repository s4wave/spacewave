package block_gc

import (
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

// TestKindTableCoversEveryKindConstant checks that every byte kind constant
// declared in records.go has a non-unused row in kindTable, and that live and
// retired kind sets are disjoint.
func TestKindTableCoversEveryKindConstant(t *testing.T) {
	// Parse records.go and type-check its constant declarations so a new
	// kind constant without a kindTable entry fails the test.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "records.go", nil, 0)
	if err != nil {
		t.Fatalf("parse records.go: %v", err)
	}
	info := &types.Info{
		Defs: make(map[*ast.Ident]types.Object),
	}
	conf := types.Config{
		Importer: importer.Default(),
		Error:    func(error) {},
	}
	_, _ = conf.Check("block_gc", fset, []*ast.File{file}, info)

	// Verify every byte constant named kind* or format* is registered.
	var checked int
	for _, obj := range info.Defs {
		c, ok := obj.(*types.Const)
		if !ok {
			continue
		}
		name := c.Name()
		if !strings.HasPrefix(name, "kind") && !strings.HasPrefix(name, "format") {
			continue
		}
		basic, ok := c.Type().Underlying().(*types.Basic)
		if !ok || basic.Kind() != types.Uint8 {
			continue
		}
		v, ok := constant.Uint64Val(c.Val())
		if !ok || v > 255 {
			t.Fatalf("constant %s has non-byte value %v", name, c.Val())
		}
		st := kindTable[byte(v)]
		if st == kindStatusUnused {
			t.Errorf("constant %s (%q) has no row in kindTable", name, byte(v))
		}
		if strings.HasPrefix(name, "kind") && st != kindStatusLive {
			t.Errorf("live constant %s (%q) has state %d, want kindStatusLive", name, byte(v), st)
		}
		checked++
	}
	if checked < 25 {
		t.Fatalf("checked only %d kind constants in records.go, expected at least 25", checked)
	}

	// Confirm the derived slices are disjoint.
	for _, retired := range [][]byte{LegacyGraphKinds, Format9Kinds} {
		for _, b := range retired {
			if slices.Contains(LiveKinds, b) {
				t.Errorf("retired kind %q is also in LiveKinds", b)
			}
		}
	}
}
