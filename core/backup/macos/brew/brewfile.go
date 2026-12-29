package backup_macos_brew

import (
	"strconv"
	"strings"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// EntryKind identifies the Homebrew Bundle directive on a Brewfile line.
type EntryKind string

const (
	// KindTap represents a Homebrew tap directive.
	KindTap EntryKind = "tap"
	// KindBrew represents a Homebrew formula directive.
	KindBrew EntryKind = "brew"
	// KindCask represents a Homebrew cask directive.
	KindCask EntryKind = "cask"
	// KindMas represents a Mac App Store app directive.
	KindMas EntryKind = "mas"
	// KindVSCode represents a VS Code extension directive.
	KindVSCode EntryKind = "vscode"
	// KindGo represents a Go package directive.
	KindGo EntryKind = "go"
	// KindCargo represents a Cargo crate directive.
	KindCargo EntryKind = "cargo"
	// KindUV represents a uv tool directive.
	KindUV EntryKind = "uv"
	// KindNPM represents a global npm package directive.
	KindNPM EntryKind = "npm"
	// KindWhalebrew represents a Whalebrew image directive.
	KindWhalebrew EntryKind = "whalebrew"
	// KindFlatpak represents a Flatpak package directive.
	KindFlatpak EntryKind = "flatpak"
	// KindKrew represents a kubectl krew plugin directive.
	KindKrew EntryKind = "krew"
	// KindWinget represents a WinGet package directive.
	KindWinget EntryKind = "winget"
	// KindCaskArgs represents a global cask_args directive.
	KindCaskArgs EntryKind = "cask_args"
)

// entryKey uniquely identifies a Brewfile entry for duplicate checks.
type entryKey struct {
	// kind is the Brewfile directive kind.
	kind EntryKind
	// name is the entry package or tap name.
	name string
}

// Entry represents one parsed directive line from a Brewfile.
type Entry struct {
	// Line is the 1-based line number in the Brewfile source.
	Line int
	// Kind is the Homebrew Bundle directive type.
	Kind EntryKind
	// Name is the primary quoted target name, or empty for cask_args.
	Name string
	// MasID is the numeric Mac App Store identifier for mas directives.
	MasID int64
	// Options holds the remaining argument text after Name, if any.
	Options string
	// Description holds any immediately preceding comment lines.
	Description string
	// RawLine holds the original untrimmed line text without trailing newline.
	RawLine string
}

// ParseBrewfile parses and validates a Brewfile without executing Homebrew.
func ParseBrewfile(raw string) (*Document, error) {
	// Initialize the document digest and duplicate tracking state.
	doc := &Document{
		SHA256: backup_macos.DigestSHA256Hex([]byte(raw)),
	}
	seen := make(map[entryKey]int)
	var pendingComments []string
	lineNum := 0

	// Walk every line, tracking comments and validating each directive.
	for line := range strings.Lines(raw) {
		lineNum++
		trimmedRaw := strings.TrimRight(line, "\r\n")
		trimmed := strings.TrimSpace(trimmedRaw)
		if trimmed == "" {
			pendingComments = pendingComments[:0]
			continue
		}
		if after, ok := strings.CutPrefix(trimmed, "#"); ok {
			commentText := strings.TrimSpace(after)
			pendingComments = append(pendingComments, commentText)
			continue
		}

		// Parse the directive line and attach accumulated description comments.
		entry, err := parseBrewfileLine(lineNum, trimmedRaw, trimmed)
		if err != nil {
			return nil, err
		}
		if len(pendingComments) > 0 {
			entry.Description = strings.Join(pendingComments, "\n")
			pendingComments = pendingComments[:0]
		}

		// Record duplicate entries as non-fatal parse issues.
		if entry.Kind != KindCaskArgs {
			key := entryKey{kind: entry.Kind, name: entry.Name}
			if firstLine, exists := seen[key]; exists {
				doc.Issues = append(doc.Issues, ParseIssue{
					Line:    lineNum,
					Message: "duplicate " + string(entry.Kind) + " entry " + strconv.Quote(entry.Name) + " (first seen on line " + strconv.Itoa(firstLine) + ")",
				})
			} else {
				seen[key] = lineNum
			}
		}
		doc.Entries = append(doc.Entries, entry)
	}

	return doc, nil
}

// FilterBrewfile returns a Brewfile with entries matching dropKinds removed.
func FilterBrewfile(raw string, dropKinds map[EntryKind]bool) string {
	// Fast-path when no kinds are dropped.
	if len(dropKinds) == 0 {
		return raw
	}

	// Buffer comment runs so comments attached to dropped entries drop with them.
	var out strings.Builder
	var pendingComments []string
	for line := range strings.Lines(raw) {
		trimmedRaw := strings.TrimRight(line, "\r\n")
		trimmed := strings.TrimSpace(trimmedRaw)
		if trimmed == "" {
			for _, comment := range pendingComments {
				out.WriteString(comment)
			}
			pendingComments = pendingComments[:0]
			out.WriteString(line)
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			pendingComments = append(pendingComments, line)
			continue
		}

		// Drop the directive and its description block when its kind is excluded.
		kind, ok := parseBrewfileKindToken(trimmed)
		if ok && dropKinds[kind] {
			pendingComments = pendingComments[:0]
			continue
		}
		for _, comment := range pendingComments {
			out.WriteString(comment)
		}
		pendingComments = pendingComments[:0]
		out.WriteString(line)
	}

	// Preserve any trailing comment lines at the end of the file.
	for _, comment := range pendingComments {
		out.WriteString(comment)
	}
	return out.String()
}

// parseBrewfileLine validates and parses one non-empty, non-comment Brewfile line.
func parseBrewfileLine(lineNum int, rawLine string, trimmed string) (Entry, error) {
	// Strip any inline comment outside quoted strings before splitting fields.
	clean, err := stripBrewfileInlineComment(trimmed)
	if err != nil {
		return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: %v", lineNum, err)
	}

	// Split the leading directive keyword from its argument list.
	kindToken, rest, found := splitBrewfileDirective(clean)
	if !found {
		return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: missing arguments for directive %q", lineNum, clean)
	}
	kind, validKind := brewfileKindFromToken(kindToken)
	if !validKind {
		return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: unknown directive %q", lineNum, kindToken)
	}

	// Verify balanced quotes, braces, brackets, and parentheses in the arguments.
	if err := validateBalancedDelimiters(rest); err != nil {
		return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: %v", lineNum, err)
	}

	// Handle cask_args which carries keyword options without a package name.
	if kind == KindCaskArgs {
		return Entry{
			Line:    lineNum,
			Kind:    kind,
			Options: rest,
			RawLine: rawLine,
		}, nil
	}

	// Extract the primary quoted target name and optional trailing options.
	name, afterName, err := parseQuotedToken(rest)
	if err != nil || name == "" {
		return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: directive %q requires a non-empty quoted name", lineNum, kind)
	}
	options := strings.TrimSpace(afterName)
	if options != "" {
		if !strings.HasPrefix(options, ",") {
			return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: expected comma before options %q", lineNum, options)
		}
		options = strings.TrimSpace(strings.TrimPrefix(options, ","))
		if options == "" {
			return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: trailing comma with no options", lineNum)
		}
	}

	// Require a positive numeric id option on Mac App Store directives.
	var masID int64
	if kind == KindMas {
		masID, err = parseMasIDOption(options)
		if err != nil {
			return Entry{}, errors.Wrapf(backup_macos.ErrInvalidBrewfile, "line %d: %v", lineNum, err)
		}
	}

	return Entry{
		Line:    lineNum,
		Kind:    kind,
		Name:    name,
		MasID:   masID,
		Options: options,
		RawLine: rawLine,
	}, nil
}

// parseBrewfileKindToken extracts the directive kind from a trimmed line.
func parseBrewfileKindToken(trimmed string) (EntryKind, bool) {
	token, _, ok := splitBrewfileDirective(trimmed)
	if !ok {
		return "", false
	}
	return brewfileKindFromToken(token)
}

// splitBrewfileDirective splits the leading keyword from its whitespace-separated arguments.
func splitBrewfileDirective(line string) (string, string, bool) {
	// Split on the first horizontal whitespace and require non-empty trailing arguments.
	idx := strings.IndexAny(line, " \t")
	if idx <= 0 {
		return "", "", false
	}
	token := line[:idx]
	rest := strings.TrimSpace(line[idx+1:])
	if rest == "" {
		return "", "", false
	}
	return token, rest, true
}

// brewfileKindFromToken maps a Brewfile directive keyword to its typed constant.
func brewfileKindFromToken(token string) (EntryKind, bool) {
	switch EntryKind(token) {
	case KindTap,
		KindBrew,
		KindCask,
		KindMas,
		KindVSCode,
		KindGo,
		KindCargo,
		KindUV,
		KindNPM,
		KindWhalebrew,
		KindFlatpak,
		KindKrew,
		KindWinget,
		KindCaskArgs:
		return EntryKind(token), true
	default:
		return "", false
	}
}

// stripBrewfileInlineComment removes trailing # comments outside quotes and checks quotes.
func stripBrewfileInlineComment(line string) (string, error) {
	// Scan bytes while tracking quote delimiters and escape sequences.
	var quote byte
	escaped := false
	for i := range len(line) {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == '#' {
			return strings.TrimSpace(line[:i]), nil
		}
	}

	// Reject lines whose quoted string is never closed.
	if quote != 0 {
		return "", errors.New("unterminated quoted string")
	}
	return line, nil
}

// validateBalancedDelimiters checks that (), [], and {} balance outside quoted strings.
func validateBalancedDelimiters(s string) error {
	// Track open delimiter stack while skipping escaped or quoted bytes.
	var stack []byte
	var quote byte
	escaped := false
	for i := range len(s) {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '(', '[', '{':
			stack = append(stack, ch)
		case ')':
			if len(stack) == 0 || stack[len(stack)-1] != '(' {
				return errors.New("unmatched )")
			}
			stack = stack[:len(stack)-1]
		case ']':
			if len(stack) == 0 || stack[len(stack)-1] != '[' {
				return errors.New("unmatched ]")
			}
			stack = stack[:len(stack)-1]
		case '}':
			if len(stack) == 0 || stack[len(stack)-1] != '{' {
				return errors.New("unmatched }")
			}
			stack = stack[:len(stack)-1]
		}
	}

	// Fail when any string or grouping delimiter remains open at end of line.
	if quote != 0 {
		return errors.New("unterminated quoted string")
	}
	if len(stack) > 0 {
		return errors.New("unclosed delimiter in options")
	}
	return nil
}

// parseQuotedToken parses a leading single- or double-quoted string and returns the remainder.
func parseQuotedToken(s string) (string, string, error) {
	// Require a leading single or double quote.
	if len(s) < 2 || (s[0] != '"' && s[0] != '\'') {
		return "", "", errors.New("expected quoted string")
	}
	quote := s[0]

	// Decode characters until the matching closing quote.
	var out strings.Builder
	escaped := false
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if escaped {
			out.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote == '"' {
			escaped = true
			continue
		}
		if ch == quote {
			return out.String(), s[i+1:], nil
		}
		out.WriteByte(ch)
	}

	return "", "", errors.New("unterminated quoted string")
}

// parseMasIDOption extracts the required positive numeric id from a mas entry options clause.
func parseMasIDOption(options string) (int64, error) {
	// Locate the id: key in the comma-separated options list.
	for part := range strings.SplitSeq(options, ",") {
		part = strings.TrimSpace(part)
		if after, ok := strings.CutPrefix(part, "id:"); ok {
			valStr := strings.TrimSpace(after)
			idVal, err := strconv.ParseInt(valStr, 10, 64)
			if err != nil || idVal <= 0 {
				return 0, errors.Errorf("invalid mas id %q", valStr)
			}
			return idVal, nil
		}
	}

	return 0, errors.New("mas directive missing positive id option")
}
