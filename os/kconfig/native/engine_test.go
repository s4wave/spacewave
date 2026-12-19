package os_kconfig_native

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// TestParseInspectJSON verifies fastjson parsing of kconfig_inspect output
// into DomainCatalog menus, symbols, prerequisites, selected_by, and ranges.
func TestParseInspectJSON(t *testing.T) {
	// Parse a representative Linux kconfig_inspect JSON payload.
	payload := []byte(`{
		"menus": [
			{
				"id": "m0",
				"parent_id": "",
				"title": "Networking support",
				"symbol_name": "NET",
				"is_menu": true,
				"is_choice": false,
				"is_comment": false,
				"visible": true,
				"menu_path": ["Networking support"],
				"child_ids": ["m1"],
				"source_file": "net/Kconfig",
				"source_line": 12
			},
			{
				"id": "m1",
				"parent_id": "m0",
				"title": "WireGuard secure network tunnel",
				"symbol_name": "WIREGUARD",
				"is_menu": false,
				"is_choice": false,
				"is_comment": false,
				"visible": true,
				"menu_path": ["Networking support", "WireGuard secure network tunnel"],
				"child_ids": [],
				"source_file": "drivers/net/Kconfig",
				"source_line": 94
			}
		],
		"symbols": [
			{
				"name": "NET",
				"type": "bool",
				"prompt": "Networking support",
				"help": "Enable networking.",
				"menu_path": ["Networking support"],
				"choice_group_id": "",
				"source_file": "net/Kconfig",
				"source_line": 12,
				"value": "y",
				"visible": true,
				"changeable": true,
				"allowed": ["n", "y"],
				"depends_expr": "",
				"rev_dep_expr": "",
				"implied_expr": "",
				"selects": [],
				"implies": [],
				"dep_symbols": [],
				"range_min": 0,
				"range_max": 0,
				"has_range": false
			},
			{
				"name": "WIREGUARD",
				"type": "tristate",
				"prompt": "WireGuard secure network tunnel",
				"help": "WireGuard VPN.",
				"menu_path": ["Networking support", "WireGuard secure network tunnel"],
				"choice_group_id": "",
				"source_file": "drivers/net/Kconfig",
				"source_line": 94,
				"value": "m",
				"visible": true,
				"changeable": true,
				"allowed": ["n", "m", "y"],
				"depends_expr": "NET && INET",
				"rev_dep_expr": "",
				"implied_expr": "",
				"selects": ["CRYPTO_CURVE25519"],
				"implies": ["IPV6"],
				"dep_symbols": [
					{"name": "NET", "value": "y", "prompt": "Networking support"},
					{"name": "INET", "value": "n", "prompt": "TCP/IP networking"}
				],
				"range_min": 0,
				"range_max": 0,
				"has_range": false
			},
			{
				"name": "CRYPTO_CURVE25519",
				"type": "tristate",
				"prompt": "",
				"help": "",
				"menu_path": [],
				"choice_group_id": "",
				"source_file": "crypto/Kconfig",
				"source_line": 42,
				"value": "m",
				"visible": false,
				"changeable": false,
				"allowed": ["m", "y"],
				"depends_expr": "",
				"rev_dep_expr": "WIREGUARD",
				"implied_expr": "",
				"selects": [],
				"implies": [],
				"dep_symbols": [],
				"range_min": 0,
				"range_max": 0,
				"has_range": false
			},
			{
				"name": "NR_CPUS",
				"type": "int",
				"prompt": "Maximum number of CPUs",
				"help": "",
				"menu_path": [],
				"choice_group_id": "",
				"source_file": "arch/x86/Kconfig",
				"source_line": 100,
				"value": "64",
				"visible": true,
				"changeable": true,
				"allowed": [],
				"depends_expr": "",
				"rev_dep_expr": "",
				"implied_expr": "",
				"selects": [],
				"implies": [],
				"dep_symbols": [],
				"range_min": 2,
				"range_max": 512,
				"has_range": true
			}
		]
	}`)
	pin := &os_kconfig.SourcePin{
		SourceId: "linux",
		Revision: "6.12.1",
		Arch:     "x86_64",
	}
	snap, err := parseInspectJSON(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, pin, payload)
	if err != nil {
		t.Fatalf("parseInspectJSON failed: %v", err)
	}

	// Verify menu hierarchy canonicalization and digest generation.
	if len(snap.Catalog.GetMenus()) != 2 {
		t.Fatalf("expected 2 menus, got %d", len(snap.Catalog.GetMenus()))
	}
	if snap.Catalog.GetMenus()[1].GetSymbolName() != "CONFIG_WIREGUARD" {
		t.Fatalf("expected canonical CONFIG_WIREGUARD menu symbol, got %q", snap.Catalog.GetMenus()[1].GetSymbolName())
	}
	if snap.Catalog.GetCatalogDigest() == "" {
		t.Fatal("expected non-empty catalog digest")
	}

	// Verify WireGuard tristate allowed values, prerequisites, and selects.
	wg := snap.ByName["CONFIG_WIREGUARD"]
	if wg == nil {
		t.Fatal("missing CONFIG_WIREGUARD in parsed symbols")
	}
	if wg.Entry.GetType() != os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE {
		t.Fatalf("expected tristate type, got %v", wg.Entry.GetType())
	}
	if !slices.Equal(wg.Entry.GetAllowedValues(), []string{"n", "m", "y"}) {
		t.Fatalf("unexpected allowed values: %v", wg.Entry.GetAllowedValues())
	}
	if len(wg.Entry.GetPrerequisites()) != 2 {
		t.Fatalf("expected 2 prerequisites, got %d", len(wg.Entry.GetPrerequisites()))
	}
	if wg.Entry.GetPrerequisites()[0].GetSymbolName() != "CONFIG_INET" || wg.Entry.GetPrerequisites()[0].GetSatisfied() {
		t.Fatalf("expected unsatisfied CONFIG_INET prerequisite, got %+v", wg.Entry.GetPrerequisites()[0])
	}
	if wg.Entry.GetPrerequisites()[1].GetSymbolName() != "CONFIG_NET" || !wg.Entry.GetPrerequisites()[1].GetSatisfied() {
		t.Fatalf("expected satisfied CONFIG_NET prerequisite, got %+v", wg.Entry.GetPrerequisites()[1])
	}

	// Verify SelectedBy propagation and integer range parsing.
	curve := snap.ByName["CONFIG_CRYPTO_CURVE25519"]
	if curve == nil || !slices.Equal(curve.Entry.GetSelectedBy(), []string{"CONFIG_WIREGUARD"}) {
		t.Fatalf("expected SelectedBy [CONFIG_WIREGUARD], got %+v", curve)
	}
	if !curve.Entry.GetBlocked() || curve.Entry.GetBlockingExpr() != "WIREGUARD" {
		t.Fatalf("expected forced symbol to report blocking expr WIREGUARD, got blocked=%v expr=%q", curve.Entry.GetBlocked(), curve.Entry.GetBlockingExpr())
	}
	cpus := snap.ByName["CONFIG_NR_CPUS"]
	if cpus == nil || !cpus.Entry.GetHasRange() || cpus.Entry.GetRangeMin() != 2 || cpus.Entry.GetRangeMax() != 512 {
		t.Fatalf("expected NR_CPUS range [2, 512], got %+v", cpus)
	}
}

// TestParseDotConfigAndMinimalFragment verifies .config parsing and minimal
// override fragment formatting, including explicit disables and omission of
// incidental defaults and transitive selects.
func TestParseDotConfigAndMinimalFragment(t *testing.T) {
	// Parse baseline and edited .config payloads for Linux.
	baseCfg := `
# Comment header
CONFIG_NET=y
CONFIG_IPV6=y
# CONFIG_WIREGUARD is not set
CONFIG_LOCALVERSION="-skiff"
`
	editCfg := `
CONFIG_NET=y
# CONFIG_IPV6 is not set
CONFIG_WIREGUARD=m
CONFIG_CRYPTO_CURVE25519=m
CONFIG_LOCALVERSION="-skiff-custom"
`
	baseMap := parseDotConfig(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, baseCfg)
	editMap := parseDotConfig(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, editCfg)
	if baseMap["CONFIG_WIREGUARD"] != "n" || baseMap["CONFIG_LOCALVERSION"] != "-skiff" {
		t.Fatalf("unexpected parsed baseline map: %+v", baseMap)
	}

	// Build minimal fragment from explicit overrides, excluding unchanged and transitive symbols.
	explicit := map[string]string{
		"CONFIG_NET":          "y",
		"CONFIG_IPV6":         "n",
		"CONFIG_WIREGUARD":    "m",
		"CONFIG_LOCALVERSION": "-skiff-custom",
	}
	editedSnap := &inspectedSnapshot{
		ByName: map[string]*inspectedSymbol{
			"CONFIG_NET":          {Entry: &os_kconfig.SymbolEntry{Name: "CONFIG_NET", Type: os_kconfig.SymbolType_SYMBOL_TYPE_BOOL, EffectiveValue: "y"}},
			"CONFIG_IPV6":         {Entry: &os_kconfig.SymbolEntry{Name: "CONFIG_IPV6", Type: os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE, EffectiveValue: "n"}},
			"CONFIG_WIREGUARD":    {Entry: &os_kconfig.SymbolEntry{Name: "CONFIG_WIREGUARD", Type: os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE, EffectiveValue: "m"}},
			"CONFIG_LOCALVERSION": {Entry: &os_kconfig.SymbolEntry{Name: "CONFIG_LOCALVERSION", Type: os_kconfig.SymbolType_SYMBOL_TYPE_STRING, EffectiveValue: "-skiff-custom"}},
		},
	}
	minimal := buildMinimalFragment(explicit, baseMap, editMap, editedSnap)

	// Verify explicit disables are preserved while unchanged and transitive symbols are omitted.
	expected := "# CONFIG_IPV6 is not set\nCONFIG_LOCALVERSION=\"-skiff-custom\"\nCONFIG_WIREGUARD=m\n"
	if minimal != expected {
		t.Fatalf("minimal fragment mismatch:\ngot:\n%s\nwant:\n%s", minimal, expected)
	}
	if strings.Contains(minimal, "CONFIG_CRYPTO_CURVE25519") {
		t.Fatal("minimal fragment must not persist transitive select CONFIG_CRYPTO_CURVE25519")
	}
	if strings.Contains(minimal, "CONFIG_NET") {
		t.Fatal("minimal fragment must omit unchanged baseline symbol CONFIG_NET")
	}
}

// TestSubstitutePlaceholders verifies SKIFF_CONFIG_ROOT and REPLACEME_*
// placeholder substitution without touching any source files.
func TestSubstitutePlaceholders(t *testing.T) {
	// Substitute SkiffOS root, workspace, and generic REPLACEME tokens.
	input := `BR2_ROOTFS_OVERLAY="$SKIFF_CONFIG_ROOT/root_overlay ${SKIFF_CONFIG_ROOT}/extra"
BR2_TARGET_GENERIC_HOSTNAME="REPLACEME_HOSTNAME"
BR2_CUSTOM_KEY="REPLACEME_CUSTOM_VALUE"
`
	got := substitutePlaceholders(input, "/ro/skiff/configs/virt/qemu", "lab-node")
	if strings.Contains(got, "SKIFF_CONFIG_ROOT") || strings.Contains(got, "REPLACEME_") {
		t.Fatalf("unsubstituted placeholders remained:\n%s", got)
	}
	if !strings.Contains(got, `"/ro/skiff/configs/virt/qemu/root_overlay /ro/skiff/configs/virt/qemu/extra"`) {
		t.Fatalf("expected substituted SKIFF_CONFIG_ROOT paths, got:\n%s", got)
	}
	if !strings.Contains(got, `BR2_TARGET_GENERIC_HOSTNAME="lab-node"`) {
		t.Fatalf("expected substituted workspace hostname, got:\n%s", got)
	}
	if !strings.Contains(got, `BR2_CUSTOM_KEY="placeholder"`) {
		t.Fatalf("expected generic REPLACEME token to be replaced, got:\n%s", got)
	}
}

// TestReadOnlyGuard verifies that ScratchDir cannot overlap read-only sources
// and that post-run snapshot verification catches unexpected mutations.
func TestReadOnlyGuard(t *testing.T) {
	// Create separate temporary directories representing read-only source and scratch.
	base := t.TempDir()
	roDir := filepath.Join(base, "ro-source")
	scratchDir := filepath.Join(base, "scratch")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatalf("mkdir roDir: %v", err)
	}

	// Reject ScratchDir inside or enclosing roDir, and accept a disjoint sibling.
	if err := validateReadOnlyPaths(filepath.Join(roDir, "sub"), []string{roDir}); !errors.Is(err, os_kconfig.ErrReadOnlySourceModified) {
		t.Fatalf("expected ErrReadOnlySourceModified for nested scratch, got %v", err)
	}
	if err := validateReadOnlyPaths(base, []string{roDir}); !errors.Is(err, os_kconfig.ErrReadOnlySourceModified) {
		t.Fatalf("expected ErrReadOnlySourceModified for enclosing scratch, got %v", err)
	}
	if err := validateReadOnlyPaths(scratchDir, []string{roDir}); err != nil {
		t.Fatalf("expected disjoint scratch dir to pass, got %v", err)
	}

	// Verify snapshot verification detects a newly created file in roDir.
	snap, err := snapshotReadOnlyTree(roDir)
	if err != nil {
		t.Fatalf("snapshotReadOnlyTree failed: %v", err)
	}
	if err := verifyReadOnlySnapshots([]readOnlySnapshot{snap}); err != nil {
		t.Fatalf("unchanged snapshot should verify cleanly: %v", err)
	}
	if err := os.WriteFile(filepath.Join(roDir, "dirty.txt"), []byte("oops"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}
	if err := verifyReadOnlySnapshots([]readOnlySnapshot{snap}); !errors.Is(err, os_kconfig.ErrReadOnlySourceModified) {
		t.Fatalf("expected ErrReadOnlySourceModified after mutation, got %v", err)
	}

	// Verify NativeEngine rejects unsupported domains cleanly.
	eng := NewNativeEngine()
	_, err = eng.Evaluate(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_UNKNOWN,
		SourceRoot: roDir,
		ScratchDir: scratchDir,
	})
	if !errors.Is(err, os_kconfig.ErrInvalidDomain) {
		t.Fatalf("expected ErrInvalidDomain, got %v", err)
	}
}

// TestBuildResolutionDiffAndDiagnostics verifies round-trip digest checking,
// transitive select tracking, unknown symbol reporting, and blocked diagnostics.
func TestBuildResolutionDiffAndDiagnostics(t *testing.T) {
	// Prepare baseline and edited inspected snapshots with one transitive select and one blocked edit.
	baseSnap := &inspectedSnapshot{
		ByName: map[string]*inspectedSymbol{
			"CONFIG_WIREGUARD": {Entry: &os_kconfig.SymbolEntry{
				Name:           "CONFIG_WIREGUARD",
				Type:           os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE,
				EffectiveValue: "n",
				Visible:        true,
				Changeable:     true,
				AllowedValues:  []string{"n", "m", "y"},
			}},
			"CONFIG_CRYPTO_CURVE25519": {Entry: &os_kconfig.SymbolEntry{
				Name:           "CONFIG_CRYPTO_CURVE25519",
				Type:           os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE,
				EffectiveValue: "n",
				Visible:        false,
				Changeable:     false,
			}},
			"CONFIG_BLOCKED_FEAT": {Entry: &os_kconfig.SymbolEntry{
				Name:           "CONFIG_BLOCKED_FEAT",
				Type:           os_kconfig.SymbolType_SYMBOL_TYPE_BOOL,
				EffectiveValue: "n",
				Visible:        false,
				Changeable:     false,
				DependsExpr:    "MISSING_DEP",
			}},
		},
	}
	editSnap := &inspectedSnapshot{
		ByName: map[string]*inspectedSymbol{
			"CONFIG_WIREGUARD": {Entry: &os_kconfig.SymbolEntry{
				Name:           "CONFIG_WIREGUARD",
				Type:           os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE,
				EffectiveValue: "m",
				Visible:        true,
				Changeable:     true,
				AllowedValues:  []string{"n", "m", "y"},
				Selects:        []string{"CONFIG_CRYPTO_CURVE25519"},
			}},
			"CONFIG_CRYPTO_CURVE25519": {Entry: &os_kconfig.SymbolEntry{
				Name:           "CONFIG_CRYPTO_CURVE25519",
				Type:           os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE,
				EffectiveValue: "m",
				Visible:        false,
				Changeable:     false,
				SelectedBy:     []string{"CONFIG_WIREGUARD"},
			}},
			"CONFIG_BLOCKED_FEAT": {Entry: &os_kconfig.SymbolEntry{
				Name:           "CONFIG_BLOCKED_FEAT",
				Type:           os_kconfig.SymbolType_SYMBOL_TYPE_BOOL,
				EffectiveValue: "n",
				Visible:        false,
				Changeable:     false,
				DependsExpr:    "MISSING_DEP",
			}},
		},
	}

	// Build resolution with matching round-trip bytes and verify diagnostics.
	res := buildResolution(&resolutionInputs{
		Req: &os_kconfig.EvaluateRequest{
			Domain:             os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
			WorkspaceName:      "dev",
			DraftRevision:      7,
			FragmentTargetPath: "workspaces/dev/kernel/overrides",
		},
		BaselineConfig:  []byte("# CONFIG_WIREGUARD is not set\n"),
		EditedConfig:    []byte("CONFIG_WIREGUARD=m\nCONFIG_CRYPTO_CURVE25519=m\n"),
		RoundtripConfig: []byte("CONFIG_WIREGUARD=m\nCONFIG_CRYPTO_CURVE25519=m\n"),
		BaselineSnap:    baseSnap,
		EditedSnap:      editSnap,
		ExplicitOverrides: map[string]string{
			"CONFIG_WIREGUARD":    "m",
			"CONFIG_BLOCKED_FEAT": "y",
			"CONFIG_NO_SUCH_OPT":  "y",
		},
		MinimalFragment: "CONFIG_WIREGUARD=m\n",
	})

	// Verify round-trip digest proof, conflict flag, and expected diagnostic codes.
	if !res.GetRoundtripVerified() {
		t.Fatal("expected RoundtripVerified to be true when digests match")
	}
	if !res.GetHasConflicts() {
		t.Fatal("expected HasConflicts true due to blocked and unknown symbols")
	}
	var sawBlocked, sawUnknown, sawTransitive bool
	for _, d := range res.GetDiagnostics() {
		switch d.GetCode() {
		case os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_BLOCKED_BY_DEPENDENCY:
			sawBlocked = true
		case os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_SYMBOL:
			sawUnknown = true
		case os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_TRANSITIVE_CHANGE:
			sawTransitive = true
		}
	}
	if !sawBlocked || !sawUnknown || !sawTransitive {
		t.Fatalf("missing expected diagnostics: blocked=%v unknown=%v transitive=%v", sawBlocked, sawUnknown, sawTransitive)
	}
}

// TestForcedSelectLayerAssignment verifies that when a layer fragment disables
// a symbol (such as virt/qemu disabling CONFIG_WIRELESS) while native Kconfig
// forces it on via select (such as Linux 7.3 CONFIG_WLAN selecting WIRELESS),
// native values are preserved and the forcing rule is surfaced in provenance
// and diagnostics.
func TestForcedSelectLayerAssignment(t *testing.T) {
	// Simulate Linux 7.3 WLAN selecting WIRELESS despite virt/qemu disabling WIRELESS.
	prov := map[string][]*os_kconfig.AssignmentRecord{
		"CONFIG_WIRELESS": {
			{
				LayerName:       "virt/qemu",
				FilePath:        "configs/virt/qemu/kernel/qemu",
				LineNumber:      1,
				Origin:          os_kconfig.ValueOrigin_VALUE_ORIGIN_LAYER,
				Value:           "n",
				ExplicitDisable: true,
			},
		},
	}
	makeSnap := func() *inspectedSnapshot {
		return &inspectedSnapshot{
			ByName: map[string]*inspectedSymbol{
				"CONFIG_WIRELESS": {
					RevDepExpr: "WLAN",
					Entry: &os_kconfig.SymbolEntry{
						Name:           "CONFIG_WIRELESS",
						Type:           os_kconfig.SymbolType_SYMBOL_TYPE_BOOL,
						EffectiveValue: "y",
						Visible:        true,
						Changeable:     false,
						SelectedBy:     []string{"CONFIG_WLAN"},
					},
				},
			},
		}
	}

	// Build resolution and confirm native value, provenance, and warning diagnostic.
	res := buildResolution(&resolutionInputs{
		Req: &os_kconfig.EvaluateRequest{
			Domain:        os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
			WorkspaceName: "qemu-a1",
			DraftRevision: 1,
		},
		BaselineConfig:  []byte("CONFIG_WIRELESS=y\n"),
		EditedConfig:    []byte("CONFIG_WIRELESS=y\n"),
		RoundtripConfig: []byte("CONFIG_WIRELESS=y\n"),
		BaselineSnap:    makeSnap(),
		EditedSnap:      makeSnap(),
		Provenance:      prov,
	})
	wireless := findSymbolByName(res.GetChangedSymbols(), "CONFIG_WIRELESS")
	if wireless == nil {
		t.Fatal("expected CONFIG_WIRELESS in ChangedSymbols when forced over virt/qemu disable")
	}
	if wireless.GetEffectiveValue() != "y" || wireless.GetEffectiveOrigin() != os_kconfig.ValueOrigin_VALUE_ORIGIN_SELECTED {
		t.Fatalf("expected CONFIG_WIRELESS preserved at y with SELECTED origin, got val=%q origin=%v", wireless.GetEffectiveValue(), wireless.GetEffectiveOrigin())
	}
	if !wireless.GetShadowed() || !wireless.GetBlocked() || wireless.GetBlockingExpr() != "WLAN" {
		t.Fatalf("expected shadowed=true blocked=true expr=WLAN, got shadowed=%v blocked=%v expr=%q", wireless.GetShadowed(), wireless.GetBlocked(), wireless.GetBlockingExpr())
	}
	if !wireless.GetAssignments()[0].GetShadowed() || !strings.Contains(wireless.GetAssignments()[0].GetShadowedByLayer(), "CONFIG_WLAN") {
		t.Fatalf("expected virt/qemu assignment marked shadowed by CONFIG_WLAN, got %+v", wireless.GetAssignments()[0])
	}
	if res.GetHasConflicts() {
		t.Fatal("forced-select warning should not set HasConflicts=true")
	}
	var sawForcedWarning bool
	for _, d := range res.GetDiagnostics() {
		if d.GetCode() == os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_DROPPED_OPTION &&
			d.GetSeverity() == os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_WARNING &&
			d.GetSymbolName() == "CONFIG_WIRELESS" &&
			d.GetBlockingExpr() == "WLAN" &&
			strings.Contains(d.GetMessage(), "virt/qemu") {
			sawForcedWarning = true
		}
	}
	if !sawForcedWarning {
		t.Fatalf("expected forced-select warning diagnostic explaining WLAN forcing rule, got %+v", res.GetDiagnostics())
	}
}

// TestFindLinuxTarballExactVersionOnly verifies that Linux tarball resolution
// requires a non-empty pinned version and matches only exact filenames with no
// substring or sorted fallback.
func TestFindLinuxTarballExactVersionOnly(t *testing.T) {
	// Populate a dl/linux directory with only linux-7.3.9.tar.xz.
	dlDir := t.TempDir()
	arch739 := filepath.Join(dlDir, "linux-7.3.9.tar.xz")
	if err := os.WriteFile(arch739, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Exact match succeeds; substring "7.3", empty pin, and absent version all fail.
	got, err := findLinuxTarball(&os_kconfig.EvaluateRequest{LinuxTarballDir: dlDir}, "7.3.9")
	if err != nil || got != arch739 {
		t.Fatalf("expected exact match %q, got %q err=%v", arch739, got, err)
	}
	if gotSub, err := findLinuxTarball(&os_kconfig.EvaluateRequest{LinuxTarballDir: dlDir}, "7.3"); !errors.Is(err, os_kconfig.ErrMissingSource) {
		t.Fatalf("expected ErrMissingSource for substring 7.3 against linux-7.3.9.tar.xz, got %q err=%v", gotSub, err)
	}
	if gotEmpty, err := findLinuxTarball(&os_kconfig.EvaluateRequest{LinuxTarballDir: dlDir}, ""); !errors.Is(err, os_kconfig.ErrMissingSource) {
		t.Fatalf("expected ErrMissingSource for empty version pin, got %q err=%v", gotEmpty, err)
	}

	// Verify a directory containing only linux-7.3.tar.xz refuses "7.3.9" with no fallback.
	dlDir73 := t.TempDir()
	arch73 := filepath.Join(dlDir73, "linux-7.3.tar.xz")
	if err := os.WriteFile(arch73, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	if gotMiss, err := findLinuxTarball(&os_kconfig.EvaluateRequest{LinuxTarballDir: dlDir73}, "7.3.9"); !errors.Is(err, os_kconfig.ErrMissingSource) {
		t.Fatalf("expected ErrMissingSource when 7.3.9 is absent and only 7.3 exists, got %q err=%v", gotMiss, err)
	}
	if got73, err := findLinuxTarball(&os_kconfig.EvaluateRequest{LinuxTarballDir: dlDir73}, "7.3"); err != nil || got73 != arch73 {
		t.Fatalf("expected exact match %q, got %q err=%v", arch73, got73, err)
	}
}

// TestLocateLinuxSourceDirVersionValidation verifies that explicit LinuxSourceDir
// trees must match the pinned kernel version in Makefile and mismatched or
// unpinned requests are refused with ErrMissingSource.
func TestLocateLinuxSourceDirVersionValidation(t *testing.T) {
	// Helper to synthesize a minimal Linux source tree with a specific Makefile version.
	makeLinuxDir := func(name, versionLine string) string {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(filepath.Join(dir, "scripts", "kconfig"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Kconfig"), []byte("mainmenu \"Linux\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if versionLine != "" {
			if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(versionLine), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	dir739 := makeLinuxDir("linux-7.3.9", "VERSION = 7\nPATCHLEVEL = 3\nSUBLEVEL = 9\nEXTRAVERSION =\n")
	dir730 := makeLinuxDir("linux-7.3", "VERSION = 7\nPATCHLEVEL = 3\nSUBLEVEL = 0\nEXTRAVERSION =\n")
	dirNoMakefile := makeLinuxDir("linux-no-mk", "")

	// Exact version matches pass for 7.3.9 and 7.3 (SUBLEVEL=0).
	if got, err := locateOrExtractLinuxSource(t.Context(), &os_kconfig.EvaluateRequest{
		LinuxSourceDir: dir739,
		SourcePin:      &os_kconfig.SourcePin{Revision: "7.3.9"},
	}); err != nil || got != dir739 {
		t.Fatalf("expected dir739 accepted for 7.3.9, got %q err=%v", got, err)
	}
	if got, err := locateOrExtractLinuxSource(t.Context(), &os_kconfig.EvaluateRequest{
		LinuxSourceDir: dir730,
		SourcePin:      &os_kconfig.SourcePin{Revision: "7.3"},
	}); err != nil || got != dir730 {
		t.Fatalf("expected dir730 accepted for 7.3, got %q err=%v", got, err)
	}

	// Mismatched versions, missing Makefile, and empty pins are all refused.
	for _, tc := range []struct {
		name string
		dir  string
		pin  string
	}{
		{"7.3-dir-for-7.3.9", dir730, "7.3.9"},
		{"7.3.9-dir-for-7.3", dir739, "7.3"},
		{"no-makefile", dirNoMakefile, "7.3.9"},
		{"empty-pin", dir739, ""},
	} {
		if got, err := locateOrExtractLinuxSource(t.Context(), &os_kconfig.EvaluateRequest{
			LinuxSourceDir: tc.dir,
			SourcePin:      &os_kconfig.SourcePin{Revision: tc.pin},
		}); !errors.Is(err, os_kconfig.ErrMissingSource) {
			t.Fatalf("%s: expected ErrMissingSource, got %q err=%v", tc.name, got, err)
		}
	}
}

// TestDeriveLinuxVersionFromBuildrootConfig verifies deriving the concrete
// Linux kernel version from resolved Buildroot Kconfig values and symbols.
func TestDeriveLinuxVersionFromBuildrootConfig(t *testing.T) {
	// Extract directly from BR2_LINUX_KERNEL_VERSION and custom fallback.
	if got := DeriveLinuxVersionFromConfig(map[string]string{
		"BR2_LINUX_KERNEL_CUSTOM_VERSION":       "y",
		"BR2_LINUX_KERNEL_CUSTOM_VERSION_VALUE": "7.3.9",
		"BR2_LINUX_KERNEL_VERSION":              "7.3.9",
	}); got != "7.3.9" {
		t.Fatalf("expected 7.3.9, got %q", got)
	}
	if got := DeriveLinuxVersionFromConfig(map[string]string{
		"BR2_LINUX_KERNEL_VERSION":              "custom",
		"BR2_LINUX_KERNEL_CUSTOM_VERSION":       "y",
		"BR2_LINUX_KERNEL_CUSTOM_VERSION_VALUE": "7.3.9",
	}); got != "7.3.9" {
		t.Fatalf("expected custom fallback 7.3.9, got %q", got)
	}
	if got := DeriveLinuxVersionFromSymbols([]*os_kconfig.SymbolEntry{
		{Name: "BR2_LINUX_KERNEL_VERSION", EffectiveValue: "7.3.9"},
	}); got != "7.3.9" {
		t.Fatalf("expected symbol-derived 7.3.9, got %q", got)
	}
	if got := DeriveLinuxVersionFromConfig(map[string]string{}); got != "" {
		t.Fatalf("expected empty version for empty map, got %q", got)
	}
}

// TestHostArchAndGCCVersionParsing verifies Buildroot HOSTARCH normalization
// and HOST_GCC_VERSION clamping to HOSTCC_MAX_VERSION.
func TestHostArchAndGCCVersionParsing(t *testing.T) {
	// Verify compiler Target: tuple normalization matches buildroot/Makefile.
	for _, tc := range []struct {
		verbose string
		want    string
	}{
		{"Target: x86_64-linux-gnu\n", "x86_64"},
		{"Target: i686-pc-linux-gnu\n", "x86"},
		{"Target: armv7a-linux-gnueabihf\n", "arm"},
		{"Target: aarch64-linux-gnu\n", "aarch64"},
		{"Target: ppc64-linux-gnu\n", "powerpc64"},
	} {
		if got := parseHostArchFromCompilerVerbose(tc.verbose); got != tc.want {
			t.Fatalf("parseHostArchFromCompilerVerbose(%q) = %q, want %q", tc.verbose, got, tc.want)
		}
	}

	// Verify GCC version extraction and clamping to HOSTCC_MAX_VERSION=15.
	for _, tc := range []struct {
		out    string
		maxVer int
		want   string
	}{
		{"gcc (GCC) 16.2.1 20260401\n", 15, "15"},
		{"gcc (Ubuntu 14.2.0-4ubuntu2) 14.2.0\n", 15, "14"},
		{"gcc (GCC) 4.9.4\n", 15, "4 9"},
	} {
		if got := parseAndClampHostGCCVersion(tc.out, tc.maxVer); got != tc.want {
			t.Fatalf("parseAndClampHostGCCVersion(%q, %d) = %q, want %q", tc.out, tc.maxVer, got, tc.want)
		}
	}
}

// TestSubstitutePlaceholdersSkiffOSMetadata verifies that all SkiffOS
// build_configs.sh REPLACEME_* tokens resolve to concrete paths and git
// versions without emitting literal "placeholder" strings.
func TestSubstitutePlaceholdersSkiffOSMetadata(t *testing.T) {
	// Substitute every token from configs-base/post/buildroot/config and version.
	input := `BR2_TARGET_GENERIC_HOSTNAME="skiffos-REPLACEME_SKIFF_VERSION_COMMIT"
BR2_TARGET_GENERIC_ISSUE="Welcome to SkiffOS REPLACEME_SKIFF_VERSION!"
BR2_GLOBAL_PATCH_DIR="REPLACEME_BR_PATCHES"
BR2_PACKAGE_BUSYBOX_CONFIG_FRAGMENT_FILES="REPLACEME_BUSYBOX_FRAGMENTS"
BR2_TARGET_UBOOT_CONFIG_FRAGMENT_FILES="REPLACEME_UBOOT_FRAGMENTS"
BR2_TARGET_UBOOT_PATCH="REPLACEME_UBOOT_PATCHES"
BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="REPLACEME_KERNEL_FRAGMENTS"
BR2_LINUX_KERNEL_PATCH="REPLACEME_KERNEL_PATCHES"
BR2_ROOTFS_OVERLAY="REPLACEME_ROOTFS_OVERLAY"
BR2_ROOTFS_POST_IMAGE_SCRIPT="REPLACEME_FINAL_CONFIG_DIR/post_build.sh"
BR2_ROOTFS_POST_BUILD_SCRIPT="REPLACEME_FINAL_CONFIG_DIR/pre_build.sh"
BR2_ROOTFS_USERS_TABLES="REPLACEME_FINAL_CONFIG_DIR/users"
`
	meta := skiffSubstitutions{
		WorkspaceName:      "skiffos",
		FinalConfigDir:     "/tmp/scratch/final-config",
		BrPatches:          "/ro/skiff/configs-base/pre/buildroot_patches",
		KernelPatches:      "/ro/skiff/overrides/kernel_patches",
		UbootPatches:       "",
		RootfsOverlay:      "/ro/skiff/configs-base/pre/root_overlay /ro/skiff/overrides/root_overlay",
		SkiffVersion:       "2026.08-78-g88fedcca",
		SkiffVersionCommit: "88fedcca",
	}
	got := substitutePlaceholdersWithMeta(input, "/ro/skiff/configs-base/post", meta)
	if strings.Contains(got, "REPLACEME_") || strings.Contains(got, "placeholder") {
		t.Fatalf("unexpected placeholder or REPLACEME token remained:\n%s", got)
	}
	for _, want := range []string{
		`BR2_TARGET_GENERIC_HOSTNAME="skiffos-88fedcca"`,
		`BR2_TARGET_GENERIC_ISSUE="Welcome to SkiffOS 2026.08-78-g88fedcca!"`,
		`BR2_GLOBAL_PATCH_DIR="/ro/skiff/configs-base/pre/buildroot_patches"`,
		`BR2_TARGET_UBOOT_PATCH=""`,
		`BR2_LINUX_KERNEL_PATCH="/ro/skiff/overrides/kernel_patches"`,
		`BR2_ROOTFS_OVERLAY="/ro/skiff/configs-base/pre/root_overlay /ro/skiff/overrides/root_overlay"`,
		`BR2_ROOTFS_POST_IMAGE_SCRIPT="/tmp/scratch/final-config/post_build.sh"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %s in substituted config:\n%s", want, got)
		}
	}
}

// TestCompareBuildrootConfigsNormalized verifies the board-parity comparator
// allows only the explicitly named workspace path exceptions and rejects any
// package, toolchain, or literal placeholder drift.
func TestCompareBuildrootConfigsNormalized(t *testing.T) {
	// Identical semantic configs with differing named workspace paths pass with zero diffs.
	ref := `BR2_HOST_GCC_AT_LEAST_15=y
BR2_PACKAGE_HOST_GO=y
BR2_PACKAGE_EMBIGGEN_DISK=y
BR2_LINUX_KERNEL_VERSION="7.3.9"
BR2_DEFCONFIG="/board/workspaces/.config_skiffos/buildroot/config"
BR2_CCACHE_DIR="/board/workspaces/.ccache/skiffos"
BR2_ROOTFS_POST_IMAGE_SCRIPT="/board/workspaces/.config_skiffos/post_build.sh"
`
	good := `BR2_HOST_GCC_AT_LEAST_15=y
BR2_PACKAGE_HOST_GO=y
BR2_PACKAGE_EMBIGGEN_DISK=y
BR2_LINUX_KERNEL_VERSION="7.3.9"
BR2_DEFCONFIG="$(CONFIG_DIR)/defconfig"
BR2_CCACHE_DIR="/tmp/scratch/buildroot/ccache"
BR2_ROOTFS_POST_IMAGE_SCRIPT="/tmp/scratch/buildroot/final-config/post_build.sh"
`
	if diffs := compareBuildrootConfigsNormalized(ref, good); len(diffs) != 0 {
		t.Fatalf("expected zero diffs for named path exceptions, got %v", diffs)
	}

	// Missing enabled package or literal placeholder path must report explicit diffs.
	bad := `BR2_HOST_GCC_AT_LEAST_14=y
# BR2_PACKAGE_HOST_GO is not set
BR2_LINUX_KERNEL_VERSION="7.3.9"
BR2_ROOTFS_POST_IMAGE_SCRIPT="placeholder/post_build.sh"
`
	diffs := compareBuildrootConfigsNormalized(ref, bad)
	if len(diffs) < 3 {
		t.Fatalf("expected diffs for missing HOST_GO/EMBIGGEN_DISK/GCC15 and literal placeholder, got %v", diffs)
	}
}

// TestBuildrootBaselineTextIndependentOfScratchDir verifies that two Buildroot
// baseline evaluations using completely distinct ScratchDir temp roots produce
// byte-identical defconfig text with zero ScratchDir leakage.
func TestBuildrootBaselineTextIndependentOfScratchDir(t *testing.T) {
	// Prepare identical requests differing only in ScratchDir.
	layers := []*os_kconfig.FragmentLayer{
		{
			Name:   "configs-base/post",
			Origin: os_kconfig.ValueOrigin_VALUE_ORIGIN_BASE_POST,
			Dir:    "/ro/skiff/configs-base/post",
			Files: []os_kconfig.FragmentFile{
				{
					RelPath: "buildroot/config",
					Content: "BR2_ROOTFS_POST_IMAGE_SCRIPT=\"REPLACEME_FINAL_CONFIG_DIR/post_build.sh\"\nBR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES=\"REPLACEME_KERNEL_FRAGMENTS\"\n",
				},
			},
		},
	}
	reqA := &os_kconfig.EvaluateRequest{
		Domain:             os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot:         "/ro/skiff",
		ScratchDir:         filepath.Join(t.TempDir(), "scratch-a"),
		WorkspaceName:      "skiffos",
		Layers:             layers,
		TargetOptimization: "-falign-functions=32 ",
		SkiffVersion:       "2026.08-78-g88fedcca",
		SkiffVersionCommit: "88fedcca",
	}
	reqB := *reqA
	reqB.ScratchDir = filepath.Join(t.TempDir(), "scratch-b")

	// Verify byte-for-byte identity and zero ScratchDir substring leakage.
	_, textA := buildBuildrootBaselineText(reqA)
	_, textB := buildBuildrootBaselineText(&reqB)
	if textA != textB {
		t.Fatalf("baseline defconfig varied across distinct ScratchDirs:\nA:\n%s\nB:\n%s", textA, textB)
	}
	if strings.Contains(textA, reqA.ScratchDir) || strings.Contains(textA, "scratch-a") {
		t.Fatalf("ScratchDir leaked into baseline defconfig:\n%s", textA)
	}
}

// TestNativeSkiffOSIntegration runs the full Buildroot and Linux native Kconfig
// catalog and round-trip evaluation against a read-only SkiffOS checkout
// (intel/x64,virt/qemu) when SPACEWAVE_NATIVE_KCONFIG_SKIFFOS_DIR is set.
func TestNativeSkiffOSIntegration(t *testing.T) {
	// Skip unless the caller explicitly opts in with a local read-only SkiffOS checkout.
	skiffDir := strings.TrimSpace(os.Getenv("SPACEWAVE_NATIVE_KCONFIG_SKIFFOS_DIR"))
	if skiffDir == "" {
		t.Skip("SPACEWAVE_NATIVE_KCONFIG_SKIFFOS_DIR is unset")
	}

	// Load the real SkiffOS project read-only and resolve intel/x64,virt/qemu layers.
	proj, err := os_kconfig.LoadSkiffOSProject(skiffDir, nil)
	if err != nil {
		t.Fatalf("LoadSkiffOSProject: %v", err)
	}
	plan, err := proj.ResolveLayers([]os_kconfig.LayerSpec{{Name: "intel/x64"}, {Name: "virt/qemu"}}, "native-test")
	if err != nil || plan.Blocked {
		t.Fatalf("ResolveLayers: blocked=%v err=%v", plan.Blocked, err)
	}

	// Run Buildroot catalog and round-trip evaluation in an isolated scratch directory.
	eng := NewNativeEngine()
	scratchDir := t.TempDir()
	brReq := &os_kconfig.EvaluateRequest{
		Domain:                os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot:            skiffDir,
		ScratchDir:            scratchDir,
		WorkspaceName:         "native-test",
		Layers:                plan.BuildFragmentLayers(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT),
		BuildrootExternalDirs: plan.BuildrootExternalDirs(),
		BuildrootPatchesDirs:  plan.BuildrootPatchesDirs(),
		KernelPatchesDirs:     plan.KernelPatchesDirs(),
		UbootPatchesDirs:      plan.UbootPatchesDirs(),
		RootOverlayDirs:       plan.RootOverlayDirs(),
		TargetOptimization:    plan.TargetOptimizationFlags(),
		SourcePin:             &os_kconfig.SourcePin{SourceId: "buildroot", Arch: "x86_64"},
		Edits: []*os_kconfig.KconfigEdit{
			{
				Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
				SymbolName: "BR2_PACKAGE_JQ",
				Value:      "y",
			},
		},
	}
	brCat, err := eng.Catalog(t.Context(), brReq)
	if err != nil {
		t.Fatalf("buildroot Catalog failed: %v", err)
	}
	if len(brCat.GetSymbols()) == 0 {
		t.Fatal("expected non-empty buildroot catalog")
	}
	linuxVer := DeriveLinuxVersionFromSymbols(brCat.GetSymbols())
	if linuxVer == "" {
		t.Fatal("expected Buildroot catalog to resolve a concrete BR2_LINUX_KERNEL_VERSION")
	}
	brRes, err := eng.Evaluate(t.Context(), brReq)
	if err != nil {
		t.Fatalf("buildroot Evaluate failed: %v", err)
	}
	if !brRes.GetRoundtripVerified() {
		t.Fatalf("buildroot round-trip mismatch: eff=%s rt=%s", brRes.GetEffectiveConfigDigest(), brRes.GetRoundtripConfigDigest())
	}
	if strings.TrimSpace(brRes.GetMinimalFragment()) != "BR2_PACKAGE_JQ=y" {
		t.Fatalf("expected minimal Buildroot fragment BR2_PACKAGE_JQ=y, got %q", brRes.GetMinimalFragment())
	}
	if jq := findSymbolByName(brRes.GetChangedSymbols(), "BR2_PACKAGE_JQ"); jq == nil || jq.GetEffectiveValue() != "y" || jq.GetBaselineValue() == "y" {
		t.Fatalf("expected BR2_PACKAGE_JQ effective=y changed from baseline, got %v", jq)
	}

	// Verify Linux evaluation refuses an absent version pin with no fallback.
	if _, err := eng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:          os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot:      skiffDir,
		ScratchDir:      scratchDir,
		WorkspaceName:   "native-test",
		Arch:            "x86_64",
		LinuxTarballDir: os.Getenv("SPACEWAVE_NATIVE_KCONFIG_LINUX_TARBALL_DIR"),
		Layers:          plan.BuildFragmentLayers(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX),
		SourcePin:       &os_kconfig.SourcePin{SourceId: "linux", Revision: "9.99.99", Arch: "x86_64"},
	}); !errors.Is(err, os_kconfig.ErrMissingSource) {
		t.Fatalf("expected ErrMissingSource for absent linux version 9.99.99, got %v", err)
	}

	// Run Linux catalog and round-trip evaluation using the exact Buildroot-derived kernel version.
	linuxReq := &os_kconfig.EvaluateRequest{
		Domain:          os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot:      skiffDir,
		ScratchDir:      scratchDir,
		WorkspaceName:   "native-test",
		Arch:            "x86_64",
		LinuxTarballDir: os.Getenv("SPACEWAVE_NATIVE_KCONFIG_LINUX_TARBALL_DIR"),
		Layers:          plan.BuildFragmentLayers(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX),
		SourcePin:       &os_kconfig.SourcePin{SourceId: "linux", Revision: linuxVer, Arch: "x86_64"},
		Edits: []*os_kconfig.KconfigEdit{
			{
				Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
				SymbolName: "CONFIG_WIREGUARD",
				Value:      "m",
			},
		},
	}
	linuxCat, err := eng.Catalog(t.Context(), linuxReq)
	if err != nil {
		t.Fatalf("linux Catalog(%s) failed: %v", linuxVer, err)
	}
	if len(linuxCat.GetSymbols()) == 0 {
		t.Fatal("expected non-empty linux catalog")
	}
	linuxRes, err := eng.Evaluate(t.Context(), linuxReq)
	if err != nil {
		t.Fatalf("linux Evaluate(%s) failed: %v", linuxVer, err)
	}
	if !linuxRes.GetRoundtripVerified() {
		t.Fatalf("linux round-trip mismatch: eff=%s rt=%s", linuxRes.GetEffectiveConfigDigest(), linuxRes.GetRoundtripConfigDigest())
	}
	if strings.TrimSpace(linuxRes.GetMinimalFragment()) != "CONFIG_WIREGUARD=m" {
		t.Fatalf("expected minimal Linux fragment CONFIG_WIREGUARD=m, got %q", linuxRes.GetMinimalFragment())
	}
	if wg := findSymbolByName(linuxRes.GetChangedSymbols(), "CONFIG_WIREGUARD"); wg == nil || wg.GetEffectiveValue() != "m" || wg.GetBaselineValue() == "m" {
		t.Fatalf("expected CONFIG_WIREGUARD effective=m changed from baseline, got %v", wg)
	}
	wireless := findSymbolByName(linuxRes.GetChangedSymbols(), "CONFIG_WIRELESS")
	if wireless == nil || wireless.GetEffectiveValue() != "y" || wireless.GetEffectiveOrigin() != os_kconfig.ValueOrigin_VALUE_ORIGIN_SELECTED {
		t.Fatalf("expected CONFIG_WIRELESS forced to y via select despite virt/qemu disable, got %v", wireless)
	}
}

// TestNativeSkiffOSBoardParity compares the authoring solver's native Buildroot
// baseline .config against SkiffOS make configure's workspaces/skiffos/.config
// with named workspace path exceptions only, verifying zero semantic diffs.
func TestNativeSkiffOSBoardParity(t *testing.T) {
	// Skip unless pointed at a SkiffOS checkout containing a reference configured workspace.
	skiffDir := strings.TrimSpace(os.Getenv("SPACEWAVE_NATIVE_KCONFIG_SKIFFOS_DIR"))
	if skiffDir == "" {
		t.Skip("SPACEWAVE_NATIVE_KCONFIG_SKIFFOS_DIR is unset")
	}
	refPath := strings.TrimSpace(os.Getenv("SPACEWAVE_NATIVE_KCONFIG_REFERENCE_BUILDROOT_CONFIG"))
	if refPath == "" {
		refPath = filepath.Join(skiffDir, "workspaces", "skiffos", ".config")
	}
	refBytes, err := os.ReadFile(refPath)
	if err != nil {
		t.Skipf("reference Buildroot .config unavailable at %s: %v", refPath, err)
	}

	// Resolve intel/x64,virt/qemu and run native Buildroot baseline evaluation in scratch.
	proj, err := os_kconfig.LoadSkiffOSProject(skiffDir, nil)
	if err != nil {
		t.Fatalf("LoadSkiffOSProject: %v", err)
	}
	plan, err := proj.ResolveLayers([]os_kconfig.LayerSpec{{Name: "intel/x64"}, {Name: "virt/qemu"}}, "skiffos")
	if err != nil || plan.Blocked {
		t.Fatalf("ResolveLayers: blocked=%v err=%v", plan.Blocked, err)
	}
	gotLayers := make([]string, len(plan.EffectiveLayers))
	for i, l := range plan.EffectiveLayers {
		gotLayers[i] = l.Name
	}
	wantLayers := []string{
		"configs-base/pre",
		"intel/x64",
		"util/rootlogin",
		"virt/qemu",
		"overrides",
		"overrides/workspaces/skiffos",
		"configs-base/post",
	}
	if !slices.Equal(gotLayers, wantLayers) {
		t.Fatalf("SkiffOS effective layer order mismatch:\ngot:  %v\nwant: %v", gotLayers, wantLayers)
	}

	// Run native Buildroot resolution in two distinct temp roots and verify identical digests.
	scratchDir := t.TempDir()
	scratchDir2 := t.TempDir()
	eng := NewNativeEngine()
	makeBrReq := func(scratch string) *os_kconfig.EvaluateRequest {
		return &os_kconfig.EvaluateRequest{
			Domain:                os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			SourceRoot:            skiffDir,
			ScratchDir:            scratch,
			WorkspaceName:         "skiffos",
			Layers:                plan.BuildFragmentLayers(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT),
			BuildrootExternalDirs: plan.BuildrootExternalDirs(),
			BuildrootPatchesDirs:  plan.BuildrootPatchesDirs(),
			KernelPatchesDirs:     plan.KernelPatchesDirs(),
			UbootPatchesDirs:      plan.UbootPatchesDirs(),
			RootOverlayDirs:       plan.RootOverlayDirs(),
			TargetOptimization:    plan.TargetOptimizationFlags(),
			SourcePin:             &os_kconfig.SourcePin{SourceId: "buildroot", Arch: "x86_64"},
		}
	}
	brCat, err := eng.Catalog(t.Context(), makeBrReq(scratchDir))
	if err != nil {
		t.Fatalf("native Buildroot Catalog failed: %v", err)
	}
	if _, err := eng.Catalog(t.Context(), makeBrReq(scratchDir2)); err != nil {
		t.Fatalf("second native Buildroot Catalog failed: %v", err)
	}

	// Read both generated baseline .config files and verify identical SHA-256 across temp roots.
	gotBytes, err := os.ReadFile(filepath.Join(scratchDir, "buildroot", "baseline-out", ".config"))
	if err != nil {
		t.Fatalf("read solver buildroot baseline .config: %v", err)
	}
	gotBytes2, err := os.ReadFile(filepath.Join(scratchDir2, "buildroot", "baseline-out", ".config"))
	if err != nil {
		t.Fatalf("read second solver buildroot baseline .config: %v", err)
	}
	if os_kconfig.DigestBytes(gotBytes) != os_kconfig.DigestBytes(gotBytes2) {
		t.Fatalf("Buildroot baseline digest varied across distinct temp roots: %s != %s",
			os_kconfig.DigestBytes(gotBytes), os_kconfig.DigestBytes(gotBytes2))
	}
	diffs := compareBuildrootConfigsNormalized(string(refBytes), string(gotBytes))
	if len(diffs) != 0 {
		t.Fatalf("Buildroot board parity failed with %d diffs outside named path exceptions:\n%s", len(diffs), strings.Join(diffs, "\n"))
	}

	// Assert key Buildroot packages, toolchain flags, and derived Linux kernel version explicitly.
	gotMap := parseDotConfig(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, string(gotBytes))
	for sym, want := range map[string]string{
		"BR2_LINUX_KERNEL_VERSION":  "7.3.9",
		"BR2_PACKAGE_HOST_GO":       "y",
		"BR2_PACKAGE_EMBIGGEN_DISK": "y",
		"BR2_HOST_GCC_AT_LEAST_15":  "y",
		"BR2_EXTERNAL_NAMES":        "SKIFFOS",
		"BR2_TARGET_OPTIMIZATION":   "-falign-functions=32 ",
	} {
		if gotMap[sym] != want {
			t.Fatalf("board parity symbol %s = %q, want %q", sym, gotMap[sym], want)
		}
	}
	if ver := DeriveLinuxVersionFromSymbols(brCat.GetSymbols()); ver != "7.3.9" {
		t.Fatalf("DeriveLinuxVersionFromSymbols = %q, want 7.3.9", ver)
	}
	t.Logf("Board parity verified against %s: 0 semantic diffs across %d symbols (only named path exceptions differ); derived Linux=%s",
		refPath, len(gotMap), DeriveLinuxVersionFromSymbols(brCat.GetSymbols()))
}

// buildrootWorkspacePathExceptions lists the exact Buildroot config symbols
// whose values point into the per-workspace generated config or cache tree.
var buildrootWorkspacePathExceptions = map[string]bool{
	"BR2_DEFCONFIG":  true,
	"BR2_CCACHE_DIR": true,
	"BR2_PACKAGE_BUSYBOX_CONFIG_FRAGMENT_FILES": true,
	"BR2_TARGET_UBOOT_CONFIG_FRAGMENT_FILES":    true,
	"BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES":    true,
	"BR2_ROOTFS_POST_IMAGE_SCRIPT":              true,
	"BR2_ROOTFS_POST_BUILD_SCRIPT":              true,
	"BR2_ROOTFS_USERS_TABLES":                   true,
}

// compareBuildrootConfigsNormalized compares two Buildroot .config texts,
// allowing differences only on buildrootWorkspacePathExceptions while still
// rejecting literal "placeholder" or "REPLACEME_" tokens in every symbol.
func compareBuildrootConfigsNormalized(refText, gotText string) []string {
	refMap := parseDotConfig(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, refText)
	gotMap := parseDotConfig(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, gotText)
	keys := make(map[string]struct{}, len(refMap)+len(gotMap))
	for k := range refMap {
		keys[k] = struct{}{}
	}
	for k := range gotMap {
		keys[k] = struct{}{}
	}

	var diffs []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		rv, rok := refMap[k]
		gv, gok := gotMap[k]
		if !rok {
			rv = "<absent>"
		}
		if !gok {
			gv = "<absent>"
		}
		if strings.Contains(gv, "placeholder") || strings.Contains(gv, "REPLACEME_") {
			diffs = append(diffs, k+": got literal placeholder value "+gv)
			continue
		}
		if buildrootWorkspacePathExceptions[k] {
			continue
		}
		if rv != gv {
			diffs = append(diffs, k+": ref="+rv+" got="+gv)
		}
	}
	return diffs
}

// findSymbolByName returns the first SymbolEntry matching name or nil.
func findSymbolByName(entries []*os_kconfig.SymbolEntry, name string) *os_kconfig.SymbolEntry {
	for _, entry := range entries {
		if entry.GetName() == name {
			return entry
		}
	}
	return nil
}
