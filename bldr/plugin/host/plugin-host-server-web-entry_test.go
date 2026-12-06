package plugin_host

import "testing"

// TestResolveWebManifestEntry checks both import routes a build manifest
// selects and the refusal of an entry the build lacks.
func TestResolveWebManifestEntry(t *testing.T) {
	const artifactID = "notes/manifest/root"
	manifest := []byte(`{
		"plugin/notes/Viewer.tsx": {"file": "assets/viewer-abc.mjs"},
		"plugin/notes/Live.tsx": {"frontendBinding": {"entrypoint": "plugin/notes/Live.tsx"}}
	}`)
	for entry, want := range map[string]string{
		"plugin/notes/Viewer.tsx": "/b/pa/notes/manifest/root/v/b/fe/assets/viewer-abc.mjs",
		"plugin/notes/Live.tsx":   "/b/fe/entrypoint/plugin/notes/Live.tsx",
	} {
		got, err := resolveWebManifestEntry(manifest, entry, artifactID)
		if err != nil || got != want {
			t.Fatalf("resolved %q to %q, want %q: %v", entry, got, want, err)
		}
	}
	if got, err := resolveWebManifestEntry(manifest, "plugin/notes/Missing.tsx", artifactID); err == nil {
		t.Fatalf("resolved a missing entry to %q", got)
	}
}
