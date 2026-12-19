package os_kconfig

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
)

// FixtureEngine implements Engine in memory with deterministic Kconfig
// expression evaluation, select/imply propagation, choice groups, minimal
// override generation, and clean-room round-trip verification.
type FixtureEngine struct {
	// symbolsByDomain maps each KconfigDomain to its ordered catalog symbols.
	symbolsByDomain map[KconfigDomain][]*FixtureSymbol
	// defaultLayersByDomain holds default SkiffOS fragment layers used when a request omits Layers.
	defaultLayersByDomain map[KconfigDomain][]*FragmentLayer
}

// NewFixtureEngine constructs a FixtureEngine from explicit symbol definitions
// and optional default fragment layers per domain.
func NewFixtureEngine(
	symbols []*FixtureSymbol,
	defaultLayers map[KconfigDomain][]*FragmentLayer,
) *FixtureEngine {
	// Partition symbols by domain while preserving caller declaration order.
	byDomain := make(map[KconfigDomain][]*FixtureSymbol)
	for _, sym := range symbols {
		if sym == nil || sym.Domain == KconfigDomain_KCONFIG_DOMAIN_UNKNOWN {
			continue
		}
		byDomain[sym.Domain] = append(byDomain[sym.Domain], sym)
	}

	// Copy default layers map so callers cannot mutate engine state after construction.
	layersCopy := make(map[KconfigDomain][]*FragmentLayer, len(defaultLayers))
	for domain, layers := range defaultLayers {
		layersCopy[domain] = slices.Clone(layers)
	}

	return &FixtureEngine{
		symbolsByDomain:       byDomain,
		defaultLayersByDomain: layersCopy,
	}
}

// NewQEMUAuthoringFixture constructs a realistic intel/x64,virt/qemu Linux and
// Buildroot authoring fixture with WireGuard select propagation, shadowed
// wireless and rng-tools assignments, blocked cfg80211 prerequisites, and
// mutually exclusive choice groups.
func NewQEMUAuthoringFixture() *FixtureEngine {
	// Define Linux and Buildroot symbols matching an intel/x64 + virt/qemu stack.
	symbols := []*FixtureSymbol{
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_MODULES",
			Prompt:       "Enable loadable module support",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Allow kernel modules to be built and loaded dynamically.",
			MenuPath:     []string{"General setup"},
			DefaultValue: "y",
			SourceFile:   "init/Kconfig",
			SourceLine:   2100,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_NET",
			Prompt:       "Networking support",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Enable core Linux networking subsystem.",
			MenuPath:     []string{"Networking support"},
			DefaultValue: "y",
			SourceFile:   "net/Kconfig",
			SourceLine:   6,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_INET",
			Prompt:       "TCP/IP networking",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Enable IPv4/TCP/UDP networking protocols.",
			MenuPath:     []string{"Networking support", "Networking options"},
			DefaultValue: "y",
			DependsExpr:  "CONFIG_NET",
			SourceFile:   "net/Kconfig",
			SourceLine:   72,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_NET_UDP_TUNNEL",
			Prompt:       "UDP tunnel support",
			Type:         SymbolType_SYMBOL_TYPE_TRISTATE,
			Help:         "Shared UDP tunneling support used by WireGuard and VXLAN.",
			MenuPath:     []string{"Networking support", "Networking options"},
			DefaultValue: "n",
			DependsExpr:  "CONFIG_INET",
			SourceFile:   "net/ipv4/Kconfig",
			SourceLine:   390,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_DST_CACHE",
			Prompt:       "Destination cache",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Per-CPU destination route cache.",
			MenuPath:     []string{"Networking support", "Networking options"},
			DefaultValue: "n",
			SourceFile:   "net/Kconfig",
			SourceLine:   120,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_CRYPTO_LIB_CURVE25519",
			Prompt:       "Curve25519 crypto library",
			Type:         SymbolType_SYMBOL_TYPE_TRISTATE,
			Help:         "Elliptic curve Diffie-Hellman primitives.",
			MenuPath:     []string{"Cryptographic API"},
			DefaultValue: "n",
			SourceFile:   "lib/crypto/Kconfig",
			SourceLine:   44,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_WIREGUARD",
			Prompt:       "WireGuard secure network tunnel",
			Type:         SymbolType_SYMBOL_TYPE_TRISTATE,
			Help:         "Fast, modern, secure VPN tunnel.",
			MenuPath:     []string{"Device Drivers", "Network device support"},
			DefaultValue: "n",
			DependsExpr:  "CONFIG_NET && CONFIG_INET",
			Selects: []string{
				"CONFIG_NET_UDP_TUNNEL",
				"CONFIG_DST_CACHE",
				"CONFIG_CRYPTO_LIB_CURVE25519",
			},
			SourceFile: "drivers/net/Kconfig",
			SourceLine: 94,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_WIRELESS",
			Prompt:       "Wireless",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Enable wireless networking support.",
			MenuPath:     []string{"Networking support", "Wireless"},
			DefaultValue: "y",
			DependsExpr:  "CONFIG_NET",
			SourceFile:   "net/wireless/Kconfig",
			SourceLine:   1,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_CFG80211",
			Prompt:       "cfg80211 - wireless configuration API",
			Type:         SymbolType_SYMBOL_TYPE_TRISTATE,
			Help:         "Linux 802.11 wireless configuration API.",
			MenuPath:     []string{"Networking support", "Wireless"},
			DefaultValue: "n",
			DependsExpr:  "CONFIG_WIRELESS",
			SourceFile:   "net/wireless/Kconfig",
			SourceLine:   25,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_LOCALVERSION",
			Prompt:       "Local version - append to kernel release",
			Type:         SymbolType_SYMBOL_TYPE_STRING,
			Help:         "Append an extra string to the end of your kernel version.",
			MenuPath:     []string{"General setup"},
			DefaultValue: "\"\"",
			SourceFile:   "init/Kconfig",
			SourceLine:   64,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_NR_CPUS",
			Prompt:       "Maximum number of CPUs",
			Type:         SymbolType_SYMBOL_TYPE_INT,
			Help:         "Maximum number of CPUs supported by this kernel.",
			MenuPath:     []string{"Processor type and features"},
			DefaultValue: "64",
			RangeMin:     1,
			RangeMax:     512,
			HasRange:     true,
			SourceFile:   "arch/x86/Kconfig",
			SourceLine:   980,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:         "CONFIG_PHYSICAL_START",
			Prompt:       "Physical address where the kernel is loaded",
			Type:         SymbolType_SYMBOL_TYPE_HEX,
			Help:         "Physical address where the kernel image is loaded.",
			MenuPath:     []string{"Processor type and features"},
			DefaultValue: "0x1000000",
			SourceFile:   "arch/x86/Kconfig",
			SourceLine:   2140,
		},
		{
			Domain:        KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:          "CONFIG_PREEMPT_NONE",
			Prompt:        "No Forced Preemption (Server)",
			Type:          SymbolType_SYMBOL_TYPE_BOOL,
			Help:          "Traditional Linux preemption model geared towards throughput.",
			MenuPath:      []string{"General setup", "Preemption Model"},
			ChoiceGroupID: "choice_preempt_model",
			DefaultValue:  "y",
			SourceFile:    "kernel/Kconfig.preempt",
			SourceLine:    18,
		},
		{
			Domain:        KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:          "CONFIG_PREEMPT_VOLUNTARY",
			Prompt:        "Voluntary Kernel Preemption (Desktop)",
			Type:          SymbolType_SYMBOL_TYPE_BOOL,
			Help:          "Reduce latency by adding explicit preemption points.",
			MenuPath:      []string{"General setup", "Preemption Model"},
			ChoiceGroupID: "choice_preempt_model",
			DefaultValue:  "n",
			SourceFile:    "kernel/Kconfig.preempt",
			SourceLine:    32,
		},
		{
			Domain:        KconfigDomain_KCONFIG_DOMAIN_LINUX,
			Name:          "CONFIG_PREEMPT",
			Prompt:        "Preemptible Kernel (Low-Latency Desktop)",
			Type:          SymbolType_SYMBOL_TYPE_BOOL,
			Help:          "Preempt all kernel code outside spinlocks.",
			MenuPath:      []string{"General setup", "Preemption Model"},
			ChoiceGroupID: "choice_preempt_model",
			DefaultValue:  "n",
			SourceFile:    "kernel/Kconfig.preempt",
			SourceLine:    48,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			Name:         "BR2_PACKAGE_RNG_TOOLS",
			Prompt:       "rng-tools",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Daemon to use a Hardware TRNG.",
			MenuPath:     []string{"Target packages", "Hardware handling"},
			DefaultValue: "y",
			SourceFile:   "package/rng-tools/Config.in",
			SourceLine:   1,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			Name:         "BR2_PACKAGE_JQ",
			Prompt:       "jq",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Command-line JSON processor.",
			MenuPath:     []string{"Target packages", "Text editors and viewers"},
			DefaultValue: "n",
			SourceFile:   "package/jq/Config.in",
			SourceLine:   1,
		},
		{
			Domain:       KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			Name:         "BR2_PACKAGE_STRACE",
			Prompt:       "strace",
			Type:         SymbolType_SYMBOL_TYPE_BOOL,
			Help:         "Diagnostic and debugging system call tracer.",
			MenuPath:     []string{"Target packages", "Debugging, profiling and benchmark"},
			DefaultValue: "n",
			SourceFile:   "package/strace/Config.in",
			SourceLine:   1,
		},
		{
			Domain:        KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			Name:          "BR2_INIT_SYSTEMD",
			Prompt:        "systemd",
			Type:          SymbolType_SYMBOL_TYPE_BOOL,
			Help:          "Use systemd as the init system.",
			MenuPath:      []string{"System configuration", "Init system"},
			ChoiceGroupID: "choice_br2_init",
			DefaultValue:  "y",
			SourceFile:    "system/Config.in",
			SourceLine:    112,
		},
		{
			Domain:        KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			Name:          "BR2_INIT_BUSYBOX",
			Prompt:        "BusyBox",
			Type:          SymbolType_SYMBOL_TYPE_BOOL,
			Help:          "Use BusyBox as the init system.",
			MenuPath:      []string{"System configuration", "Init system"},
			ChoiceGroupID: "choice_br2_init",
			DefaultValue:  "n",
			SourceFile:    "system/Config.in",
			SourceLine:    95,
		},
	}

	// Define default SkiffOS layers matching real intel/x64 + virt/qemu:
	// configs-base/pre/kernel/wifi requests CONFIG_CFG80211=m while virt/qemu
	// disables CONFIG_WIRELESS (blocked dependency), and virt/qemu shadows
	// configs-base/pre/buildroot/rng's BR2_PACKAGE_RNG_TOOLS=y.
	defaultLayers := map[KconfigDomain][]*FragmentLayer{
		KconfigDomain_KCONFIG_DOMAIN_LINUX: {
			{
				Name:   "configs-base/pre",
				Origin: ValueOrigin_VALUE_ORIGIN_BASE_PRE,
				Files: []FragmentFile{
					{
						RelPath: "configs-base/pre/kernel/wifi",
						Content: "CONFIG_CFG80211=m\n",
					},
				},
			},
			{
				Name:   "intel/x64",
				Origin: ValueOrigin_VALUE_ORIGIN_LAYER,
				Files: []FragmentFile{
					{
						RelPath: "configs/intel/x64/kernel/x64",
						Content: "CONFIG_NET=y\nCONFIG_INET=y\nCONFIG_MODULES=y\n",
					},
				},
			},
			{
				Name:   "virt/qemu",
				Origin: ValueOrigin_VALUE_ORIGIN_LAYER,
				Files: []FragmentFile{
					{
						RelPath: "configs/virt/qemu/kernel/qemu",
						Content: "# CONFIG_WIRELESS is not set\n",
					},
				},
			},
		},
		KconfigDomain_KCONFIG_DOMAIN_BUILDROOT: {
			{
				Name:   "configs-base/pre",
				Origin: ValueOrigin_VALUE_ORIGIN_BASE_PRE,
				Files: []FragmentFile{
					{
						RelPath: "configs-base/pre/buildroot/rng",
						Content: "BR2_PACKAGE_RNG_TOOLS=y\n",
					},
				},
			},
			{
				Name:   "virt/qemu",
				Origin: ValueOrigin_VALUE_ORIGIN_LAYER,
				Files: []FragmentFile{
					{
						RelPath: "configs/virt/qemu/buildroot/rng",
						Content: "# BR2_PACKAGE_RNG_TOOLS is not set\n",
					},
				},
			},
		},
	}

	return NewFixtureEngine(symbols, defaultLayers)
}

// Catalog returns the full Kconfig menu hierarchy and baseline symbol catalog
// for the requested domain.
func (e *FixtureEngine) Catalog(ctx context.Context, req *EvaluateRequest) (*DomainCatalog, error) {
	// Respect caller context cancellation before solving baseline state.
	if err := ctx.Err(); err != nil {
		return nil, context.Canceled
	}
	if req == nil || len(e.symbolsByDomain[req.Domain]) == 0 {
		return nil, ErrInvalidDomain
	}

	// Solve baseline values using request layers or fixture defaults.
	symbols := e.symbolsByDomain[req.Domain]
	layers := req.Layers
	if len(layers) == 0 {
		layers = e.defaultLayersByDomain[req.Domain]
	}
	solved := solveFixtureDomain(req.Domain, symbols, layers, nil, nil)

	// Build the collapsible menu tree and deterministic catalog digest.
	menus := buildFixtureMenus(symbols, solved.entries)
	var digestInput strings.Builder
	for _, entry := range solved.entries {
		digestInput.WriteString(entry.Name)
		digestInput.WriteByte('=')
		digestInput.WriteString(entry.EffectiveValue)
		digestInput.WriteByte('\n')
	}

	return &DomainCatalog{
		Domain:        req.Domain,
		SourcePin:     req.SourcePin,
		CatalogDigest: DigestString(digestInput.String()),
		Menus:         menus,
		Symbols:       solved.entries,
	}, nil
}

// Evaluate resolves baseline and edited configurations, provenance, blocking
// prerequisites, minimal override fragments, and clean-room round-trip proof.
func (e *FixtureEngine) Evaluate(ctx context.Context, req *EvaluateRequest) (*DomainResolution, error) {
	// Respect caller context cancellation and validate the target domain.
	if err := ctx.Err(); err != nil {
		return nil, context.Canceled
	}
	if req == nil || len(e.symbolsByDomain[req.Domain]) == 0 {
		return nil, ErrInvalidDomain
	}

	// Select request layers or fall back to default fixture layers.
	symbols := e.symbolsByDomain[req.Domain]
	symbolByName := make(map[string]*FixtureSymbol, len(symbols))
	for _, sym := range symbols {
		symbolByName[sym.Name] = sym
	}
	layers := req.Layers
	if len(layers) == 0 {
		layers = e.defaultLayersByDomain[req.Domain]
	}

	// Solve the clean baseline configuration before workspace overrides.
	baseline := solveFixtureDomain(req.Domain, symbols, layers, nil, nil)

	// Build the minimal override fragment from existing overrides and draft edits.
	minimalText, minimalDigest, applied := BuildMinimalFragment(
		req.Domain,
		baseline.values,
		nil,
		req.Edits,
		req.ExistingOverrideFragment,
	)

	// Validate edits for unknown symbols, invalid values, and choice conflicts.
	var diagnostics []*Diagnostic
	diagnostics = append(diagnostics, baseline.diagnostics...)
	validOverrides := make(map[string]string, len(applied))
	requestedOrder := make([]string, 0, len(applied))
	choiceSelections := make(map[string][]string)

	// Check each applied override against the catalog and record choice selections.
	for _, symName := range slices.Sorted(maps.Keys(applied)) {
		val := applied[symName]
		sym, ok := symbolByName[symName]
		if !ok {
			diagnostics = append(diagnostics, &Diagnostic{
				Severity:   DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
				Code:       DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_SYMBOL,
				Domain:     req.Domain,
				SymbolName: symName,
				Message:    "symbol " + symName + " does not exist in the pinned catalog",
			})
			continue
		}
		if errMsg := validateSymbolValue(sym, val); errMsg != "" {
			diagnostics = append(diagnostics, &Diagnostic{
				Severity:   DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
				Code:       DiagnosticCode_DIAGNOSTIC_CODE_INVALID_VALUE,
				Domain:     req.Domain,
				SymbolName: symName,
				Message:    errMsg,
			})
			continue
		}
		if sym.ChoiceGroupID != "" && val == "y" {
			choiceSelections[sym.ChoiceGroupID] = append(choiceSelections[sym.ChoiceGroupID], symName)
		}
		validOverrides[symName] = val
		requestedOrder = append(requestedOrder, symName)
	}

	// Report mutually exclusive choice groups with more than one enabled option.
	for groupID, selected := range choiceSelections {
		if len(selected) <= 1 {
			continue
		}
		slices.Sort(selected)
		diagnostics = append(diagnostics, &Diagnostic{
			Severity:   DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
			Code:       DiagnosticCode_DIAGNOSTIC_CODE_CHOICE_CONFLICT,
			Domain:     req.Domain,
			SymbolName: selected[0],
			Message: "choice group " + groupID + " cannot enable multiple symbols: " +
				strings.Join(selected, ", "),
		})
	}

	// Solve the effective configuration with valid overrides applied.
	effective := solveFixtureDomain(req.Domain, symbols, layers, validOverrides, requestedOrder)

	// Compute changed symbols, symbol deltas, transitive changes, and blocked diagnostics.
	baselineByName := indexEntries(baseline.entries)
	var changedSymbols []*SymbolEntry
	var symbolDeltas []*SymbolEntry

	// Annotate each resolved entry with baseline diffs, transitive changes, and blockers.
	for _, entry := range effective.entries {
		baseEntry := baselineByName[entry.Name]
		if baseEntry != nil {
			entry.BaselineValue = baseEntry.EffectiveValue
		}
		reqVal, wasRequested := validOverrides[entry.Name]
		if wasRequested {
			entry.RequestedValue = reqVal
		}
		entry.ChangedFromBaseline = entry.EffectiveValue != entry.BaselineValue
		entry.TransitiveChange = entry.ChangedFromBaseline && !wasRequested

		if entry.TransitiveChange {
			diagnostics = append(diagnostics, &Diagnostic{
				Severity:   DiagnosticSeverity_DIAGNOSTIC_SEVERITY_INFO,
				Code:       DiagnosticCode_DIAGNOSTIC_CODE_TRANSITIVE_CHANGE,
				Domain:     req.Domain,
				SymbolName: entry.Name,
				Message: entry.Name + " changed transitively from " +
					entry.BaselineValue + " to " + entry.EffectiveValue,
			})
		}

		if wasRequested && entry.EffectiveValue != reqVal {
			if entry.Blocked {
				diagnostics = append(diagnostics, &Diagnostic{
					Severity:      DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
					Code:          DiagnosticCode_DIAGNOSTIC_CODE_BLOCKED_BY_DEPENDENCY,
					Domain:        req.Domain,
					SymbolName:    entry.Name,
					Message:       entry.Name + " cannot be set to " + reqVal + " because " + entry.BlockingExpr + " is not satisfied",
					BlockingExpr:  entry.BlockingExpr,
					Prerequisites: entry.Prerequisites,
				})
			} else {
				diagnostics = append(diagnostics, &Diagnostic{
					Severity:   DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
					Code:       DiagnosticCode_DIAGNOSTIC_CODE_DROPPED_OPTION,
					Domain:     req.Domain,
					SymbolName: entry.Name,
					Message:    entry.Name + " requested " + reqVal + " but resolved to " + entry.EffectiveValue,
				})
			}
		}

		if shouldIncludeChangedSymbol(entry, wasRequested) {
			changedSymbols = append(changedSymbols, entry)
		}
		if baseEntry == nil || symbolEntryChanged(baseEntry, entry) {
			symbolDeltas = append(symbolDeltas, entry)
		}
	}

	// Re-evaluate cleanly from baseline layers plus minimalText alone for round-trip proof.
	roundtripOverrides := make(map[string]string)
	var roundtripOrder []string
	if minimalText != "" {
		rtEntries, parseErr := parseFragmentEntries(
			req.Domain,
			minimalText,
			"workspace-override",
			"override",
			ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE,
		)
		if parseErr == nil {
			for _, rt := range rtEntries {
				if sym, ok := symbolByName[rt.symbol]; ok && validateSymbolValue(sym, rt.record.Value) == "" {
					roundtripOverrides[rt.symbol] = rt.record.Value
					roundtripOrder = append(roundtripOrder, rt.symbol)
				}
			}
		}
	}
	roundtrip := solveFixtureDomain(req.Domain, symbols, layers, roundtripOverrides, roundtripOrder)
	roundtripVerified := effective.digest != "" && effective.digest == roundtrip.digest
	if !roundtripVerified {
		diagnostics = append(diagnostics, &Diagnostic{
			Severity: DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
			Code:     DiagnosticCode_DIAGNOSTIC_CODE_ROUNDTRIP_DIGEST_MISMATCH,
			Domain:   req.Domain,
			Message:  "clean regeneration from minimal override fragment diverged from effective config",
		})
	}

	// Sort diagnostics and compute conflict status.
	sortDiagnostics(diagnostics)
	hasConflicts := false
	for _, diag := range diagnostics {
		if diag.Severity == DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR {
			hasConflicts = true
			break
		}
	}

	return &DomainResolution{
		Domain:                req.Domain,
		SourcePin:             req.SourcePin,
		DraftRevision:         req.DraftRevision,
		BaselineConfigDigest:  baseline.digest,
		EffectiveConfigDigest: effective.digest,
		RoundtripConfigDigest: roundtrip.digest,
		RoundtripVerified:     roundtripVerified,
		MinimalFragment:       minimalText,
		MinimalFragmentDigest: minimalDigest,
		FragmentTargetPath:    req.FragmentTargetPath,
		ChangedSymbols:        changedSymbols,
		SymbolDeltas:          symbolDeltas,
		Diagnostics:           diagnostics,
		HasConflicts:          hasConflicts,
		ResolvedAt:            timestamppb.Now(),
	}, nil
}

// fixtureSolveResult holds internal outputs of one deterministic Kconfig solve pass.
type fixtureSolveResult struct {
	// values maps canonical symbol names to their resolved effective values.
	values map[string]string
	// entries holds the resolved SymbolEntry slice in catalog order.
	entries []*SymbolEntry
	// digest is the SHA-256 hex digest of the canonical resolved .config text.
	digest string
	// diagnostics holds layer merge diagnostics from MergeFragments.
	diagnostics []*Diagnostic
}

// solveFixtureDomain merges layers, applies overrides, evaluates depends_on,
// select, imply, and choice groups to a fixed point, and builds SymbolEntry rows.
func solveFixtureDomain(
	domain KconfigDomain,
	symbols []*FixtureSymbol,
	layers []*FragmentLayer,
	overrides map[string]string,
	overrideOrder []string,
) *fixtureSolveResult {
	// Merge base and SkiffOS fragment layers to capture provenance and shadowing.
	layerValues, history, _, mergeDiags := MergeFragments(domain, layers)

	// Initialize working values, origins, and source layers from defaults, layers, and overrides.
	symByName := make(map[string]*FixtureSymbol, len(symbols))
	values := make(map[string]string, len(symbols))
	origins := make(map[string]ValueOrigin, len(symbols))
	sourceLayers := make(map[string]string, len(symbols))
	explicitDisable := make(map[string]bool)

	// Seed each symbol from its default, then layer merge, then workspace overrides.
	for _, sym := range symbols {
		symByName[sym.Name] = sym
		values[sym.Name] = defaultForSymbol(sym)
		origins[sym.Name] = ValueOrigin_VALUE_ORIGIN_DEFAULT
		if v, ok := layerValues[sym.Name]; ok {
			values[sym.Name] = v
			if recs := history[sym.Name]; len(recs) > 0 {
				last := recs[len(recs)-1]
				origins[sym.Name] = last.Origin
				sourceLayers[sym.Name] = last.LayerName
				if last.ExplicitDisable {
					explicitDisable[sym.Name] = true
				}
			}
		}
		if v, ok := overrides[sym.Name]; ok {
			values[sym.Name] = v
			origins[sym.Name] = ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE
			sourceLayers[sym.Name] = "workspace-override"
			if v == "n" {
				explicitDisable[sym.Name] = true
			} else {
				delete(explicitDisable, sym.Name)
			}
		}
	}

	// Resolve mutually exclusive choice groups so exactly one member is "y".
	resolveChoiceGroups(symbols, values, origins, sourceLayers, overrides, overrideOrder)

	// Propagate depends_on, select, and imply until values reach a fixed point.
	selectedBy := make(map[string][]string)
	selectedTri := make(map[string]int)
	impliedTri := make(map[string]int)
	depTri := make(map[string]int, len(symbols))
	_, hasModulesSym := symByName["CONFIG_MODULES"]

	// Iterate dependency, select, and imply rules until symbol values stabilize.
	for range 16 {
		changed := false
		clear(selectedBy)
		clear(selectedTri)
		clear(impliedTri)

		// Seed each symbol from its default, then layer merge, then workspace overrides.
		for _, sym := range symbols {
			depTri[sym.Name] = evalDependsExpr(sym.DependsExpr, values)
		}

		// Seed each symbol from its default, then layer merge, then workspace overrides.
		for _, sym := range symbols {
			curTri := valueToTristate(values[sym.Name])
			if curTri == 0 || depTri[sym.Name] == 0 {
				continue
			}
			for _, target := range sym.Selects {
				if curTri > selectedTri[target] {
					selectedTri[target] = curTri
				}
				selectedBy[target] = append(selectedBy[target], sym.Name)
			}
			for _, target := range sym.Implies {
				if curTri > impliedTri[target] {
					impliedTri[target] = curTri
				}
			}
		}

		modulesEnabled := !hasModulesSym || values["CONFIG_MODULES"] == "y"
		// Seed each symbol from its default, then layer merge, then workspace overrides.
		for _, sym := range symbols {
			if sym.Type != SymbolType_SYMBOL_TYPE_BOOL && sym.Type != SymbolType_SYMBOL_TYPE_TRISTATE {
				continue
			}
			cur := values[sym.Name]
			next := cur
			sel := selectedTri[sym.Name]
			imp := impliedTri[sym.Name]
			dep := depTri[sym.Name]

			if sel > 0 {
				want := max(valueToTristate(cur), sel)
				if sym.Type == SymbolType_SYMBOL_TYPE_BOOL || !modulesEnabled {
					want = 2
				}
				next = tristateToValue(want)
				if next != cur {
					origins[sym.Name] = ValueOrigin_VALUE_ORIGIN_SELECTED
					sourceLayers[sym.Name] = ""
				}
			} else if dep == 0 {
				next = "n"
			} else {
				if imp > 0 && !explicitDisable[sym.Name] {
					want := max(valueToTristate(cur), imp)
					if sym.Type == SymbolType_SYMBOL_TYPE_BOOL || !modulesEnabled {
						want = 2
					}
					if tristateToValue(want) != cur {
						next = tristateToValue(want)
						origins[sym.Name] = ValueOrigin_VALUE_ORIGIN_IMPLIED
						sourceLayers[sym.Name] = ""
					}
				}
				if sym.Type == SymbolType_SYMBOL_TYPE_TRISTATE {
					if dep == 1 && next == "y" {
						next = "m"
					}
					if !modulesEnabled && next == "m" {
						next = "n"
					}
				}
			}

			if next != cur {
				values[sym.Name] = next
				changed = true
			}
		}

		if !changed {
			break
		}
	}

	// Build final SymbolEntry records with allowed values, visibility, and prerequisites.
	modulesEnabled := !hasModulesSym || values["CONFIG_MODULES"] == "y"
	entries := make([]*SymbolEntry, 0, len(symbols))
	for _, sym := range symbols {
		dep := evalDependsExpr(sym.DependsExpr, values)
		sel := selectedTri[sym.Name]
		allowed := computeAllowedValues(sym, dep, sel, modulesEnabled)
		visible := sym.Prompt != "" && dep > 0
		changeable := visible && (len(allowed) > 1 || (sym.Type != SymbolType_SYMBOL_TYPE_BOOL && sym.Type != SymbolType_SYMBOL_TYPE_TRISTATE))
		blocked := dep == 0

		var blockingExpr string
		var prereqs []*Prerequisite
		if blocked && sym.DependsExpr != "" {
			blockingExpr = sym.DependsExpr
			prereqs = extractPrerequisites(sym.DependsExpr, values, symByName)
		}

		selBy := slices.Clone(selectedBy[sym.Name])
		slices.Sort(selBy)
		selBy = slices.Compact(selBy)

		recs := history[sym.Name]
		shadowed := false
		for _, rec := range recs {
			if rec.Shadowed {
				shadowed = true
				break
			}
		}

		entries = append(entries, &SymbolEntry{
			Name:                 sym.Name,
			Prompt:               sym.Prompt,
			Type:                 sym.Type,
			Help:                 sym.Help,
			MenuPath:             slices.Clone(sym.MenuPath),
			ChoiceGroupId:        sym.ChoiceGroupID,
			SourceFile:           sym.SourceFile,
			SourceLine:           sym.SourceLine,
			EffectiveValue:       values[sym.Name],
			BaselineValue:        values[sym.Name],
			EffectiveOrigin:      origins[sym.Name],
			EffectiveSourceLayer: sourceLayers[sym.Name],
			AllowedValues:        allowed,
			Visible:              visible,
			Changeable:           changeable,
			Shadowed:             shadowed,
			Blocked:              blocked,
			DependsExpr:          sym.DependsExpr,
			BlockingExpr:         blockingExpr,
			Prerequisites:        prereqs,
			Selects:              slices.Clone(sym.Selects),
			SelectedBy:           selBy,
			Implies:              slices.Clone(sym.Implies),
			RangeMin:             sym.RangeMin,
			RangeMax:             sym.RangeMax,
			HasRange:             sym.HasRange,
			Assignments:          recs,
		})
	}

	// Compute deterministic .config digest over all resolved symbol values.
	configText := formatFragmentMap(values)
	return &fixtureSolveResult{
		values:      values,
		entries:     entries,
		digest:      DigestString(configText),
		diagnostics: mergeDiags,
	}
}

// resolveChoiceGroups enforces mutual exclusion within each choice group.
func resolveChoiceGroups(
	symbols []*FixtureSymbol,
	values map[string]string,
	origins map[string]ValueOrigin,
	sourceLayers map[string]string,
	overrides map[string]string,
	overrideOrder []string,
) {
	// Group member symbols by ChoiceGroupID.
	groups := make(map[string][]*FixtureSymbol)
	// Seed each symbol from its default, then layer merge, then workspace overrides.
	for _, sym := range symbols {
		if sym.ChoiceGroupID != "" {
			groups[sym.ChoiceGroupID] = append(groups[sym.ChoiceGroupID], sym)
		}
	}

	// Pick one winner per choice group, prioritizing explicit overrides.
	for _, members := range groups {
		winner := ""
		for _, ovName := range slices.Backward(overrideOrder) {
			if overrides[ovName] != "y" {
				continue
			}
			for _, m := range members {
				if m.Name == ovName {
					winner = m.Name
					break
				}
			}
			if winner != "" {
				break
			}
		}
		if winner == "" {
			for _, m := range members {
				if values[m.Name] == "y" {
					winner = m.Name
					break
				}
			}
		}
		if winner == "" && len(members) > 0 {
			winner = members[0].Name
		}

		for _, m := range members {
			if m.Name == winner {
				values[m.Name] = "y"
			} else if values[m.Name] != "n" {
				values[m.Name] = "n"
				if _, isOv := overrides[m.Name]; !isOv {
					origins[m.Name] = ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE
					sourceLayers[m.Name] = "workspace-override"
				}
			}
		}
	}
}

// buildFixtureMenus builds a deterministic collapsible MenuNode tree from
// symbol MenuPath breadcrumbs and ChoiceGroupIDs.
func buildFixtureMenus(symbols []*FixtureSymbol, entries []*SymbolEntry) []*MenuNode {
	// Index resolved entries by symbol name for visibility lookup.
	entryByName := indexEntries(entries)
	nodeByID := make(map[string]*MenuNode)
	var nodes []*MenuNode

	// ensureMenu creates missing MenuNode ancestors for pathParts and returns the leaf ID.
	ensureMenu := func(pathParts []string) string {
		parentID := ""
		for i := range len(pathParts) {
			id := "menu:" + strings.Join(pathParts[:i+1], "/")
			if _, exists := nodeByID[id]; !exists {
				node := &MenuNode{
					Id:       id,
					ParentId: parentID,
					Title:    pathParts[i],
					IsMenu:   true,
					Visible:  true,
					MenuPath: slices.Clone(pathParts[:i+1]),
				}
				nodeByID[id] = node
				nodes = append(nodes, node)
				if parentID != "" {
					nodeByID[parentID].ChildIds = append(nodeByID[parentID].ChildIds, id)
				}
			}
			parentID = id
		}
		return parentID
	}

	// Create submenu, choice, and symbol nodes in catalog traversal order.
	// Seed each symbol from its default, then layer merge, then workspace overrides.
	for _, sym := range symbols {
		parentID := ensureMenu(sym.MenuPath)
		if sym.ChoiceGroupID != "" {
			choiceID := "choice:" + sym.ChoiceGroupID
			if _, exists := nodeByID[choiceID]; !exists {
				title := sym.ChoiceGroupID
				if len(sym.MenuPath) > 0 {
					title = sym.MenuPath[len(sym.MenuPath)-1]
				}
				choiceNode := &MenuNode{
					Id:       choiceID,
					ParentId: parentID,
					Title:    title,
					IsChoice: true,
					Visible:  true,
					MenuPath: slices.Clone(sym.MenuPath),
				}
				nodeByID[choiceID] = choiceNode
				nodes = append(nodes, choiceNode)
				if parentID != "" {
					nodeByID[parentID].ChildIds = append(nodeByID[parentID].ChildIds, choiceID)
				}
			}
			parentID = choiceID
		}

		symID := "sym:" + sym.Name
		visible := true
		if entry := entryByName[sym.Name]; entry != nil {
			visible = entry.Visible
		}
		symNode := &MenuNode{
			Id:         symID,
			ParentId:   parentID,
			Title:      sym.Prompt,
			SymbolName: sym.Name,
			Visible:    visible,
			MenuPath:   slices.Clone(sym.MenuPath),
			SourceFile: sym.SourceFile,
			SourceLine: sym.SourceLine,
		}
		nodeByID[symID] = symNode
		nodes = append(nodes, symNode)
		if parentID != "" {
			nodeByID[parentID].ChildIds = append(nodeByID[parentID].ChildIds, symID)
		}
	}
	return nodes
}

// defaultForSymbol returns the baseline default string for sym.
func defaultForSymbol(sym *FixtureSymbol) string {
	if sym.DefaultValue != "" {
		return sym.DefaultValue
	}
	switch sym.Type {
	case SymbolType_SYMBOL_TYPE_BOOL, SymbolType_SYMBOL_TYPE_TRISTATE:
		return "n"
	case SymbolType_SYMBOL_TYPE_INT:
		return "0"
	case SymbolType_SYMBOL_TYPE_HEX:
		return "0x0"
	default:
		return "\"\""
	}
}

// validateSymbolValue checks whether value is syntactically and domain-valid for sym.
func validateSymbolValue(sym *FixtureSymbol, value string) string {
	// Validate value according to the symbol's Kconfig type and optional range.
	switch sym.Type {
	case SymbolType_SYMBOL_TYPE_BOOL:
		if value != "y" && value != "n" {
			return "boolean symbol " + sym.Name + " only accepts y or n, got " + value
		}
	case SymbolType_SYMBOL_TYPE_TRISTATE:
		if value != "y" && value != "m" && value != "n" {
			return "tristate symbol " + sym.Name + " only accepts y, m, or n, got " + value
		}
	case SymbolType_SYMBOL_TYPE_INT:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "integer symbol " + sym.Name + " requires a base-10 integer, got " + value
		}
		if sym.HasRange && (n < sym.RangeMin || n > sym.RangeMax) {
			return "integer symbol " + sym.Name + " value " + value + " is outside allowed range [" +
				strconv.FormatInt(sym.RangeMin, 10) + ", " +
				strconv.FormatInt(sym.RangeMax, 10) + "]"
		}
	case SymbolType_SYMBOL_TYPE_HEX:
		trimmed := strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
		if trimmed == "" {
			return "hex symbol " + sym.Name + " requires a hexadecimal value, got " + value
		}
		if _, err := strconv.ParseUint(trimmed, 16, 64); err != nil {
			return "hex symbol " + sym.Name + " requires a hexadecimal value, got " + value
		}
	}
	return ""
}

// computeAllowedValues computes legal Kconfig values under depTri and selectedTri.
func computeAllowedValues(
	sym *FixtureSymbol,
	depTri int,
	selectedTri int,
	modulesEnabled bool,
) []string {
	// Non-boolean/tristate symbols accept typed literals rather than an enum list.
	if sym.Type != SymbolType_SYMBOL_TYPE_BOOL && sym.Type != SymbolType_SYMBOL_TYPE_TRISTATE {
		return nil
	}

	// Handle boolean symbols.
	if sym.Type == SymbolType_SYMBOL_TYPE_BOOL {
		if selectedTri > 0 {
			return []string{"y"}
		}
		if depTri == 0 {
			return []string{"n"}
		}
		return []string{"n", "y"}
	}

	// Handle tristate symbols bounded by selectedTri and depTri.
	if depTri == 0 && selectedTri == 0 {
		return []string{"n"}
	}
	lower := selectedTri
	upper := max(depTri, selectedTri)
	var allowed []string
	if lower == 0 {
		allowed = append(allowed, "n")
	}
	if modulesEnabled && lower <= 1 && upper >= 1 {
		allowed = append(allowed, "m")
	}
	if upper >= 2 || (!modulesEnabled && lower >= 1) {
		allowed = append(allowed, "y")
	}
	return allowed
}

// exprParser parses and evaluates Kconfig depends_on expressions with &&, ||,
// !, parentheses, and =/!= comparisons.
type exprParser struct {
	// tokens holds the lexical tokens of the expression.
	tokens []string
	// pos is the current cursor index in tokens.
	pos int
	// values holds the current effective symbol values.
	values map[string]string
}

// evalDependsExpr evaluates a Kconfig depends_on expression into tristate 0/1/2.
func evalDependsExpr(expr string, values map[string]string) int {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return 2
	}
	p := &exprParser{
		tokens: tokenizeExpr(trimmed),
		values: values,
	}
	return p.parseOr()
}

// parseOr evaluates "||" expressions (tristate maximum).
func (p *exprParser) parseOr() int {
	left := p.parseAnd()
	for p.pos < len(p.tokens) && p.tokens[p.pos] == "||" {
		p.pos++
		right := p.parseAnd()
		left = max(left, right)
	}
	return left
}

// parseAnd evaluates "&&" expressions (tristate minimum).
func (p *exprParser) parseAnd() int {
	left := p.parseUnary()
	for p.pos < len(p.tokens) && p.tokens[p.pos] == "&&" {
		p.pos++
		right := p.parseUnary()
		left = min(left, right)
	}
	return left
}

// parseUnary evaluates "!" negation expressions.
func (p *exprParser) parseUnary() int {
	if p.pos < len(p.tokens) && p.tokens[p.pos] == "!" {
		p.pos++
		return 2 - p.parseUnary()
	}
	return p.parsePrimary()
}

// parsePrimary evaluates parenthesized expressions, comparisons, and atoms.
func (p *exprParser) parsePrimary() int {
	// Guard against unexpected end of token stream.
	if p.pos >= len(p.tokens) {
		return 0
	}

	// Evaluate parenthesized sub-expressions.
	tok := p.tokens[p.pos]
	if tok == "(" {
		p.pos++
		val := p.parseOr()
		if p.pos < len(p.tokens) && p.tokens[p.pos] == ")" {
			p.pos++
		}
		return val
	}

	// Evaluate symbol or literal comparisons (= or !=) and bare symbols.
	p.pos++
	if p.pos+1 < len(p.tokens) && (p.tokens[p.pos] == "=" || p.tokens[p.pos] == "!=") {
		op := p.tokens[p.pos]
		rhs := p.tokens[p.pos+1]
		p.pos += 2
		lhsVal := resolveAtomValue(tok, p.values)
		rhsVal := resolveAtomValue(rhs, p.values)
		eq := lhsVal == rhsVal
		if op == "=" {
			if eq {
				return 2
			}
			return 0
		}
		if !eq {
			return 2
		}
		return 0
	}

	return valueToTristate(resolveAtomValue(tok, p.values))
}

// tokenizeExpr splits a Kconfig expression into operators, parens, and identifiers.
func tokenizeExpr(expr string) []string {
	// Scan character-by-character to emit multi-char operators and identifier tokens.
	var tokens []string
	i := 0
	for i < len(expr) {
		ch := expr[i]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++
			continue
		}
		if i+1 < len(expr) {
			two := expr[i : i+2]
			if two == "&&" || two == "||" || two == "!=" {
				tokens = append(tokens, two)
				i += 2
				continue
			}
		}
		if ch == '!' || ch == '=' || ch == '(' || ch == ')' {
			tokens = append(tokens, string(ch))
			i++
			continue
		}
		start := i
		for i < len(expr) {
			c := expr[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' ||
				c == '&' || c == '|' || c == '!' || c == '=' || c == '(' || c == ')' {
				break
			}
			i++
		}
		tokens = append(tokens, expr[start:i])
	}
	return tokens
}

// extractPrerequisites derives actionable Prerequisite records from a blocking
// Kconfig depends_on expression.
func extractPrerequisites(
	expr string,
	values map[string]string,
	symByName map[string]*FixtureSymbol,
) []*Prerequisite {
	// Walk tokens to identify referenced symbols and infer their required values.
	tokens := tokenizeExpr(expr)
	seen := make(map[string]bool)
	var prereqs []*Prerequisite

	// Inspect each identifier token for preceding negation or following comparison.
	for i := range len(tokens) {
		tok := tokens[i]
		if tok == "&&" || tok == "||" || tok == "!" || tok == "=" || tok == "!=" || tok == "(" || tok == ")" {
			continue
		}
		if tok == "y" || tok == "m" || tok == "n" || seen[tok] {
			continue
		}

		// Determine required value from preceding negation or following comparison.
		negated := i > 0 && tokens[i-1] == "!"
		requiredVal := "y"
		if negated {
			requiredVal = "n"
		}
		if i+2 < len(tokens) && tokens[i+1] == "=" {
			requiredVal = tokens[i+2]
		} else if i+2 < len(tokens) && tokens[i+1] == "!=" && tokens[i+2] == "n" {
			requiredVal = "y"
		}

		seen[tok] = true
		curVal := values[tok]
		if curVal == "" {
			curVal = "n"
		}
		satisfied := curVal == requiredVal
		if requiredVal == "y" && curVal == "m" && !negated {
			satisfied = true
		}
		prompt := ""
		if sym, ok := symByName[tok]; ok {
			prompt = sym.Prompt
		}
		prereqs = append(prereqs, &Prerequisite{
			SymbolName:    tok,
			CurrentValue:  curVal,
			RequiredValue: requiredVal,
			Satisfied:     satisfied,
			Prompt:        prompt,
		})
	}
	return prereqs
}

// resolveAtomValue returns the effective value for a symbol or literal token.
func resolveAtomValue(tok string, values map[string]string) string {
	if tok == "y" || tok == "m" || tok == "n" {
		return tok
	}
	if v, ok := values[tok]; ok {
		return v
	}
	return "n"
}

// valueToTristate converts a Kconfig value string to its 0/1/2 tristate level.
func valueToTristate(val string) int {
	switch val {
	case "y":
		return 2
	case "m":
		return 1
	case "", "n", "\"\"":
		return 0
	default:
		return 2
	}
}

// tristateToValue converts a 0/1/2 tristate level to "n", "m", or "y".
func tristateToValue(v int) string {
	switch {
	case v >= 2:
		return "y"
	case v == 1:
		return "m"
	default:
		return "n"
	}
}

// indexEntries builds a name-to-entry lookup map.
func indexEntries(entries []*SymbolEntry) map[string]*SymbolEntry {
	out := make(map[string]*SymbolEntry, len(entries))
	for _, entry := range entries {
		out[entry.Name] = entry
	}
	return out
}

// shouldIncludeChangedSymbol reports whether entry belongs in ChangedSymbols.
func shouldIncludeChangedSymbol(entry *SymbolEntry, wasRequested bool) bool {
	switch {
	case entry.ChangedFromBaseline:
		return true
	case wasRequested:
		return true
	case entry.Blocked:
		return true
	case entry.Shadowed:
		return true
	default:
		return false
	}
}

// symbolEntryChanged reports whether a symbol's effective value, visibility,
// allowed values, or blocked state changed relative to baseline.
func symbolEntryChanged(base, cur *SymbolEntry) bool {
	if base.EffectiveValue != cur.EffectiveValue {
		return true
	}
	if base.Visible != cur.Visible || base.Blocked != cur.Blocked || base.Changeable != cur.Changeable {
		return true
	}
	return !slices.Equal(base.AllowedValues, cur.AllowedValues)
}

// _ is a type assertion
var _ Engine = (*FixtureEngine)(nil)
