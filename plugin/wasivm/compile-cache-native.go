//go:build !js

package wasivm_plugin

import (
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/tetratelabs/wazero"

	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// compileCacheDirName names the compile cache in the plugin's state directory.
const compileCacheDirName = "wazero-cache"

// wazeroModulePath is the module path the kernel imports wazero by.
const wazeroModulePath = "github.com/tetratelabs/wazero"

// errUnversionedWazero is returned when the linked wazero has no module
// version, as in a workspace or local directory build.
var errUnversionedWazero = errors.New("the linked wazero module has no version")

// openHostCompileCache opens the compile cache kept in this process plugin's
// state directory, or returns nil when none is usable.
//
// The cache lives for the process: every runtime of every VM shares it, so a
// program compiles once per process, and its directory carries compiled
// programs to later processes. wazero keys each entry by the program's hash
// and the CPU features, and keeps entries in a directory named for its own
// version, so a different wazero build never loads them. An unusable entry
// is deleted and compiled again.
//
// Loaded entries are native code that runs in this process, so the cache is
// used only in a directory private to this user, and only when the linked
// wazero has a module version: a workspace build of a changed wazero would
// otherwise share a directory with the build it changed.
func openHostCompileCache(le *logrus.Entry) compileCache {
	cache, err := openCompileCache(bldr_plugin.StateDir())
	switch {
	case errors.Is(err, errUnversionedWazero):
		le.WithError(err).Debug("compiling guest programs without the compile cache")
	case err != nil:
		le.WithError(err).Warn("compiling guest programs without the compile cache")
	}
	return cache
}

// openCompileCache opens the compile cache in stateDir, or returns nil when
// stateDir is empty or the cache is unusable.
func openCompileCache(stateDir string) (compileCache, error) {
	// Only a process plugin with a versioned wazero keeps a cache.
	if stateDir == "" {
		return nil, nil
	}
	if info, ok := debug.ReadBuildInfo(); !ok || !wazeroVersioned(info) {
		return nil, errUnversionedWazero
	}

	// Create the directory private to this user and refuse one that is not.
	dir := filepath.Join(stateDir, compileCacheDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.Wrap(err, "create the compile cache directory")
	}
	if err := checkPrivateDir(dir); err != nil {
		return nil, err
	}
	cache, err := wazero.NewCompilationCacheWithDir(dir)
	if err != nil {
		return nil, errors.Wrap(err, "open the compile cache")
	}
	return cache, nil
}

// wazeroVersioned reports whether the wazero linked into the binary described
// by info is a module with a version, which names the code it compiles with.
func wazeroVersioned(info *debug.BuildInfo) bool {
	for _, dep := range info.Deps {
		if dep.Path != wazeroModulePath {
			continue
		}
		if dep.Replace != nil {
			return dep.Replace.Version != ""
		}
		return dep.Version != "" && dep.Version != "(devel)"
	}
	return false
}
