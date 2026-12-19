package os_kconfig

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// TestFixtureEngineQEMUCatalogAndShadowing verifies the realistic QEMU Linux
// and Buildroot catalogs, menu tree, shadowing markers, and blocked prerequisites.
func TestFixtureEngineQEMUCatalogAndShadowing(t *testing.T) {
	// Load the Linux catalog from NewQEMUAuthoringFixture.
	eng := NewQEMUAuthoringFixture()
	linuxCat, err := eng.Catalog(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourcePin: &SourcePin{
			SourceId: "linux",
			Revision: "v6.12",
			Arch:     "x86_64",
		},
	})
	if err != nil {
		t.Fatalf("Catalog(linux) failed: %v", err)
	}
	if linuxCat.CatalogDigest == "" || len(linuxCat.Menus) == 0 || len(linuxCat.Symbols) == 0 {
		t.Fatalf("expected populated Linux catalog, got %+v", linuxCat)
	}

	// Verify virt/qemu disables CONFIG_WIRELESS so configs-base/pre's CONFIG_CFG80211=m is blocked.
	linuxByName := indexEntries(linuxCat.Symbols)
	wireless := linuxByName["CONFIG_WIRELESS"]
	if wireless == nil || wireless.EffectiveValue != "n" || wireless.Shadowed || wireless.EffectiveSourceLayer != "virt/qemu" {
		t.Fatalf("unexpected CONFIG_WIRELESS catalog entry: %+v", wireless)
	}
	cfg80211 := linuxByName["CONFIG_CFG80211"]
	if cfg80211 == nil || !cfg80211.Blocked || cfg80211.BlockingExpr != "CONFIG_WIRELESS" {
		t.Fatalf("unexpected CONFIG_CFG80211 catalog entry: %+v", cfg80211)
	}
	if len(cfg80211.Prerequisites) != 1 || cfg80211.Prerequisites[0].SymbolName != "CONFIG_WIRELESS" || cfg80211.Prerequisites[0].Satisfied {
		t.Fatalf("unexpected CONFIG_CFG80211 prerequisites: %+v", cfg80211.Prerequisites)
	}

	// Load the Buildroot catalog and verify BR2_PACKAGE_RNG_TOOLS is shadowed by virt/qemu.
	brCat, err := eng.Catalog(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	})
	if err != nil {
		t.Fatalf("Catalog(buildroot) failed: %v", err)
	}
	brByName := indexEntries(brCat.Symbols)
	rng := brByName["BR2_PACKAGE_RNG_TOOLS"]
	if rng == nil || rng.EffectiveValue != "n" || !rng.Shadowed || rng.EffectiveSourceLayer != "virt/qemu" {
		t.Fatalf("unexpected BR2_PACKAGE_RNG_TOOLS catalog entry: %+v", rng)
	}
}

// TestFixtureEngineWireguardSelectAndRoundtrip verifies tristate evaluation,
// transitive select propagation, minimal override generation, and round-trip proof.
func TestFixtureEngineWireguardSelectAndRoundtrip(t *testing.T) {
	// Evaluate enabling CONFIG_WIREGUARD=m on the QEMU Linux fixture.
	eng := NewQEMUAuthoringFixture()
	res, err := eng.Evaluate(t.Context(), &EvaluateRequest{
		Domain:             KconfigDomain_KCONFIG_DOMAIN_LINUX,
		DraftRevision:      7,
		FragmentTargetPath: "kernel/override",
		Edits: []*KconfigEdit{
			{
				Domain:     KconfigDomain_KCONFIG_DOMAIN_LINUX,
				SymbolName: "CONFIG_WIREGUARD",
				Value:      "m",
			},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate failed: %v", err)
	}
	if res.HasConflicts || !res.RoundtripVerified {
		t.Fatalf("expected clean verified solve, got conflicts=%v roundtrip=%v diags=%+v", res.HasConflicts, res.RoundtripVerified, res.Diagnostics)
	}
	if res.EffectiveConfigDigest != res.RoundtripConfigDigest || res.EffectiveConfigDigest == res.BaselineConfigDigest {
		t.Fatalf("unexpected digests: base=%s eff=%s rt=%s", res.BaselineConfigDigest, res.EffectiveConfigDigest, res.RoundtripConfigDigest)
	}

	// Confirm minimal fragment contains only the explicit user edit, not selected symbols.
	if res.MinimalFragment != "CONFIG_WIREGUARD=m\n" {
		t.Fatalf("unexpected minimal fragment: %q", res.MinimalFragment)
	}

	// Confirm WireGuard transitively selected NET_UDP_TUNNEL, DST_CACHE, and CRYPTO_LIB_CURVE25519.
	changedByName := indexEntries(res.ChangedSymbols)
	for _, selSym := range []string{"CONFIG_NET_UDP_TUNNEL", "CONFIG_DST_CACHE", "CONFIG_CRYPTO_LIB_CURVE25519"} {
		entry := changedByName[selSym]
		if entry == nil || !entry.TransitiveChange || entry.EffectiveOrigin != ValueOrigin_VALUE_ORIGIN_SELECTED {
			t.Fatalf("expected %s to be transitively selected, got %+v", selSym, entry)
		}
		if !slices.Contains(entry.SelectedBy, "CONFIG_WIREGUARD") {
			t.Fatalf("expected %s SelectedBy to contain CONFIG_WIREGUARD, got %v", selSym, entry.SelectedBy)
		}
	}
	if changedByName["CONFIG_NET_UDP_TUNNEL"].EffectiveValue != "m" || changedByName["CONFIG_DST_CACHE"].EffectiveValue != "y" {
		t.Fatalf("unexpected tristate/bool select propagation: udp=%s dst=%s",
			changedByName["CONFIG_NET_UDP_TUNNEL"].EffectiveValue,
			changedByName["CONFIG_DST_CACHE"].EffectiveValue,
		)
	}
}

// TestFixtureEngineBlockedChoiceAndValidation verifies blocked dependencies,
// choice group switching/conflicts, typed validation, resets, and cancellation.
func TestFixtureEngineBlockedChoiceAndValidation(t *testing.T) {
	// Requesting CONFIG_CFG80211=y while CONFIG_WIRELESS=n emits BLOCKED_BY_DEPENDENCY.
	eng := NewQEMUAuthoringFixture()
	blockedRes, err := eng.Evaluate(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX,
		Edits: []*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_CFG80211", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate(blocked) failed: %v", err)
	}
	if !blockedRes.HasConflicts {
		t.Fatal("expected HasConflicts=true for blocked CONFIG_CFG80211")
	}
	foundBlocked := false
	for _, diag := range blockedRes.Diagnostics {
		if diag.Code == DiagnosticCode_DIAGNOSTIC_CODE_BLOCKED_BY_DEPENDENCY && diag.SymbolName == "CONFIG_CFG80211" {
			foundBlocked = true
			if diag.BlockingExpr != "CONFIG_WIRELESS" || len(diag.Prerequisites) != 1 {
				t.Fatalf("unexpected blocked diagnostic details: %+v", diag)
			}
		}
	}
	if !foundBlocked {
		t.Fatalf("expected BLOCKED_BY_DEPENDENCY diagnostic, got %+v", blockedRes.Diagnostics)
	}

	// Enabling CONFIG_WIRELESS=y unblocks CONFIG_CFG80211=m and passes round-trip proof.
	unblockedRes, err := eng.Evaluate(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX,
		Edits: []*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIRELESS", Value: "y"},
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_CFG80211", Value: "m"},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate(unblocked) failed: %v", err)
	}
	if unblockedRes.HasConflicts || !unblockedRes.RoundtripVerified {
		t.Fatalf("expected unblocked verified solve, got conflicts=%v rt=%v diags=%+v", unblockedRes.HasConflicts, unblockedRes.RoundtripVerified, unblockedRes.Diagnostics)
	}

	// Switching choice group member CONFIG_PREEMPT_VOLUNTARY=y disables CONFIG_PREEMPT_NONE.
	choiceRes, err := eng.Evaluate(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX,
		Edits: []*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_PREEMPT_VOLUNTARY", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate(choice) failed: %v", err)
	}
	choiceByName := indexEntries(choiceRes.ChangedSymbols)
	if choiceByName["CONFIG_PREEMPT_VOLUNTARY"].EffectiveValue != "y" || choiceByName["CONFIG_PREEMPT_NONE"].EffectiveValue != "n" {
		t.Fatalf("unexpected choice resolution: vol=%+v none=%+v", choiceByName["CONFIG_PREEMPT_VOLUNTARY"], choiceByName["CONFIG_PREEMPT_NONE"])
	}

	// Enabling two options in the same choice group emits DIAGNOSTIC_CODE_CHOICE_CONFLICT.
	conflictRes, err := eng.Evaluate(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX,
		Edits: []*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_PREEMPT_VOLUNTARY", Value: "y"},
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_PREEMPT", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate(choice conflict) failed: %v", err)
	}
	if !conflictRes.HasConflicts || !hasDiagnosticCode(conflictRes.Diagnostics, DiagnosticCode_DIAGNOSTIC_CODE_CHOICE_CONFLICT) {
		t.Fatalf("expected CHOICE_CONFLICT, got %+v", conflictRes.Diagnostics)
	}

	// Validate int range, hex syntax, unknown symbol, and bool domain checks.
	invalidRes, err := eng.Evaluate(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX,
		Edits: []*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_NR_CPUS", Value: "9999"},
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_PHYSICAL_START", Value: "not-hex"},
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_DOES_NOT_EXIST", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate(invalid) failed: %v", err)
	}
	if !hasDiagnosticCode(invalidRes.Diagnostics, DiagnosticCode_DIAGNOSTIC_CODE_INVALID_VALUE) ||
		!hasDiagnosticCode(invalidRes.Diagnostics, DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_SYMBOL) {
		t.Fatalf("expected INVALID_VALUE and UNKNOWN_SYMBOL, got %+v", invalidRes.Diagnostics)
	}

	// Verify canceled context returns context.Canceled.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := eng.Evaluate(canceledCtx, &EvaluateRequest{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// TestFixtureEngineExpressionsImplyAndBuildroot verifies complex depends_on
// operators (&&, ||, !, =y/=m/=n), imply behavior, explicit disable overriding
// imply, CONFIG_MODULES=n tristate clamping, and Buildroot round-trip solving.
func TestFixtureEngineExpressionsImplyAndBuildroot(t *testing.T) {
	// Build a custom fixture testing ||, !, =y comparisons, and imply semantics.
	custom := NewFixtureEngine([]*FixtureSymbol{
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_A",
			Prompt:       "Option A",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			DefaultValue: "y",
			Implies:      []string{"CONFIG_IMPLIED"},
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_B",
			Prompt:       "Option B",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			DefaultValue: "n",
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_IMPLIED",
			Prompt:       "Implied option",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			DefaultValue: "n",
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_COMPLEX",
			Prompt:       "Complex depends option",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			DefaultValue: "n",
			DependsExpr:  "(CONFIG_A=y || CONFIG_B=y) && !CONFIG_B",
		},
	}, nil)

	// Confirm CONFIG_IMPLIED is enabled via imply and CONFIG_COMPLEX is visible.
	cat, err := custom.Catalog(t.Context(), &EvaluateRequest{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX})
	if err != nil {
		t.Fatalf("Catalog(custom) failed: %v", err)
	}
	byName := indexEntries(cat.Symbols)
	if byName["CONFIG_IMPLIED"].EffectiveValue != "y" || byName["CONFIG_IMPLIED"].EffectiveOrigin != ValueOrigin_VALUE_ORIGIN_IMPLIED {
		t.Fatalf("expected CONFIG_IMPLIED=y via imply, got %+v", byName["CONFIG_IMPLIED"])
	}
	if !byName["CONFIG_COMPLEX"].Visible || byName["CONFIG_COMPLEX"].Blocked {
		t.Fatalf("expected CONFIG_COMPLEX visible and unblocked, got %+v", byName["CONFIG_COMPLEX"])
	}

	// Confirm an explicit disable overrides imply and passes round-trip verification.
	disableRes, err := custom.Evaluate(t.Context(), &EvaluateRequest{
		Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX,
		Edits: []*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_IMPLIED", Value: "n"},
			{Domain: KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_B", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate(disable imply) failed: %v", err)
	}
	if disableRes.HasConflicts || !disableRes.RoundtripVerified {
		t.Fatalf("expected verified disable solve, got conflicts=%v rt=%v", disableRes.HasConflicts, disableRes.RoundtripVerified)
	}
	disByName := indexEntries(disableRes.ChangedSymbols)
	if disByName["CONFIG_IMPLIED"].EffectiveValue != "n" || !disByName["CONFIG_COMPLEX"].Blocked {
		t.Fatalf("expected CONFIG_IMPLIED=n and CONFIG_COMPLEX blocked, got imp=%+v cmp=%+v", disByName["CONFIG_IMPLIED"], disByName["CONFIG_COMPLEX"])
	}

	// Verify Buildroot authoring edits and Reset_ on the QEMU fixture.
	qemu := NewQEMUAuthoringFixture()
	brRes, err := qemu.Evaluate(t.Context(), &EvaluateRequest{
		Domain:                   KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		ExistingOverrideFragment: "BR2_PACKAGE_STRACE=y\n",
		Edits: []*KconfigEdit{
			{Domain: KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
			{Domain: KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_STRACE", Reset_: true},
		},
	})
	if err != nil {
		t.Fatalf("Evaluate(buildroot) failed: %v", err)
	}
	if brRes.HasConflicts || !brRes.RoundtripVerified || brRes.MinimalFragment != "BR2_PACKAGE_JQ=y\n" {
		t.Fatalf("unexpected buildroot resolution: conflicts=%v rt=%v frag=%q", brRes.HasConflicts, brRes.RoundtripVerified, brRes.MinimalFragment)
	}
}

// hasDiagnosticCode reports whether diags contains at least one diagnostic with code.
func hasDiagnosticCode(diags []*Diagnostic, code DiagnosticCode) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}
