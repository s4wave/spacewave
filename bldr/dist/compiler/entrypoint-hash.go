//go:build !js

package bldr_dist_compiler

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"hash"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// entrypointVolumeHashPrefix salts the embedded volume so the entrypoint
// directory name is not a raw digest of assets.kvfile.
const entrypointVolumeHashPrefix = "bldr hash assets.kvfile Fri May  3 21:35:53 PDT 2024 embedded volume"

// entrypointPkgsHashPrefix separates staged web package bytes from the volume
// in the entrypoint directory digest.
const entrypointPkgsHashPrefix = "bldr entrypoint pkgs"

// entrypointDirHash names the web entrypoint directory from the embedded
// volume and every file in the staged pkgs tree. A change to either changes
// the name, so /entrypoint/<name>/pkgs/ is never reused for different bytes.
func entrypointDirHash(volume []byte, pkgs fs.FS) (string, error) {
	// Salt and hash the volume the same way the release build streams it.
	h := sha256.New()
	_, _ = h.Write([]byte(entrypointVolumeHashPrefix))
	_, _ = h.Write(volume)
	return finishEntrypointDirHash(h, pkgs)
}

// finishEntrypointDirHash mixes pkgs into a hasher that already holds the
// volume and returns the directory name.
func finishEntrypointDirHash(h hash.Hash, pkgs fs.FS) (string, error) {
	if err := hashEntrypointPkgs(h, pkgs); err != nil {
		return "", err
	}
	return encodeEntrypointHash(h.Sum(nil)), nil
}

// encodeEntrypointHash returns the 8-character directory name for sum.
func encodeEntrypointHash(sum []byte) string {
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum)[:8])
}

// hashEntrypointPkgs writes every file under pkgs into h, in slash-path order.
// A nil tree adds only the section marker, so the name still differs from a
// volume-only digest.
func hashEntrypointPkgs(h hash.Hash, pkgs fs.FS) error {
	// Separate package bytes from the volume salt.
	_, _ = h.Write([]byte(entrypointPkgsHashPrefix))
	if pkgs == nil {
		return nil
	}

	// Collect regular files so the digest does not depend on walk order.
	var paths []string
	err := fs.WalkDir(pkgs, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		paths = append(paths, name)
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(paths)

	// Length-prefix each path and body so adjacent files cannot alias.
	for _, name := range paths {
		data, err := fs.ReadFile(pkgs, name)
		if err != nil {
			return err
		}
		writeHashChunk(h, []byte(path.Clean(name)))
		writeHashChunk(h, data)
	}
	return nil
}

// writeHashChunk writes len(data) and data. sha256.Write never fails.
func writeHashChunk(h hash.Hash, data []byte) {
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(data)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(data)
}
