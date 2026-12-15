//go:build !js

package wasivm_plugin

import (
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// compileCacheMaxBytes caps the entries of the live wazero version. BusyBox
// and coreutils take about 17 MB, so the cap leaves room for the programs
// guests build and run themselves.
const compileCacheMaxBytes = 256 << 20

// compileCacheStaleAge is how long an entry directory of another wazero
// version stays unmarked before pruning removes it. A plugin process of
// another build, an older version or an amd64 build under Rosetta beside an
// arm64 one, may share the state directory; each process marks its own
// directory in use when its cache opens and at each kernel start (see
// compileCachePruner.start), so a directory goes stale only when no process
// using it started a kernel for this long.
//
// Removing a directory a peer still uses costs that peer its cache until its
// next kernel start, which recreates the directory: every build with this
// cache links the wazero fork from 6e2292c6 on, which ignores a failed cache
// write instead of failing the compile.
const compileCacheStaleAge = 24 * time.Hour

// compileCacheTmpAge is how old an unfinished entry write must be before
// pruning removes it. wazero writes each entry to a temporary file, syncs it
// and renames it into place; a file left over is one whose writer died.
const compileCacheTmpAge = time.Hour

// compileCachePruner keeps one process's compile cache bounded.
type compileCachePruner struct {
	le       *logrus.Entry
	dir      string
	live     string
	maxBytes int64
	// running is set while a pruning pass runs.
	running atomic.Bool
}

// start marks the live entry directory in use, recreating it when a peer
// removed it, and starts a pruning pass in the background unless one is
// running. It first checks again that the cache directory is private and not
// a symbolic link, and creates only the live directory itself, so a removed
// state directory stays removed. It is called when the cache opens and when a kernel starts, so the
// cache exceeds the cap by at most what kernels compile between kernel starts.
func (p *compileCachePruner) start() {
	// Recheck the directory a pass will remove files under.
	if err := checkPrivateDir(p.dir); err != nil {
		p.le.WithError(err).Warn("compile cache: not pruning")
		return
	}

	// Mark the live directory, so peers' passes see it in use.
	now := time.Now()
	liveDir := filepath.Join(p.dir, p.live)
	if err := os.Mkdir(liveDir, 0o700); err == nil || errors.Is(err, fs.ErrExist) {
		_ = os.Chtimes(liveDir, now, now)
	}
	if !p.running.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer p.running.Store(false)
		pruneCompileCache(p.le, p.dir, p.live, p.maxBytes, now)
	}()
}

// pruneCompileCache bounds the compile cache in dir, whose entries of the
// linked wazero version live in the subdirectory live:
//
//   - It removes the entry directories of other wazero versions that nobody
//     wrote for compileCacheStaleAge, since no build of this binary reads them.
//   - In live, it removes unfinished writes older than compileCacheTmpAge, then,
//     when the entries exceed maxBytes, removes the entries written first until
//     they fill at most half of maxBytes. wazero does not touch an entry it
//     reads, so the order is first written, first removed.
//
// The cache holds only programs compiled from guest binaries, which compile
// again on a miss, so removing an entry costs one compile. Pruning removes only
// directories named wazero-* and files named like wazero's entries, found
// without following symbolic links, inside the directory openCompileCache
// checked is private to this user. A reader that opened an entry keeps it on
// Unix; on Windows the removal fails and the entry stays for the next pass.
// When live is missing, as when its name and wazero's disagree, pruning stops
// before removing anything. A wazero version set by -ldflags -X would name the
// real directory differently while an old directory named live exists; no
// build here sets it.
func pruneCompileCache(le *logrus.Entry, dir, live string, maxBytes int64, now time.Time) {
	// Find the live directory before removing anything.
	ents, err := os.ReadDir(dir)
	if err != nil {
		le.WithError(err).Warn("compile cache: list the cache directory")
		return
	}
	if !slices.ContainsFunc(ents, func(e os.DirEntry) bool {
		return e.Name() == live && e.IsDir()
	}) {
		le.WithField("live", live).Warn("compile cache: the live entry directory is missing; not pruning")
		return
	}

	// Remove the stale entry directories of other wazero versions.
	var dirs int
	for _, e := range ents {
		name := e.Name()
		if name == live || !strings.HasPrefix(name, "wazero-") || !e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil || now.Sub(fi.ModTime()) < compileCacheStaleAge {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			le.WithError(err).WithField("dir", name).Debug("compile cache: remove another version's entries")
			continue
		}
		dirs++
	}

	// Bound the live entries and report what the pass removed.
	files, freed := pruneCompileCacheEntries(filepath.Join(dir, live), maxBytes, now)
	if dirs != 0 || files != 0 {
		le.WithFields(logrus.Fields{
			"version-dirs": dirs,
			"files":        files,
			"freed-bytes":  freed,
		}).Debug("compile cache: pruned")
	}
}

// pruneCompileCacheEntries removes the old unfinished writes in dir and, when
// its entries exceed maxBytes, the entries written first until they fill at
// most half of maxBytes. It returns the files it removed and the entry bytes
// those removals freed.
func pruneCompileCacheEntries(dir string, maxBytes int64, now time.Time) (files int, freed int64) {
	// A live directory that vanished since the caller listed it has nothing
	// left to prune.
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}

	// Sort the entries out from the unfinished writes and other files.
	type entry struct {
		path string
		size int64
		mod  time.Time
	}
	var entries []entry
	var total int64
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(dir, e.Name())
		switch {
		case isCompileCacheTmp(e.Name()):
			if now.Sub(fi.ModTime()) >= compileCacheTmpAge && os.Remove(path) == nil {
				files++
			}
		case isCompileCacheEntry(e.Name()):
			entries = append(entries, entry{path, fi.Size(), fi.ModTime()})
			total += fi.Size()
		}
	}
	if total <= maxBytes {
		return files, freed
	}

	// Remove the entries written first down to half the cap, so the cache
	// does not prune again at each start.
	slices.SortFunc(entries, func(a, b entry) int { return a.mod.Compare(b.mod) })
	for _, e := range entries {
		if total <= maxBytes/2 {
			break
		}
		// A file another process's pass removed is gone all the same.
		if err := os.Remove(e.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		total -= e.size
		freed += e.size
		files++
	}
	return files, freed
}

// isCompileCacheEntry reports whether name is a wazero cache entry: the hex
// encoding of a 32 byte key.
func isCompileCacheEntry(name string) bool {
	b, err := hex.DecodeString(name)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == name
}

// isCompileCacheTmp reports whether name is an unfinished entry write, which
// wazero names <entry>.<random>.tmp.
func isCompileCacheTmp(name string) bool {
	entry, rest, ok := strings.Cut(name, ".")
	return ok && isCompileCacheEntry(entry) && strings.HasSuffix(rest, ".tmp")
}
