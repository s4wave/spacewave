package unixfs_git

import (
	"io"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
)

// errStagedFileTooLarge reports a staged .git file grown past
// dotGitMaxStagedSize.
var errStagedFileTooLarge = errors.New("staged .git file is too large")

// dotGitMaxStagedSize bounds one staged .git file, which is held in memory. A
// write or truncation past it fails instead of allocating what the caller named.
const dotGitMaxStagedSize = math.MaxInt32

// dotGitWriteState holds the temporary .git files and directories Git writes
// before it moves each one to its final name.
type dotGitWriteState struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// dirs holds the key of each staged directory.
	dirs map[string]struct{}
	// files holds the content of each staged file. No caller shares a backing
	// array with it, so a write changes it in place.
	files map[string][]byte
}

func newDotGitWriteState() *dotGitWriteState {
	return &dotGitWriteState{
		dirs:  make(map[string]struct{}),
		files: make(map[string][]byte),
	}
}

// size returns the length of a staged file, and false if path is not staged.
func (s *dotGitWriteState) size(path []string) (int, bool) {
	// Use a missing result when no .git write state exists.
	if s == nil {
		return 0, false
	}

	// Measure the staged file without copying it.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	data, ok := s.files[dotGitWriteStateKey(path)]
	return len(data), ok
}

// readAt copies the staged file's bytes at offset into data, and returns false
// if path is not staged. It returns io.EOF with a read that ends early.
func (s *dotGitWriteState) readAt(path []string, offset int64, data []byte) (int, bool, error) {
	// Use a missing result when no .git write state exists.
	if s == nil {
		return 0, false, nil
	}

	// Copy the requested range alone.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	content, ok := s.files[dotGitWriteStateKey(path)]
	if !ok {
		return 0, false, nil
	}
	n := copy(data, content[min(offset, int64(len(content))):])
	if n < len(data) || offset >= int64(len(content)) {
		return n, true, io.EOF
	}
	return n, true, nil
}

// writeAt writes data into the staged file at offset, which is not negative,
// zero filling any gap, and returns false if path is not staged. Appending in
// small writes costs the bytes written, not the file's length per write.
func (s *dotGitWriteState) writeAt(path []string, offset int64, data []byte) (bool, error) {
	// Use a missing result when no .git write state exists.
	if s == nil {
		return false, nil
	}

	// Find the staged file and refuse a write past the size bound.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	key := dotGitWriteStateKey(path)
	content, ok := s.files[key]
	if !ok {
		return false, nil
	}
	if offset > dotGitMaxStagedSize-int64(len(data)) {
		return true, errStagedFileTooLarge
	}

	// Extend the file to the write's end and copy the bytes into place.
	content = resizeStaged(content, max(len(content), int(offset)+len(data)))
	copy(content[offset:], data)
	s.files[key] = content
	return true, nil
}

// truncate sets the staged file's length, zero filling an extension, and
// returns false if path is not staged.
func (s *dotGitWriteState) truncate(path []string, size uint64) (bool, error) {
	// Use a missing result when no .git write state exists.
	if s == nil {
		return false, nil
	}

	// Find the staged file, refuse a length past the bound, and resize it.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	key := dotGitWriteStateKey(path)
	content, ok := s.files[key]
	if !ok {
		return false, nil
	}
	if size > dotGitMaxStagedSize {
		return true, errStagedFileTooLarge
	}
	s.files[key] = resizeStaged(content, int(size)) //nolint:gosec // bounded above.
	return true, nil
}

// resizeStaged returns content with length size, zero filling an extension. It
// grows the backing array geometrically, and clears reused capacity, which a
// truncation may have left holding old bytes.
func resizeStaged(content []byte, size int) []byte {
	// Keep the capacity of a truncated file.
	if size <= len(content) {
		return content[:size]
	}

	// Extend it with zeros.
	old := len(content)
	content = slices.Grow(content, size-old)[:size]
	clear(content[old:])
	return content
}

// get returns a copy of a staged file, and false if path is not staged.
func (s *dotGitWriteState) get(path []string) ([]byte, bool) {
	// Use a missing result when no .git write state exists.
	if s == nil {
		return nil, false
	}

	// Read and clone the staged .git file under the write-state mutex.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	data, ok := s.files[dotGitWriteStateKey(path)]
	if !ok {
		return nil, false
	}
	return slices.Clone(data), true
}

func (s *dotGitWriteState) set(path []string, data []byte) {
	if s == nil {
		return
	}
	s.mtx.Lock()
	s.files[dotGitWriteStateKey(path)] = slices.Clone(data)
	s.mtx.Unlock()
}

func (s *dotGitWriteState) setDir(path []string) {
	if s == nil {
		return
	}
	s.mtx.Lock()
	s.dirs[dotGitWriteStateKey(path)] = struct{}{}
	s.mtx.Unlock()
}

func (s *dotGitWriteState) remove(path []string) {
	// Ignore removal when no .git write state exists.
	if s == nil {
		return
	}

	// Remove staged .git file and directory entries under the write-state mutex.
	s.mtx.Lock()
	delete(s.files, dotGitWriteStateKey(path))
	delete(s.dirs, dotGitWriteStateKey(path))
	s.mtx.Unlock()
}

func (s *dotGitWriteState) lookup(dirPath []string, name string) (*dotGitNode, bool) {
	// Use a missing result when no .git write state exists.
	if s == nil {
		return nil, false
	}

	// Lock the .git write state for a consistent child lookup.
	s.mtx.Lock()
	defer s.mtx.Unlock()

	// Resolve an explicitly staged .git directory.
	if _, ok := s.dirs[dotGitWriteStateKey(append(slices.Clone(dirPath), name))]; ok {
		return newDotGitDirNode(name, append(slices.Clone(dirPath), name)), true
	}

	// Resolve a staged .git file or an implicit parent directory.
	var foundDir bool
	for key, data := range s.files {
		path := dotGitWriteStatePath(key)
		if len(path) <= len(dirPath) || !slices.Equal(path[:len(dirPath)], dirPath) || path[len(dirPath)] != name {
			continue
		}
		nextPath := slices.Clone(path[:len(dirPath)+1])
		if len(path) == len(dirPath)+1 {
			return newDotGitFileNode(name, nextPath, slices.Clone(data)), true
		}
		foundDir = true
	}

	// Expose an implicit .git directory when staged children exist.
	if foundDir {
		return newDotGitDirNode(name, append(slices.Clone(dirPath), name)), true
	}
	return nil, false
}

func (s *dotGitWriteState) overlayDirents(dirPath []string, ents []unixfsDirentInfo) []unixfsDirentInfo {
	// Keep stored .git entries when no write overlay exists.
	if s == nil {
		return ents
	}

	// Lock the .git write state while collecting overlay entries.
	s.mtx.Lock()
	defer s.mtx.Unlock()

	// Index the stored .git directory entries by name.
	seen := make(map[string]unixfsDirentInfo)
	for _, ent := range ents {
		seen[ent.name] = ent
	}

	// Merge staged .git files and their parent directories.
	for key := range s.files {
		path := dotGitWriteStatePath(key)
		if len(path) <= len(dirPath) || !slices.Equal(path[:len(dirPath)], dirPath) {
			continue
		}
		name := path[len(dirPath)]
		ent := seen[name]
		ent.name = name
		if len(path) == len(dirPath)+1 {
			ent.isFile = true
		} else {
			ent.isDir = true
			ent.isFile = false
		}
		seen[name] = ent
	}

	// Merge explicitly staged .git directories.
	for key := range s.dirs {
		path := dotGitWriteStatePath(key)
		if len(path) <= len(dirPath) || !slices.Equal(path[:len(dirPath)], dirPath) {
			continue
		}
		name := path[len(dirPath)]
		ent := seen[name]
		ent.name = name
		ent.isDir = true
		ent.isFile = false
		seen[name] = ent
	}

	// Sort the overlaid .git directory names.
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)

	// Build the ordered .git directory overlay entries.
	out := make([]unixfsDirentInfo, 0, len(names))
	for _, name := range names {
		out = append(out, seen[name])
	}
	return out
}

func dotGitWriteStateKey(path []string) string {
	return strings.Join(path, "/")
}

func dotGitWriteStatePath(key string) []string {
	if key == "" {
		return nil
	}
	return strings.Split(key, "/")
}

type unixfsDirentInfo struct {
	name   string
	isDir  bool
	isFile bool
}

func dotGitDirentsToInfo(ents []unixfs.FSCursorDirent) []unixfsDirentInfo {
	out := make([]unixfsDirentInfo, 0, len(ents))
	for _, ent := range ents {
		out = append(out, unixfsDirentInfo{
			name:   ent.GetName(),
			isDir:  ent.GetIsDirectory(),
			isFile: ent.GetIsFile(),
		})
	}
	return out
}

func dotGitInfoToDirents(infos []unixfsDirentInfo) []unixfs.FSCursorDirent {
	ents := make([]unixfs.FSCursorDirent, 0, len(infos))
	for _, info := range infos {
		ents = append(ents, &gitDirent{
			name:   info.name,
			isDir:  info.isDir,
			isFile: info.isFile,
		})
	}
	return ents
}
