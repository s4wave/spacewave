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

// TestSkiffOSWorkspaceDownloadsPinDigestAndConflicts verifies that offline
// downloads_source_key and downloads_revision fold into CanonicalDigest and
// surface in DetectConflicts.
func TestSkiffOSWorkspaceDownloadsPinDigestAndConflicts(t *testing.T) {
	// Baseline workspace without offline downloads pin keeps its digest stable.
	base := &SkiffOSWorkspace{
		Name:  "Offline QEMU",
		Board: "intel/x64",
	}
	withDL := base.CloneVT()
	withDL.DownloadsSourceKey = "os/skiffos/dl"
	withDL.DownloadsRevision = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if withDL.CanonicalDigest() == base.CanonicalDigest() {
		t.Fatal("expected downloads pin to change CanonicalDigest")
	}

	// Divergent edits to downloads_source_key and downloads_revision report conflicts.
	local := withDL.CloneVT()
	local.DownloadsRevision = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	remote := withDL.CloneVT()
	remote.DownloadsRevision = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	conflicts := DetectConflicts(withDL, local, remote)
	found := false
	for _, c := range conflicts {
		if c.GetTarget() == "downloads_revision" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected downloads_revision conflict, got %+v", conflicts)
	}
}
