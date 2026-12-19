package os_build

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"github.com/pkg/errors"
)

// toolRootCacheKey identifies one verified resolved ToolRoot path and digest pin.
type toolRootCacheKey struct {
	// resolvedPath is the symlink-resolved absolute host directory path.
	resolvedPath string
	// digest is the pinned 64-char SHA-256 hex digest of the ToolRoot contents.
	digest string
}

// ToolRootVerifier verifies digest-pinned ToolRoots without unbounded
// full-content rereads across repeated graph plans by caching verified
// (resolvedPath, digest) entries keyed on a full Lstat metadata fingerprint.
// Any added, removed, replaced, chmodded, or modified entry misses the cache
// and triggers full ToolRoot.Verify so tampering always fails closed.
type ToolRootVerifier struct {
	// mtx guards fingerprints.
	mtx sync.Mutex
	// fingerprints maps verified (resolvedPath, digest) pairs to their last
	// verified Lstat metadata fingerprint.
	fingerprints map[toolRootCacheKey]string
}

// NewToolRootVerifier constructs an isolated, bounded ToolRootVerifier instance.
func NewToolRootVerifier() *ToolRootVerifier {
	return &ToolRootVerifier{
		fingerprints: make(map[toolRootCacheKey]string),
	}
}

// Reset clears all cached metadata fingerprints so subsequent Verify calls
// perform a full content hash pass.
func (v *ToolRootVerifier) Reset() {
	if v == nil {
		return
	}
	v.mtx.Lock()
	clear(v.fingerprints)
	v.mtx.Unlock()
}

// Verify validates tr and reuses a verified Lstat metadata fingerprint when
// unchanged, falling back to full ToolRoot.Verify on first use or any drift.
func (v *ToolRootVerifier) Verify(tr *ToolRoot) error {
	// Fall back directly to uncached verification when receiver is nil.
	if v == nil {
		return tr.Verify()
	}

	// Validate static path and digest format before touching disk.
	if err := tr.ValidatePath(); err != nil {
		return err
	}

	// Resolve symlinks and confirm HostPath points to a real non-root directory.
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

	// Compute a metadata-only Lstat fingerprint with zero file content reads.
	fingerprint, err := computeToolRootStatFingerprint(resolved)
	if err != nil {
		return errors.Wrapf(ErrToolRootInvalid, "fingerprint tool root %q: %v", resolved, err)
	}

	// Return immediately on an exact verified metadata cache hit.
	key := toolRootCacheKey{resolvedPath: resolved, digest: tr.Digest}
	v.mtx.Lock()
	cachedFP, ok := v.fingerprints[key]
	v.mtx.Unlock()
	if ok && cachedFP == fingerprint {
		return nil
	}

	// Perform full content verification on first use or any metadata drift.
	if err := tr.Verify(); err != nil {
		v.mtx.Lock()
		delete(v.fingerprints, key)
		v.mtx.Unlock()
		return err
	}

	// Recompute fingerprint after full verify and record the verified entry.
	postFP, err := computeToolRootStatFingerprint(resolved)
	if err != nil {
		return errors.Wrapf(ErrToolRootInvalid, "post-verify fingerprint tool root %q: %v", resolved, err)
	}
	if postFP != fingerprint {
		return errors.Wrapf(ErrToolRootDigestMismatch, "tool root %q mutated during verification", resolved)
	}
	v.mtx.Lock()
	v.fingerprints[key] = postFP
	v.mtx.Unlock()
	return nil
}

// computeToolRootStatFingerprint hashes sorted relative paths and Lstat
// metadata (mode, size, mtime, ctime, inode, symlink target) without reading
// regular file payloads.
func computeToolRootStatFingerprint(resolved string) (string, error) {
	// Collect all relative entries under resolved in deterministic sorted order.
	var relPaths []string
	if err := filepath.WalkDir(resolved, func(p string, _ fs.DirEntry, walkErr error) error {
		// Propagate traversal errors and skip the root directory itself.
		if walkErr != nil {
			return walkErr
		}
		if p == resolved {
			return nil
		}

		// Record the normalized slash-separated path relative to resolved.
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

	// Hash Lstat metadata and symlink targets for every entry.
	h := sha256.New()
	for _, rel := range relPaths {
		full := filepath.Join(resolved, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			return "", err
		}
		mode := info.Mode()
		ctimeNS, ino := toolRootStatExtra(info)
		_, _ = h.Write([]byte(
			rel + "\x00" +
				strconv.FormatUint(uint64(mode), 8) + "\x00" +
				strconv.FormatInt(info.Size(), 10) + "\x00" +
				strconv.FormatInt(info.ModTime().UnixNano(), 10) + "\x00" +
				strconv.FormatInt(ctimeNS, 10) + "\x00" +
				strconv.FormatUint(ino, 10) + "\x00",
		))
		if mode&os.ModeSymlink != 0 {
			target, err := os.Readlink(full)
			if err != nil {
				return "", err
			}
			_, _ = h.Write([]byte("lnk:" + target + "\x00"))
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
