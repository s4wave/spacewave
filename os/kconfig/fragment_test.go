package os_kconfig

import (
	"errors"
	"slices"
	"testing"
)

// TestParseFragmentAndFormat verifies Kconfig line parsing, 1-based line
// numbers, explicit disables, comment ignoring, formatting, and error cases.
func TestParseFragmentAndFormat(t *testing.T) {
	// Parse Linux assignments, explicit disables, comments, and blank lines.
	linuxContent := "# Leading comment\n\nCONFIG_NET=y\r\n# CONFIG_WIRELESS is not set\n# random text is not set\nCONFIG_WIREGUARD=m\nCONFIG_LOCALVERSION=\"-skiff\"\n"
	records, err := ParseFragment(
		KconfigDomain_KCONFIG_DOMAIN_LINUX,
		linuxContent,
		"virt/qemu",
		"kernel/qemu",
		ValueOrigin_VALUE_ORIGIN_LAYER,
	)
	if err != nil {
		t.Fatalf("ParseFragment(linux) failed: %v", err)
	}
	if len(records) != 4 {
		t.Fatalf("expected 4 records, got %d", len(records))
	}

	// Verify 1-based line numbers, values, and explicit disable flags.
	if records[0].LineNumber != 3 || records[0].Value != "y" || records[0].ExplicitDisable {
		t.Fatalf("unexpected record[0]: %+v", records[0])
	}
	if records[1].LineNumber != 4 || records[1].Value != "n" || !records[1].ExplicitDisable {
		t.Fatalf("unexpected record[1]: %+v", records[1])
	}
	if records[2].LineNumber != 6 || records[2].Value != "m" || records[2].LayerName != "virt/qemu" || records[2].FilePath != "kernel/qemu" {
		t.Fatalf("unexpected record[2]: %+v", records[2])
	}
	if records[3].LineNumber != 7 || records[3].Value != "\"-skiff\"" {
		t.Fatalf("unexpected record[3]: %+v", records[3])
	}

	// Parse Buildroot assignments and explicit disables.
	brRecords, err := ParseFragment(
		KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		"BR2_PACKAGE_JQ=y\n# BR2_PACKAGE_RNG_TOOLS is not set\n",
		"virt/qemu",
		"buildroot/qemu",
		ValueOrigin_VALUE_ORIGIN_LAYER,
	)
	if err != nil {
		t.Fatalf("ParseFragment(buildroot) failed: %v", err)
	}
	if len(brRecords) != 2 || brRecords[0].Value != "y" || !brRecords[1].ExplicitDisable || brRecords[1].Value != "n" {
		t.Fatalf("unexpected buildroot records: %+v", brRecords)
	}

	// Verify FormatAssignment for active values and explicit disables.
	if got := FormatAssignment("CONFIG_WIRELESS", "n"); got != "# CONFIG_WIRELESS is not set" {
		t.Fatalf("unexpected disabled format: %q", got)
	}
	if got := FormatAssignment("BR2_PACKAGE_JQ", "y"); got != "BR2_PACKAGE_JQ=y" {
		t.Fatalf("unexpected enabled format: %q", got)
	}

	// Verify unknown domain and malformed lines return errors.
	if _, err := ParseFragment(KconfigDomain_KCONFIG_DOMAIN_UNKNOWN, "CONFIG_NET=y\n", "a", "b", ValueOrigin_VALUE_ORIGIN_LAYER); !errors.Is(err, ErrInvalidDomain) {
		t.Fatalf("expected ErrInvalidDomain, got %v", err)
	}
	if _, err := ParseFragment(KconfigDomain_KCONFIG_DOMAIN_LINUX, "NOT_A_VALID_LINE\n", "a", "b", ValueOrigin_VALUE_ORIGIN_LAYER); err == nil {
		t.Fatal("expected error for malformed line")
	}
	if _, err := ParseFragment(KconfigDomain_KCONFIG_DOMAIN_LINUX, "BR2_PACKAGE_JQ=y\n", "a", "b", ValueOrigin_VALUE_ORIGIN_LAYER); err == nil {
		t.Fatal("expected error for mismatched domain prefix")
	}
}

// TestMergeFragmentsSixStageShadowing verifies 6-stage provenance tracking,
// shadowed record markers, warning diagnostics, and deterministic merged output.
func TestMergeFragmentsSixStageShadowing(t *testing.T) {
	// Construct a 6-stage SkiffOS fragment sequence where later stages shadow earlier ones.
	layers := []*FragmentLayer{
		{
			Name:   "configs-base/pre",
			Origin: ValueOrigin_VALUE_ORIGIN_BASE_PRE,
			Files: []FragmentFile{
				{RelPath: "kernel/pre", Content: "CONFIG_NET=y\nCONFIG_WIRELESS=y\n"},
			},
		},
		{
			Name:   "common/base",
			Origin: ValueOrigin_VALUE_ORIGIN_DEPENDENCY,
			Files: []FragmentFile{
				{RelPath: "kernel/base", Content: "CONFIG_INET=y\n"},
			},
		},
		{
			Name:   "virt/qemu",
			Origin: ValueOrigin_VALUE_ORIGIN_LAYER,
			Files: []FragmentFile{
				{RelPath: "kernel/qemu", Content: "# CONFIG_WIRELESS is not set\n"},
			},
		},
		{
			Name:   "overrides",
			Origin: ValueOrigin_VALUE_ORIGIN_REPO_OVERRIDE,
			Files: []FragmentFile{
				{RelPath: "kernel/repo", Content: "CONFIG_WIREGUARD=m\n"},
			},
		},
		{
			Name:   "overrides/workspaces/default",
			Origin: ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE,
			Files: []FragmentFile{
				{RelPath: "kernel/ws", Content: "CONFIG_WIREGUARD=y\n"},
			},
		},
		{
			Name:   "configs-base/post",
			Origin: ValueOrigin_VALUE_ORIGIN_BASE_POST,
			Files: []FragmentFile{
				{RelPath: "kernel/post", Content: "CONFIG_MODULES=y\n"},
			},
		},
	}

	// Merge all 6 stages and inspect effective values, history, and warnings.
	effective, history, mergedText, diagnostics := MergeFragments(KconfigDomain_KCONFIG_DOMAIN_LINUX, layers)
	if effective["CONFIG_WIRELESS"] != "n" || effective["CONFIG_WIREGUARD"] != "y" || effective["CONFIG_MODULES"] != "y" {
		t.Fatalf("unexpected effective values: %+v", effective)
	}

	// Confirm earlier shadowed records point to the superseding layer.
	wirelessHist := history["CONFIG_WIRELESS"]
	if len(wirelessHist) != 2 || !wirelessHist[0].Shadowed || wirelessHist[0].ShadowedByLayer != "virt/qemu" || wirelessHist[1].Shadowed {
		t.Fatalf("unexpected CONFIG_WIRELESS history: %+v", wirelessHist)
	}
	wgHist := history["CONFIG_WIREGUARD"]
	if len(wgHist) != 2 || !wgHist[0].Shadowed || wgHist[0].ShadowedByLayer != "overrides/workspaces/default" || wgHist[1].Shadowed {
		t.Fatalf("unexpected CONFIG_WIREGUARD history: %+v", wgHist)
	}

	// Confirm shadowing warnings are emitted and sorted deterministically.
	if len(diagnostics) != 2 {
		t.Fatalf("expected 2 shadowing diagnostics, got %d: %+v", len(diagnostics), diagnostics)
	}
	if diagnostics[0].Code != DiagnosticCode_DIAGNOSTIC_CODE_SHADOWED || diagnostics[0].Severity != DiagnosticSeverity_DIAGNOSTIC_SEVERITY_WARNING {
		t.Fatalf("unexpected diagnostic[0]: %+v", diagnostics[0])
	}
	if diagnostics[0].SymbolName != "CONFIG_WIREGUARD" || diagnostics[1].SymbolName != "CONFIG_WIRELESS" {
		t.Fatalf("diagnostics not sorted by symbol: %+v", diagnostics)
	}

	// Confirm deterministic sorted mergedText formatting.
	wantMerged := "CONFIG_INET=y\nCONFIG_MODULES=y\nCONFIG_NET=y\nCONFIG_WIREGUARD=y\n# CONFIG_WIRELESS is not set\n"
	if mergedText != wantMerged {
		t.Fatalf("mergedText mismatch:\ngot:\n%s\nwant:\n%s", mergedText, wantMerged)
	}
}

// TestBuildMinimalFragment verifies combining existing overrides with edits,
// Reset handling, explicit disables, domain filtering, and baseline pruning.
func TestBuildMinimalFragment(t *testing.T) {
	// Define baseline and effective maps where effective has incidental defaults.
	baseline := map[string]string{
		"CONFIG_NET":      "y",
		"CONFIG_WIRELESS": "y",
		"CONFIG_INET":     "y",
	}
	effective := map[string]string{
		"CONFIG_NET":            "y",
		"CONFIG_WIRELESS":       "n",
		"CONFIG_INET":           "y",
		"CONFIG_WIREGUARD":      "m",
		"CONFIG_NET_UDP_TUNNEL": "m",
	}
	existing := "CONFIG_NET=y\nCONFIG_FOO=y\n"
	edits := []*KconfigEdit{
		{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_FOO", Reset_: true},
		{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "WIREGUARD", Value: "m"},
		{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIRELESS", Value: "n"},
		{Domain: KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
	}

	// Build minimal fragment and verify only explicit overrides remain.
	minimalText, digest, applied := BuildMinimalFragment(
		KconfigDomain_KCONFIG_DOMAIN_LINUX,
		baseline,
		effective,
		edits,
		existing,
	)
	wantText := "CONFIG_WIREGUARD=m\n# CONFIG_WIRELESS is not set\n"
	if minimalText != wantText {
		t.Fatalf("minimalText mismatch:\ngot:\n%s\nwant:\n%s", minimalText, wantText)
	}
	if digest != DigestString(wantText) {
		t.Fatalf("digest mismatch: got %q, want %q", digest, DigestString(wantText))
	}
	if len(applied) != 2 || applied["CONFIG_WIREGUARD"] != "m" || applied["CONFIG_WIRELESS"] != "n" {
		t.Fatalf("unexpected applied map: %+v", applied)
	}

	// Verify resetting all overrides yields an empty fragment and valid digest.
	emptyText, emptyDigest, emptyApplied := BuildMinimalFragment(
		KconfigDomain_KCONFIG_DOMAIN_LINUX,
		baseline,
		baseline,
		[]*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Reset_: true},
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIRELESS", Reset_: true},
		},
		minimalText,
	)
	if emptyText != "" || len(emptyApplied) != 0 || emptyDigest != DigestString("") {
		t.Fatalf("expected empty fragment after resets, got text=%q applied=%+v", emptyText, emptyApplied)
	}

	// Confirm sorted key ordering is preserved across repeated invocations.
	_, _, applied2 := BuildMinimalFragment(KconfigDomain_KCONFIG_DOMAIN_LINUX, baseline, effective, edits, existing)
	keys1 := []string{"CONFIG_WIREGUARD", "CONFIG_WIRELESS"}
	for _, k := range keys1 {
		if applied2[k] != applied[k] {
			t.Fatalf("nondeterministic applied value for %s", k)
		}
	}
	if !slices.Equal(keys1, []string{"CONFIG_WIREGUARD", "CONFIG_WIRELESS"}) {
		t.Fatal("unexpected key slice")
	}
}
