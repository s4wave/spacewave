package packcopy

import (
	"context"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync/atomic"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/packfile/packahead"
)

// errPackDirReadOnly refuses a write to a PackDir.
var errPackDirReadOnly = errors.New("pack directory is read-only")

// packObjectDir is the directory of pack objects under a store's prefix.
const packObjectDir = "packs/"

// PackDir is a read-only ObjectStore over a local directory of finalized
// packs named as a packahead Log names them, <seq>-<id>.pack. It serves the
// pack object <prefix>packs/<id> of any bucket from the file of that id, so
// a PackStore over it with a copy of the packs' index reads blocks from
// local disk, as a copy reads a pristine replica of its source before the
// bucket.
//
// It lists the directory once at open. Each read opens the file again, so a
// file removed since answers ErrNotFound and a file shorter than the index
// says answers short bytes: the PackStore then answers no block, and a
// SourceStore falls through to its next source. It opens files read-only
// and refuses every write and delete.
type PackDir struct {
	// root confines every open to the directory.
	root *os.Root
	// prefix is the key prefix of the store whose packs the directory holds.
	prefix string
	// names maps a pack id to its file name.
	names map[string]string

	// reads counts the range reads served.
	reads atomic.Uint64
	// bytes counts the bytes those reads returned.
	bytes atomic.Uint64
	// missing counts the reads of a pack with no file.
	missing atomic.Uint64
	// short counts the range reads that ended before their length.
	short atomic.Uint64
}

// OpenPackDir lists dir and returns a PackDir serving the packs of the store
// at prefix. The caller closes it.
func OpenPackDir(dir, prefix string) (*PackDir, error) {
	// Open the directory and map each finalized pack's id to its file.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	ents, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	names := make(map[string]string, len(ents))
	for _, ent := range ents {
		if id, ok := packahead.FinalizedPackID(ent.Name()); ok && ent.Type().IsRegular() {
			names[id] = ent.Name()
		}
	}
	return &PackDir{root: root, prefix: prefix, names: names}, nil
}

// Packs returns the number of packs the directory listed.
func (d *PackDir) Packs() int { return len(d.names) }

// Reads returns the range reads served.
func (d *PackDir) Reads() uint64 { return d.reads.Load() }

// Bytes returns the bytes the range reads returned.
func (d *PackDir) Bytes() uint64 { return d.bytes.Load() }

// Missing returns the reads of a pack whose file was absent.
func (d *PackDir) Missing() uint64 { return d.missing.Load() }

// Short returns the range reads that ended before their length.
func (d *PackDir) Short() uint64 { return d.short.Load() }

// Close releases the directory.
func (d *PackDir) Close() error { return d.root.Close() }

// open opens the file of the pack object at key, or returns ErrNotFound.
func (d *PackDir) open(key string) (*os.File, error) {
	// Map the key to a listed pack's file.
	id, ok := strings.CutPrefix(key, d.prefix+packObjectDir)
	name, listed := d.names[id]
	if !ok || !listed {
		d.missing.Add(1)
		return nil, block_store_s3.ErrNotFound
	}

	// Open it, answering a file removed since the listing as not found.
	f, err := d.root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		d.missing.Add(1)
		return nil, block_store_s3.ErrNotFound
	}
	return f, err
}

// GetObjectRange reads length bytes of the pack at key from off, fewer when
// the file ends first.
func (d *PackDir) GetObjectRange(_ context.Context, _, key string, off int64, length int) ([]byte, error) {
	// Open the pack's file.
	f, err := d.open(key)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Read the range, keeping what precedes the end of the file.
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n < length {
		d.short.Add(1)
	}
	d.reads.Add(1)
	d.bytes.Add(uint64(n)) //nolint:gosec // n is not negative.
	return buf[:n], nil
}

// GetObject opens the pack at key. The caller closes it.
func (d *PackDir) GetObject(_ context.Context, _, key string) (io.ReadCloser, error) {
	return d.open(key)
}

// ListObjects calls fn with the key and size of each listed pack under prefix.
func (d *PackDir) ListObjects(_ context.Context, _, prefix string, fn func(key string, size int64) error) error {
	for id, name := range d.names {
		key := d.prefix + packObjectDir + id
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		info, err := d.root.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := fn(key, info.Size()); err != nil {
			return err
		}
	}
	return nil
}

// PutObject refuses the write.
func (d *PackDir) PutObject(context.Context, string, string, []byte, string) error {
	return errPackDirReadOnly
}

// DeleteObject refuses the delete.
func (d *PackDir) DeleteObject(context.Context, string, string) error {
	return errPackDirReadOnly
}

// _ is a type assertion
var _ block_store_s3.ObjectStore = (*PackDir)(nil)
