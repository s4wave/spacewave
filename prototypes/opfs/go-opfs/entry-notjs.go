//go:build !js || !wasm

package opfs

// Entry represents a directory entry.
type Entry struct {
	// Name holds the entry name.
	Name string
	// Kind holds the entry kind ("file" or "directory").
	Kind string
}

// AsFileHandle is a stub that always returns nil.
func (e *Entry) AsFileHandle() *FileHandle { return nil }

// AsDirectoryHandle is a stub that always returns nil.
func (e *Entry) AsDirectoryHandle() *DirectoryHandle { return nil }
