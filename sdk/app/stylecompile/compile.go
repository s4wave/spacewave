//go:build !js && !tinygo

// Package stylecompile compiles Tailwind utility classes found in a two-file
// Space app's view sources against Spacewave's carried theme using the linked
// pure-Go IsoJS engine, with zero network or filesystem access.
package stylecompile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/isojs/engine"
	"github.com/aperturerobotics/isojs/vm"
	"github.com/pkg/errors"
)

const (
	// maxCandidates bounds the number of unique candidate tokens compiled per build.
	maxCandidates = 16384
	// maxHeapBytes caps the IsoJS heap for one stylesheet compile at 128 MiB.
	maxHeapBytes uint64 = 128 << 20
	// compileTimeout bounds one stylesheet compile in IsoJS.
	compileTimeout = 10 * time.Second
	// compilerModulePath is the virtual ES module path for compiler.mjs.
	compilerModulePath = "/compiler.mjs"
)

//go:embed compiler.mjs meta.json
var compilerFS embed.FS

// compilerMeta describes the embedded Tailwind compiler version and theme digest.
type compilerMeta struct {
	// CompilerVersion records the embedded Tailwind compiler version.
	CompilerVersion string
	// ThemeDigest holds the digest of the embedded theme definition.
	ThemeDigest string
}

var (
	metaOnce   sync.Once
	cachedMeta compilerMeta

	scriptOnce   sync.Once
	cachedScript string
)

// loadMeta parses the embedded meta.json once using fastjson.
func loadMeta() compilerMeta {
	metaOnce.Do(func() {
		// Read and decode the compiler version and theme digest from meta.json.
		data, err := compilerFS.ReadFile("meta.json")
		if err != nil {
			panic("missing stylecompile meta.json: " + err.Error())
		}
		var p fastjson.Parser
		v, err := p.ParseBytes(data)
		if err != nil {
			panic("invalid stylecompile meta.json: " + err.Error())
		}
		cachedMeta = compilerMeta{
			CompilerVersion: string(v.GetStringBytes("compilerVersion")),
			ThemeDigest:     string(v.GetStringBytes("themeDigest")),
		}
	})
	return cachedMeta
}

// loadScript reads the embedded compiler.mjs bundle once.
func loadScript() string {
	scriptOnce.Do(func() {
		data, err := compilerFS.ReadFile("compiler.mjs")
		if err != nil {
			panic("missing stylecompile compiler.mjs: " + err.Error())
		}
		cachedScript = string(data)
	})
	return cachedScript
}

// CompilerVersion returns the embedded Tailwind compiler version string.
func CompilerVersion() string {
	return loadMeta().CompilerVersion
}

// ThemeDigest returns the SHA-256 hex digest of the carried Spacewave theme.
func ThemeDigest() string {
	return loadMeta().ThemeDigest
}

// ScopeAttrForManifest derives a deterministic CSS scope attribute for a plugin build.
func ScopeAttrForManifest(manifestID string) string {
	sum := sha256.Sum256([]byte(manifestID))
	return "data-sw-app-" + hex.EncodeToString(sum[:6])
}

// isValidScopeAttr checks that scopeAttr matches ^data-[a-z0-9-]+$ so it
// cannot break out of @scope ([scopeAttr]).
func isValidScopeAttr(scopeAttr string) bool {
	if !strings.HasPrefix(scopeAttr, "data-") || len(scopeAttr) <= len("data-") {
		return false
	}
	for i := len("data-"); i < len(scopeAttr); i++ {
		c := scopeAttr[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '-' {
			return false
		}
	}
	return true
}

// ExtractCandidates splits view source bytes into unique candidate class tokens,
// preserving balanced [...] and (...) groups for Tailwind v4 CSS variable
// shorthands and arbitrary CSS functions.
func ExtractCandidates(sources ...[]byte) []string {
	// Scan each source with bracket/paren nesting awareness up to maxCandidates.
	seen := make(map[string]struct{})
	for _, src := range sources {
		start := -1
		bracketDepth := 0
		parenDepth := 0
		for i, b := range src {
			if b == '[' {
				if start < 0 {
					start = i
				}
				bracketDepth++
				continue
			}
			if b == ']' && bracketDepth > 0 {
				bracketDepth--
				continue
			}
			if b == '(' && start >= 0 {
				parenDepth++
				continue
			}
			if b == ')' && parenDepth > 0 {
				parenDepth--
				continue
			}
			if isTokenSeparator(b, bracketDepth, parenDepth) {
				if start >= 0 {
					if len(seen) < maxCandidates {
						seen[string(src[start:i])] = struct{}{}
					}
					start = -1
					bracketDepth = 0
					parenDepth = 0
				}
				continue
			}
			if start < 0 {
				start = i
			}
		}
		if start >= 0 && len(seen) < maxCandidates {
			seen[string(src[start:])] = struct{}{}
		}
	}

	// Sort candidates so compiled output is deterministic across runs.
	out := make([]string, 0, len(seen))
	for tok := range seen {
		out = append(out, tok)
	}
	slices.Sort(out)
	return out
}

// isTokenSeparator reports whether b terminates a candidate token given current
// bracket and parenthesis nesting depth.
func isTokenSeparator(b byte, bracketDepth, parenDepth int) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', '<', '>', '{', '}', '=', ';':
		return true
	case '(', ')', ',':
		return bracketDepth == 0 && parenDepth == 0
	default:
		return false
	}
}

// AppendJSONString appends s as a valid RFC 8259 JSON string literal to dst.
func AppendJSONString(dst []byte, s string) []byte {
	// Quote and escape control bytes, quotes, backslashes, and invalid UTF-8.
	dst = append(dst, '"')
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch b {
			case '"':
				dst = append(dst, '\\', '"')
			case '\\':
				dst = append(dst, '\\', '\\')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				if b < 0x20 {
					const hexChars = "0123456789abcdef"
					dst = append(dst, '\\', 'u', '0', '0', hexChars[b>>4], hexChars[b&0x0f])
				} else {
					dst = append(dst, b)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, `\ufffd`...)
		} else {
			dst = append(dst, s[i:i+size]...)
		}
		i += size
	}
	return append(dst, '"')
}

// Compile runs the embedded Tailwind compiler in IsoJS over candidates
// and returns the scoped CSS text wrapped in @scope ([scopeAttr]).
func Compile(ctx context.Context, scopeAttr string, candidates []string) (string, error) {
	// Validate scopeAttr and bound the compilation deadline.
	if !isValidScopeAttr(scopeAttr) {
		return "", errors.Errorf("style scope attribute %q must match ^data-[a-z0-9-]+$", scopeAttr)
	}
	compileCtx, cancel := context.WithTimeout(ctx, compileTimeout)
	defer cancel()

	// Encode the compile request as strict RFC 8259 JSON.
	reqBytes := make([]byte, 0, 128+len(candidates)*16)
	reqBytes = append(reqBytes, `{"scopeAttr":`...)
	reqBytes = AppendJSONString(reqBytes, scopeAttr)
	reqBytes = append(reqBytes, `,"candidates":[`...)
	for i, c := range candidates {
		if i > 0 {
			reqBytes = append(reqBytes, ',')
		}
		reqBytes = AppendJSONString(reqBytes, c)
	}
	reqBytes = append(reqBytes, `]}`...)
	reqJSON := string(reqBytes)

	// Start a bounded IsoJS session with zero filesystem or network access.
	var stdout, stderr bytes.Buffer
	heapLimit := maxHeapBytes
	sess := engine.NewSessionWithConfig(engine.SessionConfig{
		Stdout:           &stdout,
		Stderr:           &stderr,
		DefineGlobalThis: true,
		Limits: vm.Limits{
			MaxHeapBytes:              &heapLimit,
			AllowCircular:             true,
			AllowFunctionConstructors: true,
		},
		ModuleResolver: func(_, specifier string) (engine.ModuleSource, error) {
			if specifier == compilerModulePath {
				return engine.ModuleSource{ID: compilerModulePath, Source: loadScript()}, nil
			}
			return engine.ModuleSource{}, errors.Errorf("unsupported module import %q", specifier)
		},
	})
	defer sess.Interrupt()

	// Provide globalThis.std.in.readAsString for the JSON compile request.
	v := sess.VM()
	stdID := v.NewObject()
	inID := v.NewObject()
	v.Method(inID, "readAsString", 0, func(m *vm.Vm, _ vm.Value, _ []vm.Value, _ vm.Id) (vm.Value, error) {
		return m.StrVal(reqJSON), nil
	})
	v.Define(stdID, v.Atoms.Intern("in"), vm.ObjValue(inID))

	// Provide globalThis.std.out.{puts, flush} and attach std to the global scope.
	outID := v.NewObject()
	v.Method(outID, "puts", 1, func(m *vm.Vm, _ vm.Value, args []vm.Value, _ vm.Id) (vm.Value, error) {
		s, err := m.ToString(vm.Arg(args, 0))
		if err != nil {
			return vm.UndefValue(), err
		}
		stdout.WriteString(s)
		return vm.UndefValue(), nil
	})
	v.Method(outID, "flush", 0, func(_ *vm.Vm, _ vm.Value, _ []vm.Value, _ vm.Id) (vm.Value, error) {
		return vm.UndefValue(), nil
	})
	v.Define(stdID, v.Atoms.Intern("out"), vm.ObjValue(outID))
	sess.SetGlobal("std", vm.ObjValue(stdID))

	// Evaluate the embedded Tailwind compiler module and collect its CSS output.
	if _, err := sess.ImportModule(compileCtx, compilerModulePath); err != nil {
		return "", errors.Wrapf(err, "run style compiler: %s", strings.TrimSpace(stderr.String()))
	}
	if stderr.Len() != 0 && stdout.Len() == 0 {
		return "", errors.Errorf("style compile error: %s", strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
