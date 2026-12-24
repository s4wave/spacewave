//go:build !js

package git_cli

import (
	"context"
	"os"
	"path"
	"strconv"

	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// writeTree brings files of the checkout to the new version of each change. It
// replaces whatever is there, so the caller first makes sure that nothing is
// lost. It writes each file beside its target and renames it, so a reader sees
// the old or the new content.
func (c *command) writeTree(ctx context.Context, changes []*s4wave_git.FileChange) error {
	// Refuse a path that a damaged tree could use to leave the checkout.
	for _, change := range changes {
		if err := checkPath(change.GetPath()); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(c.co.root)
	if err != nil {
		return err
	}
	defer root.Close()

	// Delete first, because a new directory can take the place of a file.
	var writes []*s4wave_git.FileChange
	var hashes []string
	for _, change := range changes {
		// Leave the files of a submodule alone.
		if filemode.FileMode(change.GetNewMode()) == filemode.Submodule || filemode.FileMode(change.GetOldMode()) == filemode.Submodule {
			continue
		}
		if change.GetNewHash() == "" {
			if err := removeFile(root, change.GetPath()); err != nil {
				return err
			}
			continue
		}
		writes = append(writes, change)
		hashes = append(hashes, change.GetNewHash())
	}

	// Write the files as their content arrives.
	return c.co.readBlobs(ctx, hashes, func(i int, content []byte) error {
		return errors.Wrap(writeFile(root, writes[i].GetPath(), writes[i].GetNewMode(), content), writes[i].GetPath())
	})
}

// removeFile deletes a file and the directories that become empty.
func removeFile(root *os.Root, name string) error {
	// Leave alone a file beneath a symlink, which is not in the checkout.
	for dir := range parents(name) {
		info, err := root.Lstat(dir)
		if isMissing(err) || err == nil && !info.IsDir() {
			return nil
		}
		if err != nil {
			return err
		}
	}

	// Keep a directory that has taken the place of the file.
	info, err := root.Lstat(name)
	if isMissing(err) || err == nil && info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	if err := root.Remove(name); err != nil {
		return err
	}

	// Removing a directory fails when it still holds something.
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if root.Remove(dir) != nil {
			return nil
		}
	}
	return nil
}

// writeFile writes a file of the checkout.
func writeFile(root *os.Root, name string, mode uint32, content []byte) error {
	// Create the directories, replacing a file or a symlink in their place.
	for dir := range parents(name) {
		info, err := root.Lstat(dir)
		if err == nil && info.IsDir() {
			continue
		}
		if err == nil {
			err = root.Remove(dir)
		}
		if err != nil && !isMissing(err) {
			return err
		}
		if err := root.Mkdir(dir, 0o777); err != nil {
			return err
		}
	}

	// Write the content beside the target.
	temp := join(path.Dir(name), ".spacewave-git-"+strconv.Itoa(os.Getpid())+".tmp")
	_ = root.Remove(temp)
	var err error
	switch filemode.FileMode(mode) {
	case filemode.Symlink:
		err = root.Symlink(string(content), temp)
	case filemode.Executable:
		err = root.WriteFile(temp, content, 0o777)
	default:
		err = root.WriteFile(temp, content, 0o666)
	}
	if err != nil {
		_ = root.Remove(temp)
		return err
	}

	// Move it into place. An empty directory there gives way.
	if info, err := root.Lstat(name); err == nil && info.IsDir() {
		if err := root.Remove(name); err != nil {
			_ = root.Remove(temp)
			return err
		}
	}
	if err := root.Rename(temp, name); err != nil {
		_ = root.Remove(temp)
		return err
	}
	return nil
}
