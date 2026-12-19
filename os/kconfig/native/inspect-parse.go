package os_kconfig_native

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// inspectedDepSymbol holds one dependency symbol entry emitted by kconfig_inspect.
type inspectedDepSymbol struct {
	// Name is the canonical prefixed dependency symbol name.
	Name string
	// Value is the dependency symbol's current effective value.
	Value string
	// Prompt is the dependency symbol's human-readable prompt text.
	Prompt string
}

// inspectedSymbol holds the parsed symbol entry and raw expression metadata
// emitted by kconfig_inspect.
type inspectedSymbol struct {
	// Entry is the protobuf SymbolEntry populated from kconfig_inspect output.
	Entry *os_kconfig.SymbolEntry
	// RevDepExpr is the formatted reverse-dependency (select) expression.
	RevDepExpr string
	// ImpliedExpr is the formatted imply expression.
	ImpliedExpr string
	// DepSymbols lists the dependency symbols referenced by depends_expr.
	DepSymbols []inspectedDepSymbol
}

// inspectedSnapshot holds the parsed menu hierarchy and symbol lookup tables
// from one kconfig_inspect JSON execution.
type inspectedSnapshot struct {
	// Catalog is the protobuf DomainCatalog built from the JSON payload.
	Catalog *os_kconfig.DomainCatalog
	// ByName indexes parsed symbols by canonical prefixed symbol name.
	ByName map[string]*inspectedSymbol
}

// parseInspectJSON parses kconfig_inspect JSON output using fastjson into a
// DomainCatalog and symbol lookup map for domain.
func parseInspectJSON(
	domain os_kconfig.KconfigDomain,
	sourcePin *os_kconfig.SourcePin,
	data []byte,
) (*inspectedSnapshot, error) {
	// Parse the JSON payload with fastjson without reflection.
	var parser fastjson.Parser
	root, err := parser.ParseBytes(data)
	if err != nil {
		return nil, errors.Wrap(err, "parse kconfig_inspect json")
	}

	// Parse the menu tree nodes in Kconfig traversal order.
	menus, err := parseInspectMenus(domain, root.GetArray("menus"))
	if err != nil {
		return nil, err
	}

	// Parse all symbols and index them by canonical prefixed symbol name.
	rawSymbols := root.GetArray("symbols")
	symbols := make([]*os_kconfig.SymbolEntry, 0, len(rawSymbols))
	byName := make(map[string]*inspectedSymbol, len(rawSymbols))
	for _, item := range rawSymbols {
		parsed := parseInspectSymbol(domain, item)
		if parsed == nil || parsed.Entry.GetName() == "" {
			continue
		}
		symbols = append(symbols, parsed.Entry)
		byName[parsed.Entry.GetName()] = parsed
	}

	// Compute SelectedBy edges from active symbols' selects lists.
	populateSelectedBy(byName)

	// Sort symbols deterministically and compute the canonical catalog digest.
	slices.SortFunc(symbols, func(a, b *os_kconfig.SymbolEntry) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})
	catalog := &os_kconfig.DomainCatalog{
		Domain:    domain,
		SourcePin: cloneSourcePin(sourcePin),
		Menus:     menus,
		Symbols:   symbols,
	}
	catalog.CatalogDigest = computeCatalogDigest(catalog)

	return &inspectedSnapshot{
		Catalog: catalog,
		ByName:  byName,
	}, nil
}

// parseInspectMenus converts fastjson menu objects into MenuNode protos.
func parseInspectMenus(domain os_kconfig.KconfigDomain, items []*fastjson.Value) ([]*os_kconfig.MenuNode, error) {
	// Convert each menu record while canonicalizing any attached symbol name.
	menus := make([]*os_kconfig.MenuNode, 0, len(items))
	for _, item := range items {
		if item == nil || item.Type() != fastjson.TypeObject {
			continue
		}
		symName := string(item.GetStringBytes("symbol_name"))
		if symName != "" {
			symName = os_kconfig.CanonicalSymbolName(domain, symName)
		}
		lineU32 := clampUint32(item.GetInt("source_line"))
		menus = append(menus, &os_kconfig.MenuNode{
			Id:         string(item.GetStringBytes("id")),
			ParentId:   string(item.GetStringBytes("parent_id")),
			Title:      string(item.GetStringBytes("title")),
			SymbolName: symName,
			IsMenu:     item.GetBool("is_menu"),
			IsChoice:   item.GetBool("is_choice"),
			IsComment:  item.GetBool("is_comment"),
			Visible:    item.GetBool("visible"),
			MenuPath:   parseJSONStringArray(item.GetArray("menu_path")),
			ChildIds:   parseJSONStringArray(item.GetArray("child_ids")),
			SourceFile: string(item.GetStringBytes("source_file")),
			SourceLine: lineU32,
		})
	}
	return menus, nil
}

// parseInspectSymbol converts one fastjson symbol object into an inspectedSymbol.
func parseInspectSymbol(domain os_kconfig.KconfigDomain, item *fastjson.Value) *inspectedSymbol {
	// Reject non-object entries or unnamed internal Kconfig symbols.
	if item == nil || item.Type() != fastjson.TypeObject {
		return nil
	}
	rawName := string(item.GetStringBytes("name"))
	canonicalName := os_kconfig.CanonicalSymbolName(domain, rawName)
	if canonicalName == "" {
		return nil
	}

	// Extract scalar fields and visibility flags.
	symType := parseSymbolType(string(item.GetStringBytes("type")))
	val := string(item.GetStringBytes("value"))
	visible := item.GetBool("visible")
	changeable := item.GetBool("changeable")

	// Extract Kconfig expressions and source line number.
	dependsExpr := strings.TrimSpace(string(item.GetStringBytes("depends_expr")))
	revDepExpr := strings.TrimSpace(string(item.GetStringBytes("rev_dep_expr")))
	impliedExpr := strings.TrimSpace(string(item.GetStringBytes("implied_expr")))
	lineU32 := clampUint32(item.GetInt("source_line"))

	// Canonicalize selects, implies, and dependency symbol references.
	selects := canonicalizeSymbolList(domain, parseJSONStringArray(item.GetArray("selects")))
	implies := canonicalizeSymbolList(domain, parseJSONStringArray(item.GetArray("implies")))
	depSyms := parseDepSymbols(domain, item.GetArray("dep_symbols"))
	prereqs := buildPrerequisites(domain, dependsExpr, depSyms)

	// Derive blocking status and blocking expression from visibility and dependencies.
	blocked, blockingExpr := deriveBlockingState(visible, changeable, dependsExpr, revDepExpr)

	// Build the protobuf SymbolEntry with baseline and effective values aligned.
	entry := &os_kconfig.SymbolEntry{
		Name:            canonicalName,
		Prompt:          string(item.GetStringBytes("prompt")),
		Type:            symType,
		Help:            string(item.GetStringBytes("help")),
		MenuPath:        parseJSONStringArray(item.GetArray("menu_path")),
		ChoiceGroupId:   string(item.GetStringBytes("choice_group_id")),
		SourceFile:      string(item.GetStringBytes("source_file")),
		SourceLine:      lineU32,
		EffectiveValue:  val,
		BaselineValue:   val,
		EffectiveOrigin: os_kconfig.ValueOrigin_VALUE_ORIGIN_DEFAULT,
		AllowedValues:   parseJSONStringArray(item.GetArray("allowed")),
		Visible:         visible,
		Changeable:      changeable,
		Blocked:         blocked,
		DependsExpr:     dependsExpr,
		BlockingExpr:    blockingExpr,
		Prerequisites:   prereqs,
		Selects:         selects,
		Implies:         implies,
		RangeMin:        item.GetInt64("range_min"),
		RangeMax:        item.GetInt64("range_max"),
		HasRange:        item.GetBool("has_range"),
	}

	return &inspectedSymbol{
		Entry:       entry,
		RevDepExpr:  revDepExpr,
		ImpliedExpr: impliedExpr,
		DepSymbols:  depSyms,
	}
}

// parseSymbolType maps a kconfig_inspect type string to SymbolType.
func parseSymbolType(raw string) os_kconfig.SymbolType {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "bool":
		return os_kconfig.SymbolType_SYMBOL_TYPE_BOOL
	case "tristate":
		return os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE
	case "string":
		return os_kconfig.SymbolType_SYMBOL_TYPE_STRING
	case "int":
		return os_kconfig.SymbolType_SYMBOL_TYPE_INT
	case "hex":
		return os_kconfig.SymbolType_SYMBOL_TYPE_HEX
	case "choice":
		return os_kconfig.SymbolType_SYMBOL_TYPE_CHOICE
	default:
		return os_kconfig.SymbolType_SYMBOL_TYPE_UNKNOWN
	}
}

// clampUint32 converts a positive int to uint32, returning zero for non-positive values.
func clampUint32(v int) uint32 {
	if v <= 0 {
		return 0
	}
	if uint64(v) > uint64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(v) // #nosec G115 -- bounds-checked into [1, math.MaxUint32]
}

// parseJSONStringArray extracts string elements from a fastjson array.
func parseJSONStringArray(arr []*fastjson.Value) []string {
	// Return early when the array is empty.
	if len(arr) == 0 {
		return nil
	}

	// Decode each string element into a Go string slice.
	out := make([]string, 0, len(arr))
	for _, elem := range arr {
		if elem == nil {
			continue
		}
		sb, err := elem.StringBytes()
		if err != nil {
			continue
		}
		out = append(out, string(sb))
	}
	return out
}

// canonicalizeSymbolList prefixes, deduplicates, and sorts symbol names for domain.
func canonicalizeSymbolList(domain os_kconfig.KconfigDomain, names []string) []string {
	// Collect unique canonical symbol names.
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(names))
	for _, raw := range names {
		canonical := os_kconfig.CanonicalSymbolName(domain, raw)
		if canonical != "" {
			seen[canonical] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// parseDepSymbols parses the dep_symbols JSON array into canonical dependency records.
func parseDepSymbols(domain os_kconfig.KconfigDomain, arr []*fastjson.Value) []inspectedDepSymbol {
	// Decode each dependency symbol object and skip empty names.
	if len(arr) == 0 {
		return nil
	}
	out := make([]inspectedDepSymbol, 0, len(arr))
	for _, item := range arr {
		if item == nil || item.Type() != fastjson.TypeObject {
			continue
		}
		name := os_kconfig.CanonicalSymbolName(domain, string(item.GetStringBytes("name")))
		if name == "" {
			continue
		}
		out = append(out, inspectedDepSymbol{
			Name:   name,
			Value:  string(item.GetStringBytes("value")),
			Prompt: string(item.GetStringBytes("prompt")),
		})
	}
	return out
}

// buildPrerequisites derives actionable Prerequisite protos from dependency symbols.
func buildPrerequisites(
	domain os_kconfig.KconfigDomain,
	dependsExpr string,
	deps []inspectedDepSymbol,
) []*os_kconfig.Prerequisite {
	// Return early when no dependency symbols were referenced.
	if len(deps) == 0 {
		return nil
	}

	// Evaluate each dependency symbol against simple positive or negated patterns.
	prereqs := make([]*os_kconfig.Prerequisite, 0, len(deps))
	for _, dep := range deps {
		unprefixed := os_kconfig.StripDomainPrefix(domain, dep.Name)
		negated := isNegatedInExpr(dependsExpr, unprefixed) || isNegatedInExpr(dependsExpr, dep.Name)
		required := "y"
		satisfied := dep.Value != "" && dep.Value != "n"
		if negated {
			required = "n"
			satisfied = dep.Value == "" || dep.Value == "n"
		}
		prereqs = append(prereqs, &os_kconfig.Prerequisite{
			SymbolName:    dep.Name,
			CurrentValue:  dep.Value,
			RequiredValue: required,
			Satisfied:     satisfied,
			Prompt:        dep.Prompt,
		})
	}

	// Sort prerequisites by symbol name for deterministic output.
	slices.SortFunc(prereqs, func(a, b *os_kconfig.Prerequisite) int {
		return cmp.Compare(a.GetSymbolName(), b.GetSymbolName())
	})
	return prereqs
}

// isNegatedInExpr reports whether expr contains a direct "!SYM" or "SYM=n" term.
func isNegatedInExpr(expr string, sym string) bool {
	if expr == "" || sym == "" {
		return false
	}
	return strings.Contains(expr, "!"+sym) || strings.Contains(expr, sym+"=n")
}

// deriveBlockingState computes whether a symbol is blocked and its blocking expression.
func deriveBlockingState(
	visible bool,
	changeable bool,
	dependsExpr string,
	revDepExpr string,
) (bool, string) {
	// Mark invisible symbols with unmet dependencies as blocked.
	if !visible && dependsExpr != "" {
		return true, dependsExpr
	}

	// Mark unchangeable symbols forced by reverse dependencies or unmet dependencies as blocked.
	if !changeable {
		if revDepExpr != "" {
			return true, revDepExpr
		}
		if dependsExpr != "" {
			return true, dependsExpr
		}
	}

	return false, ""
}

// populateSelectedBy fills SelectedBy on each target symbol from active selectors.
func populateSelectedBy(byName map[string]*inspectedSymbol) {
	// Collect active selectors for each selected target symbol.
	selectedBy := make(map[string]map[string]struct{})
	for name, sym := range byName {
		val := sym.Entry.GetEffectiveValue()
		if val != "y" && val != "m" {
			continue
		}
		for _, target := range sym.Entry.GetSelects() {
			if _, ok := byName[target]; !ok {
				continue
			}
			set := selectedBy[target]
			if set == nil {
				set = make(map[string]struct{})
				selectedBy[target] = set
			}
			set[name] = struct{}{}
		}
	}

	// Attach sorted SelectedBy slices to each target SymbolEntry.
	for target, selectors := range selectedBy {
		byName[target].Entry.SelectedBy = slices.Sorted(maps.Keys(selectors))
	}
}

// computeCatalogDigest computes a deterministic SHA-256 hex digest for catalog.
func computeCatalogDigest(catalog *os_kconfig.DomainCatalog) string {
	// Serialize domain header into a canonical builder.
	var sb strings.Builder
	sb.WriteString(catalog.GetDomain().String())
	sb.WriteByte('\n')

	// Hash source pin identity fields.
	pin := catalog.GetSourcePin()
	sb.WriteString(pin.GetSourceId() + "|" + pin.GetRevision() + "|" + pin.GetArch() + "|" + pin.GetTreeDigest() + "\n")

	// Hash each menu node's identity and structural attributes.
	for _, m := range catalog.GetMenus() {
		sb.WriteString("M:")
		sb.WriteString(m.GetId())
		sb.WriteByte('|')
		sb.WriteString(m.GetParentId())
		sb.WriteByte('|')
		sb.WriteString(m.GetTitle())
		sb.WriteByte('|')
		sb.WriteString(m.GetSymbolName())
		sb.WriteByte('|')
		sb.WriteString(strconv.FormatBool(m.GetVisible()))
		sb.WriteByte('\n')
	}

	// Hash each symbol's canonical metadata and baseline effective value.
	for _, s := range catalog.GetSymbols() {
		sb.WriteString("S:")
		sb.WriteString(s.GetName())
		sb.WriteByte('|')
		sb.WriteString(s.GetType().String())
		sb.WriteByte('|')
		sb.WriteString(s.GetEffectiveValue())
		sb.WriteByte('|')
		sb.WriteString(strconv.FormatBool(s.GetVisible()))
		sb.WriteByte('|')
		sb.WriteString(strconv.FormatBool(s.GetChangeable()))
		sb.WriteByte('|')
		sb.WriteString(strings.Join(s.GetAllowedValues(), ","))
		sb.WriteByte('|')
		sb.WriteString(s.GetDependsExpr())
		sb.WriteByte('\n')
	}

	return os_kconfig.DigestString(sb.String())
}

// cloneSourcePin returns a shallow copy of pin or nil when pin is nil.
func cloneSourcePin(pin *os_kconfig.SourcePin) *os_kconfig.SourcePin {
	if pin == nil {
		return nil
	}
	return &os_kconfig.SourcePin{
		SourceId:   pin.GetSourceId(),
		Revision:   pin.GetRevision(),
		Arch:       pin.GetArch(),
		TreeDigest: pin.GetTreeDigest(),
	}
}
