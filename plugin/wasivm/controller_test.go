package wasivm_plugin

import (
	"testing"

	s4wave_viewer_registry "github.com/s4wave/spacewave/sdk/viewer/registry"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
)

// TestViewerRegistrationsOpenWizardType checks that the plugin registers a web
// viewer for the WasiVM type its wizard creates, so a created VM opens.
func TestViewerRegistrationsOpenWizardType(t *testing.T) {
	// Collect the web viewer types the plugin registers.
	types := make(map[string]bool)
	for _, viewer := range viewerRegistrations(nil) {
		if viewer.GetSurface() == s4wave_viewer_registry.ViewerSurface_VIEWER_SURFACE_WEB {
			types[viewer.GetTypeId()] = true
		}
	}

	// Require a viewer for the WasiVM type and for its wizard.
	for _, typeID := range []string{s4wave_vm.WasiVmTypeID, wizardTypeID} {
		if !types[typeID] {
			t.Fatalf("no web viewer registered for %s", typeID)
		}
	}
}
