//go:build !js

package protocmanifest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/common/protogen"
	protogen_cache "github.com/aperturerobotics/common/protogen/cache"
	"github.com/pkg/errors"
)

// demoProto is a schema whose comment does not affect generated output.
const demoProto = "syntax = \"proto3\";\n\npackage demo;\n\nmessage Demo {}\n"

// TestProtobufManifestHash rejects a checkout whose recorded manifest hash
// does not match the tracked .proto files.
func TestProtobufManifestHash(t *testing.T) {
	root := moduleRoot(t)
	if err := Check(root); err != nil {
		t.Fatal(err)
	}
}

// TestCheckRejectsStaleHash proves a schema comment that leaves generated
// output unchanged still fails the check, and that a matching hash passes.
func TestCheckRejectsStaleHash(t *testing.T) {
	// Build a module whose manifest hash is the generator's own hash.
	root := tempProtoModule(t)
	if err := writeManifest(root); err != nil {
		t.Fatal(err)
	}
	if err := Check(root); err != nil {
		t.Fatal(err)
	}

	// A comment edit without bun run gen must name that command.
	commented := demoProto + "// stale comment\n"
	if err := os.WriteFile(filepath.Join(root, "demo.proto"), []byte(commented), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Check(root)
	if err == nil {
		t.Fatal("stale hash was accepted")
	}
	if !strings.Contains(err.Error(), regenCommand) {
		t.Fatalf("error %q does not name %s", err, regenCommand)
	}
}

// moduleRoot returns the module directory that contains this test.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

// tempProtoModule returns a git module with one tracked proto file.
func tempProtoModule(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/protocmanifest\n\ngo 1.27.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "demo.proto"), []byte(demoProto), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, root, "init")
	git(t, root, "add", "demo.proto")
	return root
}

// writeManifest records the generator hash of demo.proto.
func writeManifest(root string) error {
	// Hash the schema with the same function the generator uses.
	runKey, modulePath, err := defaultRunKey(root)
	if err != nil {
		return err
	}
	run := protogen_cache.NewRunCache()
	pkg := protogen_cache.GetPackageKey(modulePath, "demo.proto")
	if err := run.UpdatePackage(pkg, []string{"demo.proto"}, []string{"demo.pb.go"}, root); err != nil {
		return errors.Wrap(err, "hash demo.proto")
	}

	// Save the inventory under the default generate run.
	cache := protogen_cache.NewCache()
	cache.Runs[runKey] = run
	return cache.Save(filepath.Join(root, protogen.DefaultCacheFile))
}

// git runs git in dir without this process's repository variables.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// gitEnv returns the process environment without repository overrides.
func gitEnv() []string {
	env := os.Environ()
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, "GIT_DIR=") || strings.HasPrefix(entry, "GIT_WORK_TREE=") || strings.HasPrefix(entry, "GIT_INDEX_FILE=") {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}
