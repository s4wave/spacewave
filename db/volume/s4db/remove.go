//go:build !js && !wasip1

package volume_s4db

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/s4wave/spacewave/db/s4db"
)

// removeTimeout bounds how long Volume.Delete, which has no context, waits for
// another process to close the Volume file.
const removeTimeout = 30 * time.Second

// Remove deletes the Volume whose file is at path, with every copy of its data
// that a format conversion kept beside the file. It waits until nothing has the
// file open for writing, as s4db.RemoveFile describes.
//
// The Volume file goes last: until every other file is gone, a failure or a
// crash leaves the Volume file for the next call to find. When the Volume file
// is already missing, Remove deletes the other files and returns an error that
// is fs.ErrNotExist.
//
// Remove keeps a <path>.converting that no conversion claimed, since a person
// put it there. A process that converted the file keeps the previous one open
// until it exits, and the disk space of that file returns then.
func Remove(ctx context.Context, path string) error {
	// Follow a symbolic link, as opening the Volume does.
	target, err := resolvePath(path)
	if err != nil {
		return err
	}

	// Remove the files, also those beside a Volume file that is missing.
	beside := func() error { return removeBeside(target) }
	missing := s4db.RemoveFile(ctx, target, beside)
	if missing != nil {
		if !errors.Is(missing, fs.ErrNotExist) {
			return missing
		}
		if err := beside(); err != nil {
			return err
		}
	}

	// Remove the link. An earlier call may have removed only the file it names,
	// and resolvePath returns path for a link that names no file.
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		err = os.Remove(path)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	// Make the removals durable. A failure here must not read as a missing
	// Volume file, which callers take for a finished delete.
	if err := syncRemoved(filepath.Dir(target)); err != nil {
		return err
	}
	if filepath.Dir(path) != filepath.Dir(target) {
		if err := syncRemoved(filepath.Dir(path)); err != nil {
			return err
		}
	}
	return missing
}

// syncRemoved makes the removals in dir durable. A directory that does not
// exist holds nothing to sync, and Windows cannot sync one.
func syncRemoved(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := syncDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// removeBeside removes the files that conversions leave beside the Volume file
// at path: the previous file, an unfinished new file with its claim, and the
// lock files of a bolt Volume.
func removeBeside(path string) error {
	// Remove the previous file.
	if err := os.Remove(path + preRewriteSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	// Remove an unfinished conversion, the new file before the claim on it.
	marker := path + convertedMarkerSuffix
	state, _, _, err := readClaim(marker)
	if err != nil {
		return err
	}
	if state == claimHeld || state == claimTorn {
		names := []string{path + convertingSuffix, marker}
		if state == claimTorn {
			names = names[1:]
		}
		for _, name := range names {
			if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return removeBoltLocks(path)
}
