//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aperturerobotics/cli"
)

func TestResolveStatePathFromContextUsesGlobalFlag(t *testing.T) {
	clearStatePathEnv(t)

	statePath := filepath.Join(t.TempDir(), "global")
	got := runStatePathResolveCommand(t, []string{"--state-path", statePath, "check"})
	if got != statePath {
		t.Fatalf("got %s, want %s", got, statePath)
	}
}

// TestResolveStatePathFromContextWithClientFlags asserts that subcommands
// registering --state-path through clientFlags still receive the global
// --state-path value when only the global flag is set. The test prevents
// commands from calling resolveStatePath(statePath) directly and silently
// using the local flag's default (defaultStatePath), ignoring the global flag
// passed before the subcommand name.
func TestResolveStatePathFromContextWithClientFlags(t *testing.T) {
	// Clear the state-path environment.
	clearStatePathEnv(t)

	// Build a global state path under the temp directory.
	statePath := filepath.Join(t.TempDir(), "global")

	// Declare the captured state-path values.
	var commandStatePath string
	var commandSessionIdx uint
	var rootStatePath string
	var got string

	// Build the app with a global flag and a check command.
	app := cli.NewApp()
	app.Name = "spacewave"
	app.HideVersion = true
	app.Flags = []cli.Flag{statePathFlag(&rootStatePath)}
	app.Commands = []*cli.Command{{
		Name:  "check",
		Flags: clientFlags(&commandStatePath, &commandSessionIdx),
		Action: func(c *cli.Context) error {
			resolved, err := resolveStatePathFromContext(c, commandStatePath)
			if err != nil {
				return err
			}
			got = resolved
			return nil
		},
	}}

	// Run check with the global state-path flag.
	if err := app.RunContext(context.Background(), []string{"spacewave", "--state-path", statePath, "check"}); err != nil {
		t.Fatal(err)
	}

	// Require the resolved path to match the global flag.
	if got != statePath {
		t.Fatalf("got %s, want %s", got, statePath)
	}
}

func TestResolveStatePathFromContextUsesCommandRelativeFlag(t *testing.T) {
	// Clear the state-path environment.
	clearStatePathEnv(t)

	// Change into a temporary working directory.
	cwd := t.TempDir()
	chdir(t, cwd)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// Require a relative command flag to resolve under that directory.
	got := runStatePathResolveCommand(t, []string{"check", "--state-path", "state"})
	want := filepath.Join(cwd, "state")
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestResolveStatePathFromContextUsesEnv(t *testing.T) {
	// Clear the state-path environment.
	clearStatePathEnv(t)

	// Set the state-path environment variable.
	statePath := filepath.Join(t.TempDir(), "env")
	if err := os.Setenv(statePathEnvVars[0], statePath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Unsetenv(statePathEnvVars[0])
	})

	// Require the environment path when no flag is set.
	got := runStatePathResolveCommand(t, []string{"check"})
	if got != statePath {
		t.Fatalf("got %s, want %s", got, statePath)
	}
}

func TestResolveStatePathFromContextUsesDefault(t *testing.T) {
	// Clear the state-path environment.
	clearStatePathEnv(t)

	// Change into a temporary working directory.
	cwd := t.TempDir()
	chdir(t, cwd)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// Require the default state path under that directory.
	got := runStatePathResolveCommand(t, []string{"check"})
	want := defaultStatePath
	if !filepath.IsAbs(want) {
		want = filepath.Join(cwd, want)
	}
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestResolveStatePathPrefersExistingCwdSocket(t *testing.T) {
	// Clear the state-path environment.
	clearStatePathEnv(t)

	// Create a state directory with a socket in the working directory.
	cwd := t.TempDir()
	chdir(t, cwd)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(cwd, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, socketName), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Require that existing socket directory.
	got, err := resolveStatePath("state")
	if err != nil {
		t.Fatal(err)
	}
	if got != stateDir {
		t.Fatalf("got %s, want %s", got, stateDir)
	}
}

func TestResolveStatePathFallsBackToGitRootSocket(t *testing.T) {
	// Clear the state-path environment.
	clearStatePathEnv(t)

	// Initialize a git root and resolve its path.
	root := t.TempDir()
	cmd := exec.Command("git", "init", root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	// Create a socket under the git root and change into a subdirectory.
	subdir := filepath.Join(root, "sub", "dir")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, socketName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	chdir(t, subdir)

	// Require the git-root socket directory.
	got, err := resolveStatePath("state")
	if err != nil {
		t.Fatal(err)
	}
	if got != stateDir {
		t.Fatalf("got %s, want %s", got, stateDir)
	}
}

func runStatePathResolveCommand(t *testing.T, args []string) string {
	// Mark the helper.
	t.Helper()

	// Declare the captured state-path values.
	var commandStatePath string
	var rootStatePath string
	var got string

	// Build the app with a root flag and a check command.
	app := cli.NewApp()
	app.Name = "spacewave"
	app.HideVersion = true
	app.Flags = []cli.Flag{statePathFlag(&rootStatePath)}
	app.Commands = []*cli.Command{{
		Name: "check",
		Flags: []cli.Flag{
			statePathFlag(&commandStatePath),
		},
		Action: func(c *cli.Context) error {
			resolved, err := resolveStatePathFromContext(c, commandStatePath)
			if err != nil {
				return err
			}
			got = resolved
			return nil
		},
	}}

	// Run the check command with the given arguments.
	if err := app.RunContext(context.Background(), append([]string{"spacewave"}, args...)); err != nil {
		t.Fatal(err)
	}

	// Require a resolved state path.
	if got == "" {
		t.Fatal("state path was not resolved")
	}
	return got
}

func clearStatePathEnv(t *testing.T) {
	t.Helper()

	for _, name := range statePathEnvVars {
		value, ok := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if ok {
				_ = os.Setenv(name, value)
				return
			}
			_ = os.Unsetenv(name)
		})
	}
}

func chdir(t *testing.T, path string) {
	// Mark the helper.
	t.Helper()

	// Change directory and restore the previous one.
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(old)
	})
}

// TestServeStatePathOpensBusInResolvedRoot checks that serve opens its bus in
// the root it resolved, here a project-local root found by its socket, so the
// state lease, the frees intent and the Volumes share one root.
func TestServeStatePathOpensBusInResolvedRoot(t *testing.T) {
	// Clear the state-path environment and work in a project with a live
	// project-local socket.
	clearStatePathEnv(t)
	chdir(t, t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(cwd, projectLocalStateDirName)
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, socketName), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Resolve as serve does, with the bus reading the root flag.
	var busRoot, got string
	app := cli.NewApp()
	app.Name = "spacewave"
	app.HideVersion = true
	app.Flags = []cli.Flag{statePathFlag(&busRoot)}
	app.Commands = []*cli.Command{{
		Name: "serve",
		Action: func(c *cli.Context) error {
			var err error
			got, err = resolveServeStatePath(c)
			return err
		},
	}}
	if err := app.RunContext(context.Background(), []string{"spacewave", "serve"}); err != nil {
		t.Fatal(err)
	}
	if got != local || busRoot != local {
		t.Fatalf("serve resolved %s and the bus opens %s, want both %s", got, busRoot, local)
	}
}
