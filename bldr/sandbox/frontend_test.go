package bldr_sandbox

import (
	"slices"
	"testing"
)

// TestFrontendSocketArgsDefaults verifies canonical defaults and flag order.
func TestFrontendSocketArgsDefaults(t *testing.T) {
	got := FrontendSocketArgs("", "", "", "", "/b/fe/rpc/test/")
	want := []string{
		"frontend-socket",
		"--workspace", DefaultWorkspaceDir,
		"--sdk", DefaultSDKDir,
		"--socket", DefaultFrontendSocketPath,
		"--config", "bldr.yaml",
		"--route-prefix", "/b/fe/rpc/test/",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("FrontendSocketArgs() = %v, want %v", got, want)
	}
}

// TestValidateSourceChange verifies safe workspace paths and rejects escapes
// and reserved local state directories.
func TestValidateSourceChange(t *testing.T) {
	// Accept canonical relative source edits across add, change, and unlink.
	for _, tc := range []*SandboxSourceChange{
		{Path: "Viewer.ts", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_ADD},
		{Path: "src/viewer.css", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE},
		{Path: "src/old.ts", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNLINK},
	} {
		got, err := ValidateSourceChange(tc)
		if err != nil {
			t.Fatalf("ValidateSourceChange(%q) unexpected error: %v", tc.GetPath(), err)
		}
		if got != tc.GetPath() {
			t.Fatalf("ValidateSourceChange(%q) = %q, want %q", tc.GetPath(), got, tc.GetPath())
		}
	}

	// Reject nil, unknown kind, traversal, absolute paths, and reserved trees.
	for _, bad := range []*SandboxSourceChange{
		nil,
		{Path: "Viewer.ts", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNKNOWN},
		{Path: "../escape.ts", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE},
		{Path: "/etc/passwd", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE},
		{Path: ".bldr/state.db", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE},
		{Path: "node_modules/pkg/index.js", Kind: SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_ADD},
	} {
		if _, err := ValidateSourceChange(bad); err == nil {
			t.Fatalf("ValidateSourceChange(%+v) succeeded, want error", bad)
		}
	}
}
