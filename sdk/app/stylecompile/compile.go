//go:build !js && !tinygo

// Package stylecompile compiles Tailwind utility classes found in a two-file
// Space app's view sources against Spacewave's carried theme using the linked
// wazero-quickjs engine, with zero network or filesystem access.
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
	quickjs "github.com/aperturerobotics/go-quickjs-wasi-reactor/wazero-quickjs"
	"github.com/pkg/errors"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

const (
	// maxCandidates bounds the number of unique candidate tokens compiled per build.
	maxCandidates = 16384
	// maxWasmMemoryPages caps QuickJS linear memory at 128 MiB (2048 * 64 KiB).
	maxWasmMemoryPages = 2048
	// compileTimeout bounds one stylesheet compile in QuickJS.
	compileTimeout = 10 * time.Second
)

//go:embed compiler.mjs meta.json
var compilerFS embed.FS

// compilerMeta describes the embedded Tailwind compiler version and theme digest.
type compilerMeta struct {
	CompilerVersion string
	ThemeDigest     string
}

var (
	metaOnce   sync.Once
	cachedMeta compilerMeta

	scriptOnce   sync.Once
	cachedScript string

	cacheOnce   sync.Once
	cachedCache wazero.CompilationCache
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

// loadCache creates the process-wide wazero CompilationCache once so QuickJS
// compiles to native machine code only on the first stylesheet build.
func loadCache() wazero.CompilationCache {
	cacheOnce.Do(func() {
		cachedCache = wazero.NewCompilationCache()
	})
	return cachedCache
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

// Compile runs the embedded Tailwind compiler in wazero-quickjs over candidates
// and returns the scoped CSS text wrapped in @scope ([scopeAttr]).
func Compile(ctx context.Context, scopeAttr string, candidates []string) (string, error) {
	// Validate scopeAttr and create a bounded wazero runtime sharing the compiled cache.
	if !isValidScopeAttr(scopeAttr) {
		return "", errors.Errorf("style scope attribute %q must match ^data-[a-z0-9-]+$", scopeAttr)
	}
	compileCtx, cancel := context.WithTimeout(ctx, compileTimeout)
	defer cancel()
	r := wazero.NewRuntimeWithConfig(compileCtx, wazero.NewRuntimeConfig().
		WithCompilationCache(loadCache()).
		WithMemoryLimitPages(maxWasmMemoryPages).
		WithCloseOnContextDone(true))
	defer func() {
		_ = r.Close(context.Background())
	}()
	if _, err := wasi_snapshot_preview1.Instantiate(compileCtx, r); err != nil {
		return "", errors.Wrap(err, "instantiate wasi")
	}
	mod, err := quickjs.CompileQuickJS(compileCtx, r)
	if err != nil {
		return "", errors.Wrap(err, "compile quickjs module")
	}

	// Encode the compile request as strict RFC 8259 JSON onto stdin.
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
	var stdout, stderr bytes.Buffer
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithStdin(bytes.NewReader(reqBytes)).
		WithStdout(&stdout).
		WithStderr(&stderr).
		WithSysNanotime().
		WithSysWalltime()

	// Instantiate QuickJS, evaluate the embedded Tailwind compiler, and drain promises.
	qjs, err := quickjs.NewQuickJSWithModule(compileCtx, r, mod, cfg)
	if err != nil {
		return "", errors.Wrap(err, "create quickjs instance")
	}
	defer func() {
		_ = qjs.Close(context.Background())
	}()
	if err := qjs.Init(compileCtx, []string{"qjs", "--std"}); err != nil {
		return "", errors.Wrap(err, "init quickjs")
	}
	if err := qjs.EvalWithFilename(compileCtx, loadScript(), "compiler.mjs", true); err != nil {
		return "", errors.Wrapf(err, "eval style compiler: %s", strings.TrimSpace(stderr.String()))
	}
	if err := qjs.RunLoop(compileCtx); err != nil {
		return "", errors.Wrapf(err, "run style compiler: %s", strings.TrimSpace(stderr.String()))
	}
	if stderr.Len() != 0 && stdout.Len() == 0 {
		return "", errors.Errorf("style compile error: %s", strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
