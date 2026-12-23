package packcopy

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"golang.org/x/sync/errgroup"
)

const (
	// mirrorReads is the number of packs MirrorPacks downloads at once.
	mirrorReads = 4
	// mirrorSeq is the sequence in the name of a mirrored pack. PackDir finds
	// a pack by its id alone.
	mirrorSeq = "0000000000000001-"
	// mirrorPart ends the name of a pack still being written.
	mirrorPart = ".part"
)

// MirrorResult reports what MirrorPacks did.
type MirrorResult struct {
	// Packs is the packs the store holds, all of them in the directory.
	Packs uint64
	// Fetched is those among them this call downloaded.
	Fetched uint64
	// Bytes is the bytes it downloaded.
	Bytes uint64
}

// MirrorPacks downloads whole every pack of the store at prefix that dir does
// not hold at its size, under names OpenPackDir reads. A pack lands under its
// name once all of it is on disk, so a stopped mirror resumes. It refuses a
// directory with a pack the store does not hold, which would answer for one the
// store lost. It takes a file of the right size as the store's own, so only a
// new directory shows what the store holds now.
func MirrorPacks(ctx context.Context, objects block_store_s3.ObjectStore, bucket, prefix, dir string) (*MirrorResult, error) {
	// Bound the downloads that run at once.
	var result MirrorResult
	var fetched, bytes atomic.Uint64
	eg, ectx := errgroup.WithContext(ctx)
	eg.SetLimit(mirrorReads)
	listed := make(map[string]struct{})

	// Start one for each pack the directory lacks.
	packs := prefix + packObjectDir
	err := objects.ListObjects(ectx, bucket, packs, func(key string, size int64) error {
		// Keep a pack the directory holds at its size.
		result.Packs++
		listed[mirrorSeq+strings.TrimPrefix(key, packs)+".pack"] = struct{}{}
		path := filepath.Join(dir, mirrorSeq+strings.TrimPrefix(key, packs)+".pack")
		if info, err := os.Stat(path); err == nil && info.Size() == size {
			return nil
		}

		// Download it whole.
		eg.Go(func() error {
			if err := mirrorPack(ectx, objects, bucket, key, path, size); err != nil {
				return errors.Wrap(err, key)
			}
			fetched.Add(1)
			bytes.Add(uint64(size)) //nolint:gosec // a size is not negative.
			return nil
		})
		return ectx.Err()
	})

	// Report the downloads once they end.
	if werr := eg.Wait(); werr != nil {
		err = werr
	}
	result.Fetched, result.Bytes = fetched.Load(), bytes.Load()
	if err != nil {
		return &result, err
	}

	// Refuse a pack the store does not list.
	ents, err := os.ReadDir(dir)
	if err != nil {
		return &result, err
	}
	for _, ent := range ents {
		if _, ok := listed[ent.Name()]; !ok && strings.HasSuffix(ent.Name(), ".pack") {
			return &result, errors.Errorf("%s holds %s, which the store does not; use a new directory", dir, ent.Name())
		}
	}
	return &result, nil
}

// mirrorPack downloads the pack at key to path.
func mirrorPack(ctx context.Context, objects block_store_s3.ObjectStore, bucket, key, path string, size int64) (rerr error) {
	// Request the pack.
	body, err := objects.GetObject(ctx, bucket, key)
	if err != nil {
		return err
	}
	defer body.Close()

	// Read it into a file beside its name.
	f, err := os.OpenFile(path+mirrorPart, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if rerr != nil {
			_ = f.Close()
			_ = os.Remove(path + mirrorPart)
		}
	}()

	// Check that all of it arrived.
	n, err := io.Copy(f, body)
	if err != nil {
		return err
	}
	if n != size {
		return errors.Errorf("read %d of %d bytes", n, size)
	}

	// Name it once its bytes are durable.
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(path+mirrorPart, path)
}
