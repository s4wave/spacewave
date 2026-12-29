package bldr_sandbox

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"slices"

	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
)

// manifestDigestDomain domain-separates the canonical SHA-256 digest of a
// SandboxBuildBundle.
const manifestDigestDomain = "spacewave-sandbox-build-bundle-v1"

// EntryDigest returns the 32-byte SHA-256 digest of a regular artifact file's
// contents.
func EntryDigest(data []byte) []byte {
	sum := sha256.Sum256(data)
	return slices.Clone(sum[:])
}

// ComputeManifestDigest computes the deterministic 32-byte SHA-256 digest over
// bundle's format version, manifest metadata, entrypoint, dependencies,
// web_pkgs, and dist/assets entry tables.
func ComputeManifestDigest(bundle *SandboxBuildBundle) []byte {
	// Initialize the domain-separated hasher and hash schema and manifest metadata.
	h := sha256.New()
	writeLenBytes(h, []byte(manifestDigestDomain))
	writeUint32(h, bundle.GetFormatVersion())
	writeManifestMeta(h, bundle.GetManifestMeta())
	writeLenString(h, bundle.GetEntrypoint())

	// Hash dependency IDs and declared static web packages.
	deps := bundle.GetDeps()
	writeCount(h, len(deps))
	for _, dep := range deps {
		writeLenString(h, dep)
	}
	webPkgs := bundle.GetWebPkgs()
	writeCount(h, len(webPkgs))
	for _, wp := range webPkgs {
		writeLenString(h, wp.GetPath())
		pkgIDs := wp.GetPkgIds()
		writeCount(h, len(pkgIDs))
		for _, id := range pkgIDs {
			writeLenString(h, id)
		}
	}

	// Hash the sorted dist and assets entry tables and finalize on the stack.
	writeEntries(h, bundle.GetDistEntries())
	writeEntries(h, bundle.GetAssetsEntries())
	var sum [sha256.Size]byte
	return slices.Clone(h.Sum(sum[:0]))
}

// writeManifestMeta writes all canonical ManifestMeta fields into h.
func writeManifestMeta(h hash.Hash, meta *bldr_manifest.ManifestMeta) {
	// Write scalar metadata fields with explicit length framing.
	writeLenString(h, meta.GetManifestId())
	writeLenString(h, meta.GetBuildType())
	writeLenString(h, meta.GetPlatformId())
	writeUint64(h, meta.GetRev())
	writeLenString(h, meta.GetDescription())
	var bg byte
	if meta.GetBackground() {
		bg = 1
	}
	_, _ = h.Write([]byte{bg})

	// Write Flowgraph node type hints and World operation type hints.
	nodeTypes := meta.GetNodeTypeIds()
	writeCount(h, len(nodeTypes))
	for _, id := range nodeTypes {
		writeLenString(h, id)
	}
	opTypes := meta.GetOpTypeIds()
	writeCount(h, len(opTypes))
	for _, id := range opTypes {
		writeLenString(h, id)
	}
}

// writeEntries writes a length-prefixed slice of SandboxBuildEntry records into h.
func writeEntries(h hash.Hash, entries []*SandboxBuildEntry) {
	writeCount(h, len(entries))
	for _, e := range entries {
		writeLenString(h, e.GetPath())
		writeUint32(h, e.GetMode())
		writeUint64(h, e.GetSize())
		writeLenBytes(h, e.GetSha256())
	}
}

// writeCount writes a non-negative slice or string length into h as big-endian uint64.
func writeCount(h hash.Hash, n int) {
	if n < 0 {
		writeUint64(h, 0)
		return
	}
	writeUint64(h, uint64(n))
}

// writeUint32 writes a big-endian uint32 into h.
func writeUint32(h hash.Hash, v uint32) {
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], v)
	_, _ = h.Write(buf[:])
}

// writeUint64 writes a big-endian uint64 into h.
func writeUint64(h hash.Hash, v uint64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], v)
	_, _ = h.Write(buf[:])
}

// writeLenString writes a length-prefixed UTF-8 string into h.
func writeLenString(h hash.Hash, s string) {
	writeCount(h, len(s))
	_, _ = h.Write([]byte(s))
}

// writeLenBytes writes a length-prefixed byte slice into h.
func writeLenBytes(h hash.Hash, b []byte) {
	writeCount(h, len(b))
	_, _ = h.Write(b)
}
