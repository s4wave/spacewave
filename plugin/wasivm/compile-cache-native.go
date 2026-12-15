//go:build !js

package wasivm_plugin

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"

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
//
// It also returns the function that marks the cache in use and starts a
// pruning pass; see compileCachePruner. Opening the cache calls it once.
func openHostCompileCache(le *logrus.Entry) (compileCache, func()) {
	// Log why the cache is off; only a debug line when the build has no
	// versioned wazero, which is expected in development.
	cache, dir, live, err := openCompileCache(bldr_plugin.StateDir())
	switch {
	case errors.Is(err, errUnversionedWazero):
		le.WithError(err).Debug("compiling guest programs without the compile cache")
	case err != nil:
		le.WithError(err).Warn("compiling guest programs without the compile cache")
	}
	if cache == nil {
		return nil, nil
	}
	p := &compileCachePruner{le: le, dir: dir, live: live, maxBytes: compileCacheMaxBytes}
	p.start()
	return cache, p.start
}

// openCompileCache opens the compile cache in stateDir, or returns nil when
// stateDir is empty or the cache is unusable. It also returns the cache
// directory and the name of the subdirectory the linked wazero keeps its
// entries in.
func openCompileCache(stateDir string) (cache compileCache, dir, live string, err error) {
	// Only a process plugin with a versioned wazero keeps a cache.
	if stateDir == "" {
		return nil, "", "", nil
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil, "", "", errUnversionedWazero
	}
	version := wazeroVersion(info)
	if version == "" {
		return nil, "", "", errUnversionedWazero
	}

	// Create the directory private to this user and refuse one that is not.
	dir = filepath.Join(stateDir, compileCacheDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", "", errors.Wrap(err, "create the compile cache directory")
	}
	if err := checkPrivateDir(dir); err != nil {
		return nil, "", "", err
	}
	cache, err = wazero.NewCompilationCacheWithDir(dir)
	if err != nil {
		return nil, "", "", errors.Wrap(err, "open the compile cache")
	}
	return cache, dir, wazeroCacheDirName(version), nil
}

// wazeroVersion returns the version that the wazero linked into the binary
// described by info names its cache directory with, or an empty string when
// that version does not name the code it compiles with.
//
// It follows wazero's internal/version: the module whose path contains
// github.com/tetratelabs/wazero gives its version, or its replacement's when
// the replacement has one. A replacement by a local directory keeps the
// required version, which then names other code, and a second matching
// module leaves wazero's choice ambiguous, so both return "".
func wazeroVersion(info *debug.BuildInfo) string {
	var found *debug.Module
	for _, dep := range info.Deps {
		if !strings.Contains(dep.Path, wazeroModulePath) {
			continue
		}
		if found != nil || dep.Path != wazeroModulePath {
			return ""
		}
		found = dep
	}
	switch {
	case found == nil:
		return ""
	case found.Replace != nil:
		return found.Replace.Version
	case found.Version == "(devel)":
		return ""
	default:
		return found.Version
	}
}

// wazeroCacheDirName returns the name of the subdirectory wazero of version
// keeps its entries in, as its cache.go ensuresFileCache names it.
func wazeroCacheDirName(version string) string {
	return "wazero-" + version + "-" + runtime.GOARCH + "-" + runtime.GOOS
}
