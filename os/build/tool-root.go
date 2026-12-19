package os_build

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// ToolRoot declares an isolated, digest-pinned build tool root filesystem
// mounted read-only as "/" inside build sandboxes. Host "/" is never allowed.
type ToolRoot struct {
	// HostPath is the absolute path to the isolated tool root directory.
	// Must never be empty or resolve to "/".
	HostPath string
	// Digest is the required 64-character lowercase SHA-256 hex digest of
	// HostPath computed by ComputeToolRootDigest.
	Digest string
}

// ValidatePath checks that tr declares a non-empty, absolute, non-root
// HostPath and a well-formed SHA-256 hex Digest without reading the filesystem.
func (tr *ToolRoot) ValidatePath() error {
	// Reject nil tool roots or missing digest pins.
	if tr == nil {
		return ErrToolRootRequired
	}
	rawPath := strings.TrimSpace(tr.HostPath)
	if rawPath == "" {
		return errors.Wrap(ErrToolRootRequired, "host path is empty")
	}
	clean := filepath.Clean(rawPath)
	if !filepath.IsAbs(clean) {
		return errors.Wrapf(ErrToolRootInvalid, "path %q must be absolute", rawPath)
	}
	if clean == "/" {
		return errors.Wrap(ErrToolRootInvalid, "host root / is forbidden")
	}

	// Require a 64-character lowercase SHA-256 hex digest.
	if !isSHA256Hex(tr.Digest) {
		return errors.Wrapf(ErrToolRootRequired, "digest %q must be 64-char lowercase SHA-256 hex", tr.Digest)
	}
	return nil
}

// Verify resolves symlinks on HostPath, rejects host "/", recomputes the
// directory's deterministic SHA-256 digest, and requires an exact match with Digest.
func (tr *ToolRoot) Verify() error {
	// Validate static path and digest format before touching disk.
	if err := tr.ValidatePath(); err != nil {
		return err
	}

	// Resolve symlinks to ensure HostPath cannot alias host "/".
	resolved, err := filepath.EvalSymlinks(filepath.Clean(tr.HostPath))
	if err != nil {
		return errors.Wrapf(ErrToolRootInvalid, "stat tool root %q: %v", tr.HostPath, err)
	}
	if filepath.Clean(resolved) == "/" {
		return errors.Wrap(ErrToolRootInvalid, "resolved tool root aliases host /")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return errors.Wrapf(ErrToolRootInvalid, "stat tool root %q: %v", resolved, err)
	}
	if !info.IsDir() {
		return errors.Wrapf(ErrToolRootInvalid, "tool root %q is not a directory", resolved)
	}

	// Compute the full tree digest and fail closed on any drift.
	actual, err := ComputeToolRootDigest(resolved)
	if err != nil {
		return errors.Wrapf(ErrToolRootInvalid, "digest tool root %q: %v", resolved, err)
	}
	if actual != tr.Digest {
		return errors.Wrapf(
			ErrToolRootDigestMismatch,
			"tool root %q digest %s != pinned %s",
			resolved,
			actual,
			tr.Digest,
		)
	}
	return nil
}

// ComputeToolRootDigest computes a deterministic SHA-256 hex digest covering
// every directory, symlink target, file mode, size, and file content byte
// beneath dir. Rejects empty paths and host "/".
func ComputeToolRootDigest(dir string) (string, error) {
	// Reject empty paths, host "/", and non-directory paths.
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || !filepath.IsAbs(clean) || clean == "/" {
		return "", errors.Wrapf(ErrToolRootInvalid, "invalid tool root %q", dir)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", errors.Wrapf(ErrToolRootInvalid, "resolve %q: %v", clean, err)
	}
	if filepath.Clean(resolved) == "/" {
		return "", errors.Wrap(ErrToolRootInvalid, "resolved path aliases host /")
	}

	// Collect all relative entries in deterministic lexicographical order.
	var relPaths []string
	if err := filepath.WalkDir(resolved, func(p string, d fs.DirEntry, walkErr error) error {
		// Propagate walk errors and skip the root directory itself.
		if walkErr != nil {
			return walkErr
		}
		if p == resolved {
			return nil
		}

		// Record the normalized slash-separated relative path.
		rel, err := filepath.Rel(resolved, p)
		if err != nil {
			return err
		}
		relPaths = append(relPaths, filepath.ToSlash(rel))
		return nil
	}); err != nil {
		return "", err
	}
	if len(relPaths) == 0 {
		return "", errors.Wrapf(ErrToolRootInvalid, "tool root %q is empty", resolved)
	}
	slices.Sort(relPaths)

	// Stream each entry's metadata and payload bytes into one SHA-256 digest.
	h := sha256.New()
	buf := make([]byte, 128*1024)
	for _, rel := range relPaths {
		full := filepath.Join(resolved, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			return "", err
		}
		mode := info.Mode()
		_, _ = h.Write([]byte(rel + "\x00" + strconv.FormatUint(uint64(mode), 8) + "\x00"))
		switch {
		case mode.IsDir():
			_, _ = h.Write([]byte("dir\x00"))
		case mode&os.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return "", err
			}
			_, _ = h.Write([]byte("lnk:" + target + "\x00"))
		case mode.IsRegular():
			_, _ = h.Write([]byte("reg:" + strconv.FormatInt(info.Size(), 10) + "\x00"))
			f, err := os.Open(full)
			if err != nil {
				return "", err
			}
			_, copyErr := io.CopyBuffer(h, f, buf)
			_ = f.Close()
			if copyErr != nil {
				return "", copyErr
			}
			_, _ = h.Write([]byte("\x00"))
		default:
			return "", errors.Wrapf(ErrToolRootInvalid, "unsupported entry %q mode %s", rel, mode.String())
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// isSHA256Hex reports whether s is a 64-character lowercase hexadecimal string.
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
