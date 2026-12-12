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
	"strconv"
	"strings"
	"sync"

	"github.com/aperturerobotics/fastjson"
	quickjs "github.com/aperturerobotics/go-quickjs-wasi-reactor/wazero-quickjs"
	"github.com/pkg/errors"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed compiler.mjs meta.json
var compilerFS embed.FS

// compilerMeta describes the embedded Tailwind compiler version and theme digest.
type compilerMeta struct {
	CompilerVersion string `json:"compilerVersion"`
	ThemeDigest     string `json:"themeDigest"`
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

// ExtractCandidates splits view source bytes into unique candidate class tokens.
func ExtractCandidates(sources ...[]byte) []string {
	// Tokenize on whitespace, quotes, JSX delimiters, and punctuation.
	seen := make(map[string]struct{})
	for _, src := range sources {
		start := -1
		for i, b := range src {
			if isTokenSeparator(b) {
				if start >= 0 {
					seen[string(src[start:i])] = struct{}{}
					start = -1
				}
				continue
			}
			if start < 0 {
				start = i
			}
		}
		if start >= 0 {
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

// isTokenSeparator reports whether b separates candidate class tokens.
func isTokenSeparator(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', '<', '>', '{', '}', '(', ')', '=', ';', ',':
		return true
	default:
		return false
	}
}

// Compile runs the embedded Tailwind compiler in wazero-quickjs over candidates
// and returns the scoped CSS text wrapped in @scope ([scopeAttr]).
func Compile(ctx context.Context, scopeAttr string, candidates []string) (string, error) {
	// Validate scopeAttr and create an isolated wazero runtime sharing the compiled cache.
	if !strings.HasPrefix(scopeAttr, "data-") {
		return "", errors.Errorf("style scope attribute %q must start with data-", scopeAttr)
	}
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCompilationCache(loadCache()).WithCloseOnContextDone(true))
	defer func() {
		_ = r.Close(ctx)
	}()
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, r); err != nil {
		return "", errors.Wrap(err, "instantiate wasi")
	}
	mod, err := quickjs.CompileQuickJS(ctx, r)
	if err != nil {
		return "", errors.Wrap(err, "compile quickjs module")
	}

	// Encode the compile request onto stdin and capture stdout and stderr.
	var reqBuf bytes.Buffer
	reqBuf.WriteString(`{"scopeAttr":`)
	reqBuf.WriteString(strconv.Quote(scopeAttr))
	reqBuf.WriteString(`,"candidates":[`)
	for i, c := range candidates {
		if i > 0 {
			reqBuf.WriteByte(',')
		}
		reqBuf.WriteString(strconv.Quote(c))
	}
	reqBuf.WriteString(`]}`)
	var stdout, stderr bytes.Buffer
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithStdin(bytes.NewReader(reqBuf.Bytes())).
		WithStdout(&stdout).
		WithStderr(&stderr).
		WithSysNanotime().
		WithSysWalltime()

	// Instantiate QuickJS, evaluate the embedded Tailwind compiler, and drain promises.
	qjs, err := quickjs.NewQuickJSWithModule(ctx, r, mod, cfg)
	if err != nil {
		return "", errors.Wrap(err, "create quickjs instance")
	}
	defer func() {
		_ = qjs.Close(ctx)
	}()
	if err := qjs.Init(ctx, []string{"qjs", "--std"}); err != nil {
		return "", errors.Wrap(err, "init quickjs")
	}
	if err := qjs.EvalWithFilename(ctx, loadScript(), "compiler.mjs", true); err != nil {
		return "", errors.Wrapf(err, "eval style compiler: %s", strings.TrimSpace(stderr.String()))
	}
	if err := qjs.RunLoop(ctx); err != nil {
		return "", errors.Wrapf(err, "run style compiler: %s", strings.TrimSpace(stderr.String()))
	}
	if stderr.Len() != 0 && stdout.Len() == 0 {
		return "", errors.Errorf("style compile error: %s", strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
