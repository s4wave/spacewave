//go:build !js

package bldr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

func TestAbsolutizeRelativeReplaces(t *testing.T) {
	// Prepare a temporary module with relative and versioned replacements.
	repoRoot := t.TempDir()
	goMod := []byte(`module github.com/s4wave/spacewave

go 1.25.0

replace github.com/aperturerobotics/controllerbus => ../controllerbus

replace github.com/aperturerobotics/logrus => github.com/aperturerobotics/logrus v1.9.5-0.20260430110313-9c892333814d
`)

	// Parse the replacement fixture into the module representation.
	modFile, err := modfile.Parse("go.mod", goMod, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Resolve local replacement paths against the temporary repository root.
	if err := absolutizeRelativeReplaces(modFile, repoRoot); err != nil {
		t.Fatal(err)
	}

	// Collect replacement paths by the original module identity.
	var gotLocal string
	var gotLogrus string
	for _, replace := range modFile.Replace {
		switch replace.Old.Path {
		case "github.com/aperturerobotics/controllerbus":
			gotLocal = replace.New.Path
		case "github.com/aperturerobotics/logrus":
			gotLogrus = replace.New.Path
		}
	}

	// Verify local paths become absolute while versioned paths stay module paths.
	wantLocal := filepath.Clean(filepath.Join(repoRoot, "../controllerbus"))
	if gotLocal != wantLocal {
		t.Fatalf("local replace path = %q, want %q", gotLocal, wantLocal)
	}
	if gotLogrus != "github.com/aperturerobotics/logrus" {
		t.Fatalf("module replace path = %q, want module path", gotLogrus)
	}

	// Format the rewritten module and verify its absolute local replacement.
	formatted, err := modFile.Format()
	if err != nil {
		t.Fatal(err)
	}
	if got := string(formatted); !strings.Contains(got, "github.com/aperturerobotics/controllerbus => "+wantLocal) {
		t.Fatalf("formatted go.mod does not contain absolute local replace:\n%s", got)
	}
}

func TestDistSyncHashCoversGoSourcesOnly(t *testing.T) {
	// Prepare a dist tree with one Go source and one TypeScript source.
	distRoot := t.TempDir()
	goPath := filepath.Join(distRoot, "plugin", "plugin.go")
	tsPath := filepath.Join(distRoot, "web", "index.ts")
	for filePath, data := range map[string]string{
		goPath: "package plugin\n",
		tsPath: "export const a = 1\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filePath, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hash := func() string {
		t.Helper()
		got, err := distSyncHash(distRoot, []byte("module dist\n"), []byte("sum\n"), "")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := hash()

	// A TypeScript edit cannot change what tidy and vendor produce.
	if err := os.WriteFile(tsPath, []byte("export const a = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := hash(); got != base {
		t.Fatal("typescript edit changed the dist sync hash")
	}

	// A Go edit can change the imports tidy resolves.
	if err := os.WriteFile(goPath, []byte("package plugin\n\nimport _ \"embed\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := hash(); got == base {
		t.Fatal("go edit kept the dist sync hash")
	}
}
