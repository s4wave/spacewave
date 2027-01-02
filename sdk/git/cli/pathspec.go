//go:build !js

package git_cli

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// pathspec selects files of the checkout. An empty one selects every file.
//
// A command can name thousands of files, and matches runs for every file of the
// checkout, so it looks a name up rather than comparing it with each item.
type pathspec struct {
	// items are the arguments, in the order given.
	items []pathItem
	// named holds the path of every item. The top is the empty path.
	named map[string]struct{}
	// above holds every directory with a named path beneath it.
	above map[string]struct{}
	// patterns are the patterns of the wildcard items.
	patterns []*regexp.Regexp
}

// newPathspec returns the pathspec of the items.
func newPathspec(items []pathItem) pathspec {
	spec := pathspec{items: items, named: make(map[string]struct{}, len(items)), above: make(map[string]struct{})}
	for _, item := range items {
		spec.named[item.path] = struct{}{}
		for dir := range parents(item.path) {
			spec.above[dir] = struct{}{}
		}
		if item.pattern != nil {
			spec.patterns = append(spec.patterns, item.pattern)
		}
	}
	return spec
}

// pathItem is one argument of a pathspec.
type pathItem struct {
	// arg is the argument as given.
	arg string
	// path is the file or directory it names, relative to the top. It is empty
	// for the top.
	path string
	// pattern matches the paths of a wildcard, and is nil otherwise.
	pattern *regexp.Regexp
}

// parsePaths parses the path arguments of a command.
func (c *command) parsePaths(args []string) (pathspec, error) {
	items := make([]pathItem, 0, len(args))
	for _, arg := range args {
		// Resolve the argument against the working directory or the top.
		if arg == "" {
			return pathspec{}, fatalf("empty string is not a valid pathspec")
		}
		name, fromTop := strings.CutPrefix(arg, ":/")
		if !fromTop && strings.HasPrefix(arg, ":") {
			return pathspec{}, unsupportedError("pathspec " + arg)
		}
		switch {
		case fromTop:
			name = path.Clean("/" + name)[1:]
		case filepath.IsAbs(name):
			rel, err := filepath.Rel(c.co.root, filepath.Clean(name))
			if err != nil {
				return pathspec{}, err
			}
			name = filepath.ToSlash(rel)
		default:
			name = path.Join(c.co.prefix, name)
		}

		// Refuse a path outside the checkout.
		if name == ".." || strings.HasPrefix(name, "../") {
			return pathspec{}, fatalf("%s: '%s' is outside repository at '%s'", arg, arg, c.co.root)
		}
		if name == "." {
			name = ""
		}
		item := pathItem{arg: arg, path: name}
		if strings.ContainsAny(name, "*?[") {
			item.pattern = wildcard(name)
		}
		items = append(items, item)
	}
	return newPathspec(items), nil
}

// wildcard compiles a wildcard whose * also matches slashes, as in a Git
// pathspec. A pattern that is not valid matches only itself.
func wildcard(pattern string) *regexp.Regexp {
	// Translate each character.
	var expr strings.Builder
	expr.WriteString("^(?s:")
	for i := 0; i < len(pattern); i++ {
		switch ch := pattern[i]; ch {
		case '*':
			expr.WriteString(".*")
		case '?':
			expr.WriteString(".")
		case '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end < 1 {
				expr.WriteString("\\[")
				continue
			}
			class := strings.ReplaceAll(pattern[i+1:i+1+end], "\\", "\\\\")
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			expr.WriteString("[" + class + "]")
			i += end + 1
		case '\\':
			if i+1 < len(pattern) {
				i++
			}
			expr.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		default:
			expr.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}

	// Match a file, or a directory with everything beneath it.
	expr.WriteString(")(/.*)?$")
	re, err := regexp.Compile(expr.String())
	if err != nil {
		return regexp.MustCompile("^" + regexp.QuoteMeta(pattern) + "(/.*)?$")
	}
	return re
}

// matches reports whether the pathspec selects a file.
func (p pathspec) matches(name string) bool {
	// An empty pathspec, or one that names the top, selects every file.
	if _, top := p.named[""]; top || len(p.items) == 0 {
		return true
	}

	// Look for the file, or a directory it is in, among the named paths.
	if _, ok := p.named[name]; ok {
		return true
	}
	for dir := range parents(name) {
		if _, ok := p.named[dir]; ok {
			return true
		}
	}

	// Try the wildcards.
	return slices.ContainsFunc(p.patterns, func(re *regexp.Regexp) bool { return re.MatchString(name) })
}

// entersDir reports whether the pathspec can select a file beneath a directory.
func (p pathspec) entersDir(dir string) bool {
	return p.matches(dir) || p.insideDir(dir)
}

// insideDir reports whether an item names something beneath a directory.
func (p pathspec) insideDir(dir string) bool {
	_, ok := p.above[dir]
	return ok || len(p.patterns) != 0
}

// literals returns the paths that contain every selected file, or nil when the
// pathspec can select files anywhere.
func (p pathspec) literals() []string {
	names := make([]string, 0, len(p.items))
	for i := range p.items {
		if p.items[i].path == "" || p.items[i].pattern != nil {
			return nil
		}
		names = append(names, p.items[i].path)
	}
	return names
}
