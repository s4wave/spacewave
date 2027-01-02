package gocompiler

import (
	"path/filepath"
	"strings"
	"testing"

	goscript_compiler "github.com/s4wave/goscript/compiler"
	"golang.org/x/mod/modfile"
)

func TestRelocateGoModFilePreservesDotPrefixedDirRelativePrefix(t *testing.T) {
	t.Parallel()

	// Relocating a replace into a dot-prefixed directory like .bldr/mod must
	// still start with "./" so Go treats it as a filesystem path, not a module path.
	root := t.TempDir()
	srcGoMod := filepath.Join(root, "go.mod")
	nextGoMod := filepath.Join(root, "sub", "go.mod")
	raw := []byte("module example.com/app\n\ngo 1.26\n\nreplace example.com/dep => ./sub/.bldr/dep\n")
	modf, err := modfile.Parse(srcGoMod, raw, nil)
	if err != nil {
		t.Fatalf("modfile.Parse: %v", err)
	}
	if err := RelocateGoModFile(modf, nextGoMod); err != nil {
		t.Fatalf("RelocateGoModFile: %v", err)
	}
	if len(modf.Replace) != 1 {
		t.Fatalf("expected 1 replace, got %d", len(modf.Replace))
	}
	got := modf.Replace[0].New.Path
	if !strings.HasPrefix(got, "./") && !strings.HasPrefix(got, "../") {
		t.Fatalf("relocated replace path %q lost relative prefix", got)
	}
}

func TestMarshalGoScriptInitPlanProducesValidJSONForControlChars(t *testing.T) {
	t.Parallel()

	// Control characters such as \v must be JSON-escaped (\u000b), not Go-escaped (\v).
	plan := &goscript_compiler.PackageInitPlan{
		Groups: []goscript_compiler.PackageInitGroup{{
			ID:       "grp\v1",
			Depth:    1,
			Packages: []string{"example.com/pkg"},
		}},
	}
	raw := MarshalGoScriptInitPlan(plan)
	decoded, err := UnmarshalGoScriptInitPlan(raw)
	if err != nil {
		t.Fatalf("UnmarshalGoScriptInitPlan failed on marshaled plan %s: %v", string(raw), err)
	}
	if len(decoded.Groups) != 1 || decoded.Groups[0].ID != "grp\v1" {
		t.Fatalf("decoded group = %+v, want ID grp\\v1", decoded.Groups)
	}
}
