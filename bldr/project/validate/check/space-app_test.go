//go:build !js

package bldr_project_validate_check

import (
	"strings"
	"testing"
	"testing/fstest"
)

// TestValidateSpaceApp checks two-file folder admission, project-file deferral,
// and actionable refusal reasons.
func TestValidateSpaceApp(t *testing.T) {
	// Admit a clean two-file folder with no project file or package.json.
	twoFile := fstest.MapFS{
		"app.ts":   {Data: []byte("export default {}\n")},
		"view.tsx": {Data: []byte("export default () => null\n")},
	}
	isApp, err := IsSpaceAppFolder(twoFile)
	if err != nil || !isApp {
		t.Fatalf("IsSpaceAppFolder(twoFile) = %v, %v; want true, nil", isApp, err)
	}
	conf, validation, err := ValidateSpaceApp(twoFile, "colors")
	if err != nil {
		t.Fatal(err)
	}
	if len(validation.GetRefusals()) != 0 {
		t.Fatalf("unexpected refusals: %v", validation.GetRefusals())
	}
	if len(conf.GetModules()) != 2 {
		t.Fatalf("derived modules = %d, want 2", len(conf.GetModules()))
	}

	// Defer to the existing build path when bldr.star or bldr.yaml is present.
	for _, projectFile := range []string{"bldr.star", "bldr.yaml"} {
		withProject := fstest.MapFS{
			"app.ts":    {Data: []byte("export default {}\n")},
			"view.tsx":  {Data: []byte("export default () => null\n")},
			projectFile: {Data: []byte("{}\n")},
		}
		isApp, err := IsSpaceAppFolder(withProject)
		if err != nil || isApp {
			t.Fatalf("IsSpaceAppFolder(%s) = %v, %v; want false, nil", projectFile, isApp, err)
		}
	}

	// Refuse a missing file, a root build config, a lifecycle script, and an unpinned dependency.
	cases := []struct {
		name  string
		files fstest.MapFS
		want  string
	}{
		{
			name:  "missing view",
			files: fstest.MapFS{"app.ts": {Data: []byte("export default {}\n")}},
			want:  "missing view.tsx",
		},
		{
			name:  "missing app",
			files: fstest.MapFS{"view.tsx": {Data: []byte("export default () => null\n")}},
			want:  "missing app.ts",
		},
		{
			name: "vite config at root",
			files: fstest.MapFS{
				"app.ts":         {Data: []byte("export default {}\n")},
				"view.tsx":       {Data: []byte("export default () => null\n")},
				"vite.config.ts": {Data: []byte("export default {}\n")},
			},
			want: "vite.config.ts",
		},
		{
			name: "lifecycle script",
			files: fstest.MapFS{
				"app.ts":       {Data: []byte("export default {}\n")},
				"view.tsx":     {Data: []byte("export default () => null\n")},
				"package.json": {Data: []byte(`{"scripts":{"postinstall":"echo bad"}}`)},
			},
			want: "postinstall",
		},
		{
			name: "unpinned dependency",
			files: fstest.MapFS{
				"app.ts":       {Data: []byte("export default {}\n")},
				"view.tsx":     {Data: []byte("export default () => null\n")},
				"package.json": {Data: []byte(`{"dependencies":{"left-pad":"^1.3.0"}}`)},
			},
			want: "bun.lock",
		},
	}
	for _, tc := range cases {
		_, v, err := ValidateSpaceApp(tc.files, "test-app")
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
		if len(v.GetRefusals()) == 0 {
			t.Fatalf("%s: expected refusal containing %q, got none", tc.name, tc.want)
		}
		joined := ""
		for _, r := range v.GetRefusals() {
			joined += r.GetReason() + "\n"
		}
		if !strings.Contains(joined, tc.want) {
			t.Fatalf("%s: refusals %q do not mention %q", tc.name, joined, tc.want)
		}
	}
}
