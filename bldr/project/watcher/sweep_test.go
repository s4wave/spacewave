//go:build !js

package bldr_project_watcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus/inmem"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/sirupsen/logrus"
)

// TestLoadProjectControllerConfigSurfacesReadError verifies non-ENOENT errors
// reading bldr.yaml are returned even when bldr.star exists alongside it.
func TestLoadProjectControllerConfigSurfacesReadError(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "bldr.yaml")
	starPath := filepath.Join(dir, "bldr.star")

	// Make bldr.yaml a directory so os.ReadFile fails with EISDIR (non-ENOENT).
	if err := os.Mkdir(yamlPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(starPath, []byte("project(id='demo')\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rawCtrl, err := NewFactory(inmem.NewBus(nil)).Construct(t.Context(), &Config{
		ConfigPath: yamlPath,
	}, controller.ConstructOpts{
		Logger: logrus.NewEntry(logrus.New()),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctrl := rawCtrl.(*Controller)
	if _, err := ctrl.loadProjectControllerConfig(t.Context()); err == nil {
		t.Fatal("expected non-ENOENT read error for bldr.yaml directory, got nil")
	}
}
