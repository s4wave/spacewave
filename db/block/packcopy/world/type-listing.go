package packcopy_world

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
)

// typeListingChunkLen is the number of objects one TypeListingChunk holds. At
// about 60 bytes an object, a chunk stays near 4 MiB, under walkStateMsgMax.
const typeListingChunkLen = 65536

// loadTypeListing reads the type listing file at path when it was saved for
// heads and types, the sorted type IDs, and returns its objects by key. It
// returns nil with no error when the file is missing or was saved for other
// heads or types. A damaged file is an error; the caller lists again.
func loadTypeListing(path string, heads []*bucket.ObjectRef, types []string) (map[string]string, error) {
	// Open the file; a missing one means no listing was saved.
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Read the header and refuse a listing of other heads or types.
	r := bufio.NewReaderSize(f, 1<<20)
	header := &TypeListing{}
	if err := readWalkMsg(r, header); err != nil {
		return nil, errors.Wrap(err, "read the type listing header")
	}
	if !slices.EqualFunc(header.GetHeads(), heads, (*bucket.ObjectRef).EqualVT) || !slices.Equal(header.GetTypes(), types) {
		return nil, nil
	}

	// Read the chunks until the end of the file, naming each object's type
	// by the header's string so the map shares one copy of each type ID.
	objects := make(map[string]string, header.GetObjects())
	names := header.GetTypes()
	for {
		chunk := &TypeListingChunk{}
		err := readWalkMsg(r, chunk)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "read a type listing chunk")
		}
		keys, idxs := chunk.GetKeys(), chunk.GetTypeIndexes()
		if len(keys) != len(idxs) {
			return nil, errors.Errorf("type listing chunk of %d keys and %d types", len(keys), len(idxs))
		}
		for i, key := range keys {
			if int(idxs[i]) >= len(names) {
				return nil, errors.Errorf("type listing names type %d of %d", idxs[i], len(names))
			}
			objects[key] = names[idxs[i]]
		}
	}

	// A file cut short by a crash before its rename cannot reach here, but
	// check the count so any other loss is a relist, not missing types.
	if uint64(len(objects)) != header.GetObjects() {
		return nil, errors.Errorf("type listing holds %d of %d objects", len(objects), header.GetObjects())
	}
	return objects, nil
}

// saveTypeListing writes objects, listed from heads for types, the sorted
// type IDs, to path through a file beside it, syncs it, renames it into place
// and syncs the directory. It returns the file's size.
func saveTypeListing(path string, heads []*bucket.ObjectRef, types []string, objects map[string]string) (int64, error) {
	// Write the whole listing beside the path, removing it on failure.
	tmp := path + walkStateTmp
	size, err := writeTypeListingFile(tmp, heads, types, objects)
	if err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}

	// Rename it into place.
	if err := os.Rename(tmp, path); err != nil {
		return 0, err
	}

	// Sync the directory that contains the file.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return 0, err
	}
	err = dir.Sync()
	if cerr := dir.Close(); err == nil {
		err = cerr
	}
	return size, err
}

// writeTypeListingFile writes a type listing file at path and syncs it,
// returning its size.
func writeTypeListingFile(path string, heads []*bucket.ObjectRef, types []string, objects map[string]string) (int64, error) {
	// Create the file.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	// Index the types, refusing an object of a type the header lacks.
	index := make(map[string]uint32, len(types))
	for i, typ := range types {
		index[typ] = uint32(i) //nolint:gosec // a type count fits in uint32.
	}

	// Write the header, then the objects in chunks.
	bw := bufio.NewWriterSize(f, 1<<20)
	buf, err := writeWalkMsg(bw, nil, &TypeListing{Heads: heads, Types: types, Objects: uint64(len(objects))})
	chunk := &TypeListingChunk{}
	for key, typ := range objects {
		if err != nil {
			break
		}
		idx, ok := index[typ]
		if !ok {
			return 0, errors.Errorf("object %s of unlisted type %s", key, typ)
		}
		chunk.Keys = append(chunk.Keys, key)
		chunk.TypeIndexes = append(chunk.TypeIndexes, idx)
		if len(chunk.Keys) == typeListingChunkLen {
			buf, err = writeWalkMsg(bw, buf, chunk)
			chunk.Keys, chunk.TypeIndexes = chunk.Keys[:0], chunk.TypeIndexes[:0]
		}
	}
	if err == nil && len(chunk.Keys) != 0 {
		_, err = writeWalkMsg(bw, buf, chunk)
	}
	if err != nil {
		return 0, err
	}

	// Flush and sync it.
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	return size, f.Close()
}
