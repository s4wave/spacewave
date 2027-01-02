package os_kconfig

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// parsedAssignment pairs a canonical Kconfig symbol name with its parsed record.
type parsedAssignment struct {
	// symbol is the canonical prefixed Kconfig symbol name.
	symbol string
	// record holds the parsed fragment assignment provenance record.
	record *AssignmentRecord
}

// ParseFragment parses Kconfig assignment lines from content for domain and
// returns the ordered AssignmentRecord slice with 1-based line numbers.
func ParseFragment(
	domain KconfigDomain,
	content string,
	layerName string,
	filePath string,
	origin ValueOrigin,
) ([]*AssignmentRecord, error) {
	// Parse all symbol assignments and validate the domain prefix.
	entries, err := parseFragmentEntries(domain, content, layerName, filePath, origin)
	if err != nil {
		return nil, err
	}

	// Project parsed entries to their protobuf AssignmentRecord slice.
	records := make([]*AssignmentRecord, len(entries))
	for i, entry := range entries {
		records[i] = entry.record
	}
	return records, nil
}

// FormatAssignment formats one Kconfig symbol assignment line, using the
// canonical "# NAME is not set" form when value is "n".
func FormatAssignment(name, value string) string {
	if value == "n" {
		return "# " + name + " is not set"
	}
	return name + "=" + value
}

// ValidateEdits refuses an edit of domain whose symbol name is malformed or whose
// value holds a line break, either of which would write another assignment into
// the override fragment.
func ValidateEdits(domain KconfigDomain, edits []*KconfigEdit) error {
	for _, edit := range edits {
		if edit == nil || (edit.GetDomain() != KconfigDomain_KCONFIG_DOMAIN_UNKNOWN && edit.GetDomain() != domain) {
			continue
		}
		name := CanonicalSymbolName(domain, edit.GetSymbolName())
		if name != "" && !isValidDomainSymbol(name, DomainPrefix(domain)) {
			return errors.Wrapf(ErrInvalidEdit, "malformed symbol name %q", name)
		}
		if strings.ContainsAny(edit.GetValue(), "\r\n") {
			return errors.Wrapf(ErrInvalidEdit, "value of %s contains a line break", name)
		}
	}
	return nil
}

// MergeFragments walks layers in SkiffOS merge order, tracks full per-symbol
// assignment provenance, marks shadowed assignments, emits shadowing warnings,
// and returns the effective map, assignment history, deterministic merged
// fragment text, and sorted diagnostics.
func MergeFragments(
	domain KconfigDomain,
	layers []*FragmentLayer,
) (map[string]string, map[string][]*AssignmentRecord, string, []*Diagnostic) {
	// Initialize provenance maps and diagnostic accumulator.
	effective := make(map[string]string)
	history := make(map[string][]*AssignmentRecord)
	var diagnostics []*Diagnostic

	// Walk each layer and fragment file in merge order.
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		for _, file := range layer.Files {
			entries, err := parseFragmentEntries(
				domain,
				file.Content,
				layer.Name,
				file.RelPath,
				layer.Origin,
			)
			if err != nil {
				diagnostics = append(diagnostics, &Diagnostic{
					Severity:  DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
					Code:      DiagnosticCode_DIAGNOSTIC_CODE_INVALID_VALUE,
					Domain:    domain,
					LayerName: layer.Name,
					Message:   err.Error(),
				})
				continue
			}

			for _, entry := range entries {
				sym := entry.symbol
				rec := entry.record

				// Mark any active prior assignments for this symbol as shadowed.
				for _, prev := range history[sym] {
					if prev.Shadowed {
						continue
					}
					prev.Shadowed = true
					prev.ShadowedByLayer = layer.Name
					diagnostics = append(diagnostics, &Diagnostic{
						Severity:   DiagnosticSeverity_DIAGNOSTIC_SEVERITY_WARNING,
						Code:       DiagnosticCode_DIAGNOSTIC_CODE_SHADOWED,
						Domain:     domain,
						SymbolName: sym,
						LayerName:  layer.Name,
						Message: sym + " assigned by " + prev.LayerName +
							" (" + prev.Value + ") was shadowed by " +
							layer.Name + " (" + rec.Value + ")",
					})
				}

				history[sym] = append(history[sym], rec)
				effective[sym] = rec.Value
			}
		}
	}

	// Render deterministic merged fragment text and sort diagnostics.
	mergedText := formatFragmentMap(effective)
	sortDiagnostics(diagnostics)
	return effective, history, mergedText, diagnostics
}

// BuildMinimalFragment combines existingFragment with explicit user edits,
// applying resets, retaining explicit disables, and omitting incidental
// defaults or inherited overrides that match baseline.
func BuildMinimalFragment(
	domain KconfigDomain,
	baseline map[string]string,
	effective map[string]string,
	edits []*KconfigEdit,
	existingFragment string,
) (string, string, map[string]string) {
	// Seed applied overrides from any previously saved workspace fragment.
	applied := make(map[string]string)
	explicit := make(map[string]bool)
	if existingFragment != "" {
		entries, err := parseFragmentEntries(
			domain,
			existingFragment,
			"workspace-override",
			"override",
			ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE,
		)
		if err == nil {
			for _, entry := range entries {
				applied[entry.symbol] = entry.record.Value
			}
		}
	}

	// Apply user edits in order, honoring resets and explicit disables.
	for _, edit := range edits {
		if edit == nil {
			continue
		}
		if edit.Domain != KconfigDomain_KCONFIG_DOMAIN_UNKNOWN && edit.Domain != domain {
			continue
		}
		sym := CanonicalSymbolName(domain, edit.SymbolName)
		if sym == "" {
			continue
		}
		if edit.Reset_ {
			delete(applied, sym)
			delete(explicit, sym)
			continue
		}
		applied[sym] = edit.Value
		explicit[sym] = true
	}

	// Prune inherited overrides that now match baseline without explicit re-override.
	for sym, val := range applied {
		if explicit[sym] || val == "n" {
			continue
		}
		if baseVal, ok := baseline[sym]; ok && baseVal == val {
			delete(applied, sym)
		}
	}

	// Format sorted minimal fragment text and compute its SHA-256 digest.
	minimalText := formatFragmentMap(applied)
	digest := DigestString(minimalText)
	return minimalText, digest, applied
}

// parseFragmentEntries parses Kconfig lines and keeps symbol names alongside records.
func parseFragmentEntries(
	domain KconfigDomain,
	content string,
	layerName string,
	filePath string,
	origin ValueOrigin,
) ([]parsedAssignment, error) {
	// Reject unknown domains before scanning lines.
	prefix := DomainPrefix(domain)
	if prefix == "" {
		return nil, ErrInvalidDomain
	}

	// Scan each line with 1-based line numbers, ignoring blanks and comments.
	var entries []parsedAssignment
	lines := strings.Split(content, "\n")
	for i, rawLine := range lines {
		lineNum := uint32(i + 1)
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if line == "" {
			continue
		}

		// Parse explicit disable lines of the form "# NAME is not set".
		if strings.HasPrefix(line, "#") {
			if sym, ok := parseNotSetLine(line, prefix); ok {
				entries = append(entries, parsedAssignment{
					symbol: sym,
					record: &AssignmentRecord{
						LayerName:       layerName,
						FilePath:        filePath,
						LineNumber:      lineNum,
						Origin:          origin,
						Value:           "n",
						ExplicitDisable: true,
					},
				})
			}
			continue
		}

		// Parse active assignment lines of the form "NAME=VALUE".
		sym, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, errors.Errorf(
				"kconfig: malformed fragment line %d in %s: %s",
				lineNum,
				filePath,
				line,
			)
		}
		sym = strings.TrimSpace(sym)
		if !isValidDomainSymbol(sym, prefix) {
			return nil, errors.Errorf(
				"kconfig: invalid symbol %q on line %d in %s",
				sym,
				lineNum,
				filePath,
			)
		}
		entries = append(entries, parsedAssignment{
			symbol: sym,
			record: &AssignmentRecord{
				LayerName:  layerName,
				FilePath:   filePath,
				LineNumber: lineNum,
				Origin:     origin,
				Value:      val,
			},
		})
	}
	return entries, nil
}

// parseNotSetLine extracts a valid domain symbol from "# NAME is not set".
func parseNotSetLine(line, prefix string) (string, bool) {
	if !strings.HasPrefix(line, "# ") || !strings.HasSuffix(line, " is not set") {
		return "", false
	}
	sym := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "# "), " is not set"))
	if !isValidDomainSymbol(sym, prefix) {
		return "", false
	}
	return sym, true
}

// isValidDomainSymbol reports whether sym starts with prefix and contains only
// Kconfig symbol identifier characters.
func isValidDomainSymbol(sym, prefix string) bool {
	if !strings.HasPrefix(sym, prefix) || len(sym) <= len(prefix) {
		return false
	}
	for i := range len(sym) {
		ch := sym[i]
		isUpper := ch >= 'A' && ch <= 'Z'
		isLower := ch >= 'a' && ch <= 'z'
		isDigit := ch >= '0' && ch <= '9'
		if !isUpper && !isLower && !isDigit && ch != '_' {
			return false
		}
	}
	return true
}

// formatFragmentMap renders symbol assignments in sorted deterministic order.
func formatFragmentMap(values map[string]string) string {
	// Return an empty string when there are no assignments to format.
	if len(values) == 0 {
		return ""
	}

	// Sort symbol keys and emit one formatted Kconfig line per entry.
	keys := slices.Sorted(maps.Keys(values))
	var b strings.Builder
	for _, sym := range keys {
		b.WriteString(FormatAssignment(sym, values[sym]))
		b.WriteByte('\n')
	}
	return b.String()
}

// sortDiagnostics sorts diagnostics deterministically by severity (highest
// first), symbol name, layer name, code, and message.
func sortDiagnostics(diags []*Diagnostic) {
	slices.SortStableFunc(diags, func(a, b *Diagnostic) int {
		// Order higher severity findings first, then break ties deterministically.
		if c := cmp.Compare(b.Severity, a.Severity); c != 0 {
			return c
		}
		if c := cmp.Compare(a.SymbolName, b.SymbolName); c != 0 {
			return c
		}
		if c := cmp.Compare(a.LayerName, b.LayerName); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Code, b.Code); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
}
