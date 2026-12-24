//go:build !js

package git_cli

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// pathspec selects files of the checkout. An empty one selects every file.
type pathspec []pathItem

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
	var spec pathspec
	for _, arg := range args {
		// Resolve the argument against the working directory or the top.
		if arg == "" {
			return nil, fatalf("empty string is not a valid pathspec")
		}
		name, fromTop := strings.CutPrefix(arg, ":/")
		if !fromTop && strings.HasPrefix(arg, ":") {
			return nil, unsupportedError("pathspec " + arg)
		}
		switch {
		case fromTop:
			name = path.Clean("/" + name)[1:]
		case filepath.IsAbs(name):
			rel, err := filepath.Rel(c.co.root, filepath.Clean(name))
			if err != nil {
				return nil, err
			}
			name = filepath.ToSlash(rel)
		default:
			name = path.Join(c.co.prefix, name)
		}

		// Refuse a path outside the checkout.
		if name == ".." || strings.HasPrefix(name, "../") {
			return nil, fatalf("%s: '%s' is outside repository at '%s'", arg, arg, c.co.root)
		}
		if name == "." {
			name = ""
		}
		item := pathItem{arg: arg, path: name}
		if strings.ContainsAny(name, "*?[") {
			item.pattern = wildcard(name)
		}
		spec = append(spec, item)
	}
	return spec, nil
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

// matches reports whether the item selects a file.
func (i *pathItem) matches(name string) bool {
	if i.path == "" || name == i.path || strings.HasPrefix(name, i.path+"/") {
		return true
	}
	return i.pattern != nil && i.pattern.MatchString(name)
}

// matches reports whether the pathspec selects a file.
func (p pathspec) matches(name string) bool {
	for i := range p {
		if p[i].matches(name) {
			return true
		}
	}
	return len(p) == 0
}

// entersDir reports whether the pathspec can select a file beneath a directory.
func (p pathspec) entersDir(dir string) bool {
	return p.matches(dir) || p.insideDir(dir)
}

// insideDir reports whether an item names something beneath a directory.
func (p pathspec) insideDir(dir string) bool {
	for i := range p {
		if p[i].pattern != nil || strings.HasPrefix(p[i].path, dir+"/") {
			return true
		}
	}
	return false
}

// literals returns the paths that contain every selected file, or nil when the
// pathspec can select files anywhere.
func (p pathspec) literals() []string {
	names := make([]string, 0, len(p))
	for i := range p {
		if p[i].path == "" || p[i].pattern != nil {
			return nil
		}
		names = append(names, p[i].path)
	}
	return names
}
