//go:build !js && !windows

package bldr_plugin_compiler_go

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	"github.com/s4wave/spacewave/bldr/util/gocompiler"
	"github.com/sirupsen/logrus"
)

// TestCompilePluginPgoProfile checks that a native release build passes the
// resolved profile to go build as one -pgo argument.
func TestCompilePluginPgoProfile(t *testing.T) {
	// Put a fake go command first on PATH that records its arguments.
	binDir := t.TempDir()
	argsPath := filepath.Join(binDir, "args.txt")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + argsPath + "\n"
	if err := os.WriteFile(filepath.Join(binDir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(gocompiler.GoWasmDiagnosticEnv, "")

	// Build for a non-darwin native platform so no code signing runs.
	platform, err := bldr_platform.ParsePlatform("desktop/linux/amd64")
	if err != nil {
		t.Fatal(err)
	}

	// Compile a release plugin with a profile.
	codegenDir := t.TempDir()
	le := logrus.NewEntry(logrus.New())
	mc, err := NewModuleCompiler(le, codegenDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "default.pgo")
	err = mc.CompilePlugin(
		context.Background(),
		le,
		filepath.Join(codegenDir, "plugin"),
		platform,
		bldr_manifest.BuildType_RELEASE,
		false,
		false,
		nil,
		profile,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Read back the arguments the fake go command received.
	data, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	var pgoArgs []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-pgo") {
			pgoArgs = append(pgoArgs, arg)
		}
	}
	if want := []string{"-pgo=" + profile}; !slices.Equal(pgoArgs, want) {
		t.Fatalf("pgo arguments = %v, want %v in %v", pgoArgs, want, args)
	}
}

// TestValidatePgoProfile checks which configured profile paths are accepted.
func TestValidatePgoProfile(t *testing.T) {
	for _, path := range []string{"", "default.pgo", "cmd/app/default.pgo"} {
		if err := ValidatePgoProfile(path); err != nil {
			t.Errorf("ValidatePgoProfile(%q) = %v, want nil", path, err)
		}
	}
	for _, path := range []string{"/abs/default.pgo", "../default.pgo", "cmd/../../x.pgo", `cmd\default.pgo`} {
		if err := ValidatePgoProfile(path); err == nil {
			t.Errorf("ValidatePgoProfile(%q) = nil, want error", path)
		}
	}
}

// TestResolvePgoProfile checks that a configured profile resolves under the
// source path and that a missing or directory profile fails the build.
func TestResolvePgoProfile(t *testing.T) {
	// Lay out a source tree with one profile.
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "cmd", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(src, "cmd", "app", "default.pgo")
	if err := os.WriteFile(want, []byte("profile"), 0o644); err != nil {
		t.Fatal(err)
	}

	// No configured profile is a plain build.
	if got, err := resolvePgoProfile(src, ""); err != nil || got != "" {
		t.Fatalf("empty profile = %q, %v", got, err)
	}

	// A configured profile resolves to its absolute path.
	got, err := resolvePgoProfile(src, "cmd/app/default.pgo")
	if err != nil || got != want {
		t.Fatalf("profile = %q, %v, want %q", got, err, want)
	}

	// Missing, directory and escaping profiles fail.
	for _, path := range []string{"cmd/app/missing.pgo", "cmd/app", "../default.pgo"} {
		if _, err := resolvePgoProfile(src, path); err == nil {
			t.Errorf("resolvePgoProfile(%q) = nil error", path)
		}
	}
}

// TestConfigMergePgoProfile checks an override replaces the profile only when
// it sets one.
func TestConfigMergePgoProfile(t *testing.T) {
	c := &Config{PgoProfile: "base.pgo"}
	c.Merge(&Config{})
	if got := c.GetPgoProfile(); got != "base.pgo" {
		t.Fatalf("profile after empty override = %q", got)
	}
	c.Merge(&Config{PgoProfile: "release.pgo"})
	if got := c.GetPgoProfile(); got != "release.pgo" {
		t.Fatalf("profile after override = %q", got)
	}
}
