//go:build darwin || linux || windows

package s4db

import (
	"context"
	"errors"
	"os"
)

// RemoveFile removes the database file at path once nothing has it open for
// writing: it waits for this process to close the file and for a writer in
// another process to end. ctx bounds the wait, and a wait that ends early
// removes nothing. It holds the writer ownership until the file is gone, so no
// other opener writes it meanwhile.
//
// beside runs with that ownership just before the removal and removes the files
// kept beside the database. When it fails, the database stays, so a later call
// finds the database and tries again.
func RemoveFile(ctx context.Context, path string, beside func() error) error {
	// Take the file once this process has closed it.
	var s *osFile
	for {
		f, closeFile, err := OpenFile(path, func(name string) (*os.File, error) {
			return openNativeFile(name, os.O_RDWR)
		})
		if held, ok := errors.AsType[*openInProcessError](err); ok {
			if err := held.Wait(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		s = &osFile{File: f, path: path, closeFile: closeFile}
		break
	}

	// Wait for a writer in another process, which closes s on failure.
	if err := s.waitOwner(ctx); err != nil {
		return err
	}

	// Remove the files while no other opener can own the database. A file that
	// was replaced during the wait stays.
	_, err := s.claimedInfo()
	if err == nil {
		err = beside()
	}
	if err == nil {
		err = os.Remove(path) // #nosec G703 -- the caller chooses the database path.
	}
	return errors.Join(err, s.close())
}
