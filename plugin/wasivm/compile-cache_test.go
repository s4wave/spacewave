//go:build !js

package wasivm_plugin

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/native"
)

func TestWazeroVersion(t *testing.T) {
	const required = "v1.12.1-0.20261019203559-ef2dd2f85376"
	const fork = "v0.0.0-20261215072154-6e2292c64efd"
	wazero := func(version string, replace *debug.Module) *debug.Module {
		return &debug.Module{Path: wazeroModulePath, Version: version, Replace: replace}
	}
	tests := []struct {
		name string
		deps []*debug.Module
		want string
	}{
		{"required version", []*debug.Module{wazero(required, nil)}, required},
		{"workspace module", []*debug.Module{wazero("(devel)", nil)}, ""},
		{"fork replacement", []*debug.Module{
			wazero(required, &debug.Module{Path: "github.com/aperturerobotics/wazero", Version: fork}),
		}, fork},
		{"local directory replacement", []*debug.Module{
			wazero(required, &debug.Module{Path: "../wazero"}),
		}, ""},
		{"other module only", []*debug.Module{{Path: wazeroModulePath + "/x", Version: required}}, ""},
		{"second matching module", []*debug.Module{
			wazero(required, nil),
			{Path: wazeroModulePath + "/x", Version: "v0.1.0"},
		}, ""},
		{"no wazero", nil, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := &debug.BuildInfo{Deps: tc.deps}
			if got := wazeroVersion(info); got != tc.want {
				t.Fatalf("wazeroVersion = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestOpenCompileCache checks which state directories hold a compile cache.
func TestOpenCompileCache(t *testing.T) {
	ctx := context.Background()
	t.Run("outside a process plugin", func(t *testing.T) {
		cache, _, _, err := openCompileCache("")
		if cache != nil || err != nil {
			t.Fatalf("openCompileCache(\"\") = %v, %v, want nil, nil", cache, err)
		}
	})
	t.Run("private directory", func(t *testing.T) {
		state := t.TempDir()
		cache, _, _, err := openCompileCache(state)
		if err != nil {
			t.Fatal(err)
		}
		defer cache.Close(ctx)
		fi, err := os.Stat(filepath.Join(state, compileCacheDirName))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
			t.Fatalf("compile cache mode %o, want 700", fi.Mode().Perm())
		}
	})
	t.Run("open to other users", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows directories carry no Unix mode")
		}
		state := t.TempDir()
		dir := filepath.Join(state, compileCacheDirName)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		if cache, _, _, err := openCompileCache(state); err == nil {
			cache.Close(ctx)
			t.Fatal("opened a compile cache other users can write")
		}
	})
	t.Run("symbolic link", func(t *testing.T) {
		state := t.TempDir()
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Join(state, compileCacheDirName)); err != nil {
			t.Skip(err)
		}
		if cache, _, _, err := openCompileCache(state); err == nil {
			cache.Close(ctx)
			t.Fatal("opened a compile cache through a symbolic link")
		}
	})
}

// TestCompileCacheAcrossProcesses compiles a guest program through the
// compile cache of one state directory as two processes would, each with its
// own cache, and checks that the second loads entries that the first wrote,
// and that truncated or corrupted entries compile again.
func TestCompileCacheAcrossProcesses(t *testing.T) {
	ctx := context.Background()
	wasm, err := os.ReadFile(filepath.Join("testdata", "wasivm-echo.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()

	// compile compiles wasm in a fresh runtime with a fresh cache of state.
	compile := func() {
		t.Helper()
		cache, _, _, err := openCompileCache(state)
		if err != nil {
			t.Fatal(err)
		}
		defer cache.Close(ctx)
		rt := native.New(ctx, cache)
		defer rt.Close(ctx)
		mod, err := rt.Compile(ctx, wasm)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		mod.Close(ctx)
	}
	// entries returns the paths of the cache entries.
	entries := func() []string {
		t.Helper()
		paths, err := filepath.Glob(filepath.Join(state, compileCacheDirName, "wazero-*", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}

	compile()
	written := entries()
	if len(written) == 0 {
		t.Fatal("the first compile wrote no cache entry")
	}
	good, err := os.ReadFile(written[0])
	if err != nil {
		t.Fatal(err)
	}
	compile()

	corruptions := map[string][]byte{
		"truncated": good[:len(good)/2],
		"garbage":   []byte("not a compiled module"),
		"other wazero version": func() []byte {
			b := append([]byte(nil), good...)
			b[7] ^= 0xff
			return b
		}(),
	}
	for name, bad := range corruptions {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(written[0], bad, 0o600); err != nil {
				t.Fatal(err)
			}
			compile()
			replaced, err := os.ReadFile(written[0])
			if err != nil {
				t.Fatal(err)
			}
			if string(replaced) != string(good) {
				t.Fatal("the compile did not replace the rejected entry")
			}
		})
	}
}
