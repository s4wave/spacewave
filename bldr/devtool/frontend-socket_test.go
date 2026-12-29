//go:build !js

package devtool

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	vite "github.com/s4wave/spacewave/bldr/web/bundler/vite"
)

// recordingFrontendNotifier records Change notifications delivered by
// frontendWorkspaceSync in tests.
type recordingFrontendNotifier struct {
	// changes holds every batch received from ApplySourceChanges.
	changes []*vite.DevelopmentChange
}

// Change appends the notified development changes for test assertions.
func (r *recordingFrontendNotifier) Change(_ context.Context, changes []*vite.DevelopmentChange) error {
	r.changes = append(r.changes, changes...)
	return nil
}

// TestFrontendSocketCommandRegistered verifies `bldr frontend-socket` is wired
// into the devtool subcommand set with the expected canonical defaults.
func TestFrontendSocketCommandRegistered(t *testing.T) {
	args := &DevtoolArgs{}
	var found bool
	for _, cmd := range args.BuildSubCommands() {
		if cmd.Name == "frontend-socket" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("frontend-socket subcommand is not registered on DevtoolArgs")
	}
}

// TestValidateFrontendSocketOptions verifies option defaults and traversal rejection.
func TestValidateFrontendSocketOptions(t *testing.T) {
	// Verify default normalization resolves workspace, socket, config, and route prefix.
	dir := t.TempDir()
	sock := filepath.Join(dir, "frontend.sock")
	got, err := validateFrontendSocketOptions(FrontendSocketOptions{
		WorkspaceDir: dir,
		SocketPath:   sock,
	})
	if err != nil {
		t.Fatalf("validateFrontendSocketOptions failed: %v", err)
	}
	if got.ConfigPath != "bldr.yaml" {
		t.Fatalf("ConfigPath = %q, want bldr.yaml", got.ConfigPath)
	}
	if got.RoutePrefix != "/b/fe/" {
		t.Fatalf("RoutePrefix = %q, want /b/fe/", got.RoutePrefix)
	}

	// Reject a config path that attempts to escape WorkspaceDir.
	if _, err := validateFrontendSocketOptions(FrontendSocketOptions{
		WorkspaceDir: dir,
		SocketPath:   sock,
		ConfigPath:   "../outside.yaml",
	}); err == nil {
		t.Fatal("expected error for escaping --config path")
	}
}

// TestFrontendWorkspaceSyncAppliesConfinedEdits verifies add, change, unlink,
// symlink replacement without escape, and path-traversal refusal.
func TestFrontendWorkspaceSyncAppliesConfinedEdits(t *testing.T) {
	// Create a workspace beside an outside host sentinel file.
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(root, "host-secret.txt")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Plant a symlink inside /workspace pointing outside to prove ApplySourceChanges
	// never follows symlinks when updating a file.
	if err := os.Symlink(sentinel, filepath.Join(ws, "sneaky.css")); err != nil {
		t.Fatal(err)
	}

	// Apply add, symlink-replacing change, and unlink edits through the sync server.
	notifier := &recordingFrontendNotifier{}
	srv := newFrontendWorkspaceSync(ws, notifier)
	if _, err := srv.ApplySourceChanges(t.Context(), &bldr_sandbox.ApplySourceChangesRequest{
		Changes: []*bldr_sandbox.SandboxSourceChange{
			{
				Path:    "src/viewer.css",
				Kind:    bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_ADD,
				Content: []byte("p { color: red; }"),
				Mode:    0o644,
			},
			{
				Path:    "sneaky.css",
				Kind:    bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE,
				Content: []byte("p { color: tan; }"),
				Mode:    0o644,
			},
		},
	}); err != nil {
		t.Fatalf("ApplySourceChanges failed: %v", err)
	}

	// Verify the outside sentinel was never overwritten and workspace files match.
	outsideBytes, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if string(outsideBytes) != "untouched" {
		t.Fatalf("outside sentinel modified via symlink: %q", string(outsideBytes))
	}
	cssBytes, err := os.ReadFile(filepath.Join(ws, "src", "viewer.css"))
	if err != nil || string(cssBytes) != "p { color: red; }" {
		t.Fatalf("src/viewer.css = %q, err=%v", string(cssBytes), err)
	}
	sneakyInfo, err := os.Lstat(filepath.Join(ws, "sneaky.css"))
	if err != nil || sneakyInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("sneaky.css remained a symlink or missing: info=%v err=%v", sneakyInfo, err)
	}

	// Unlink the created file and verify Vite change notifications arrived in order.
	if _, err := srv.ApplySourceChanges(t.Context(), &bldr_sandbox.ApplySourceChangesRequest{
		Changes: []*bldr_sandbox.SandboxSourceChange{
			{
				Path: "src/viewer.css",
				Kind: bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNLINK,
			},
		},
	}); err != nil {
		t.Fatalf("ApplySourceChanges unlink failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "src", "viewer.css")); !os.IsNotExist(err) {
		t.Fatalf("expected src/viewer.css removed, got err=%v", err)
	}
	gotPaths := make([]string, 0, len(notifier.changes))
	for _, ch := range notifier.changes {
		gotPaths = append(gotPaths, ch.GetPath())
	}
	wantPaths := []string{"src/viewer.css", "sneaky.css", "src/viewer.css"}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("notified paths = %v, want %v", gotPaths, wantPaths)
	}

	// Refuse escaping and reserved paths without mutating anything.
	for _, bad := range []string{"../host-secret.txt", ".bldr/state.db", "node_modules/x.js"} {
		if _, err := srv.ApplySourceChanges(t.Context(), &bldr_sandbox.ApplySourceChangesRequest{
			Changes: []*bldr_sandbox.SandboxSourceChange{
				{
					Path:    bad,
					Kind:    bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE,
					Content: []byte("bad"),
				},
			},
		}); err == nil {
			t.Fatalf("expected error for forbidden path %q", bad)
		}
	}
}
