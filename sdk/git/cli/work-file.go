//go:build !js

package git_cli

import (
	"crypto/sha1" //nolint:gosec // Git names objects by their SHA-1 hash.
	"encoding/hex"
	"io"
	"os"
	"strconv"
	"syscall"

	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/pkg/errors"
)

// workFile is a file of the checkout.
type workFile struct {
	// mode is the Git file mode.
	mode uint32
	// hash is the hash of the content as a blob.
	hash string
}

// readWorkFile hashes the file at a path. It returns nil when there is no file:
// nothing exists there, or a directory or a device does.
func readWorkFile(root *os.Root, name string) (*workFile, error) {
	// Look at the file itself, not at the target of a symlink.
	info, err := root.Lstat(name)
	if isMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// Hash the target of a symlink.
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(name)
		if err != nil {
			return nil, err
		}
		return &workFile{mode: uint32(filemode.Symlink), hash: hashBlob([]byte(target))}, nil
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}

	// Hash the content.
	hash, err := hashFile(root, name)
	if isMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &workFile{mode: regularMode(info.Mode()), hash: hash}, nil
}

// isMissing reports whether err says that a path does not exist, including when
// one of its parents is a file.
func isMissing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// workMode returns the Git mode of a regular file or a symlink.
func workMode(mode os.FileMode) uint32 {
	if mode&os.ModeSymlink != 0 {
		return uint32(filemode.Symlink)
	}
	return regularMode(mode)
}

// regularMode returns the Git mode of a regular file.
func regularMode(mode os.FileMode) uint32 {
	if mode&0o100 != 0 {
		return uint32(filemode.Executable)
	}
	return uint32(filemode.Regular)
}

// readContent returns the content that Git stores for a file of the checkout:
// its bytes, or the target of a symlink.
func readContent(root *os.Root, name string, mode uint32) ([]byte, error) {
	if filemode.FileMode(mode) == filemode.Symlink {
		target, err := root.Readlink(name)
		return []byte(target), err
	}
	return root.ReadFile(name)
}

// readContentLimit is readContent for content of at most limit bytes. It returns
// limit+1 bytes of a larger file, also when the file grows while it is read.
func readContentLimit(root *os.Root, name string, mode uint32, limit int64) ([]byte, error) {
	// The system bounds the length of a symlink.
	if filemode.FileMode(mode) == filemode.Symlink {
		return readContent(root, name, mode)
	}

	// Read one byte past the limit, which tells that there is more.
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit+1))
}

// hashBlob returns the hash of a blob.
func hashBlob(content []byte) string {
	h := sha1.New() //nolint:gosec // Git names objects by their SHA-1 hash.
	_, _ = io.WriteString(h, "blob "+strconv.Itoa(len(content))+"\x00")
	_, _ = h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// hashFile returns the hash of a file as a blob, without holding it in memory.
func hashFile(root *os.Root, name string) (string, error) {
	// The hash starts with the size, so begin again when the size changes while
	// the file is read.
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	for range 3 {
		// Hash the size and that many bytes.
		info, err := f.Stat()
		if err != nil {
			return "", err
		}
		h := sha1.New() //nolint:gosec // Git names objects by their SHA-1 hash.
		_, _ = io.WriteString(h, "blob "+strconv.FormatInt(info.Size(), 10)+"\x00")
		n, err := io.Copy(h, io.NewSectionReader(f, 0, info.Size()+1))
		if err != nil {
			return "", err
		}
		if n == info.Size() {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
	}
	return "", errors.Errorf("%s: file changed while it was read", name)
}
