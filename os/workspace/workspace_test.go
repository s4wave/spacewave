package os_workspace

import "testing"

// TestSkiffOSWorkspaceValidate verifies required fields and default opt-in
// rehearsal/approval settings on SkiffOSWorkspace.
func TestSkiffOSWorkspaceValidate(t *testing.T) {
	// Valid workspace with composable layers and default opt-in settings.
	ws := &SkiffOSWorkspace{
		Name:  "Garage Pi",
		Board: "pi/4",
		Layers: []*SkiffOSLayer{
			{Name: "pi/4", SourceObjectKey: "os/skiffos"},
			{Name: "spacewave/os", SourceObjectKey: "os/spacewave"},
		},
		PackageTrees:     []string{"pkg/tailscale"},
		ReleaseObjectKey: "os/releases/garage-pi",
	}
	if err := ws.Validate(); err != nil {
		t.Fatalf("expected valid workspace, got %v", err)
	}
	if ws.GetRehearse() || ws.GetRequireApproval() || ws.GetSealedAppliance() {
		t.Fatal("expected rehearse, require_approval, and sealed_appliance to default false")
	}

	// Missing board is rejected.
	if err := (&SkiffOSWorkspace{Name: "Bad"}).Validate(); err == nil {
		t.Fatal("expected error when board is empty")
	}
}
