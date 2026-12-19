package os_build

import "slices"

// TreeDiff compares two verified UnixFS output manifests for build parity.
type TreeDiff struct {
	// Identical is true when no unnormalized differences exist between A and B.
	Identical bool
	// OnlyInA lists paths present only in manifest A.
	OnlyInA []string
	// OnlyInB lists paths present only in manifest B.
	OnlyInB []string
	// Changed lists paths whose content SHA-256 or symlink target differed.
	Changed []string
	// ModeChanged lists paths whose content matched but POSIX mode differed.
	ModeChanged []string
	// Normalized lists paths whose differences were explicitly accepted by the
	// caller's PathNormalizer (for example, documented volatile timestamps).
	Normalized []string
}

// PathNormalizer reports whether a content difference between two entries at
// path is an explicitly accounted volatile-byte difference.
type PathNormalizer func(path string, a, b ArtifactEntry) bool

// CompareUnixFSTrees compares two verified manifests by path, content digest,
// symlink target, and file mode, optionally applying normalizer to volatile files.
func CompareUnixFSTrees(a, b *TreeManifest, normalizer PathNormalizer) *TreeDiff {
	// Index manifest A and B entries by relative path.
	mapA := make(map[string]ArtifactEntry, len(a.Entries))
	for _, e := range a.Entries {
		mapA[e.Path] = e
	}
	mapB := make(map[string]ArtifactEntry, len(b.Entries))
	for _, e := range b.Entries {
		mapB[e.Path] = e
	}

	// Classify added, removed, changed, mode-changed, and normalized paths.
	diff := &TreeDiff{}
	for p, ea := range mapA {
		eb, ok := mapB[p]
		if !ok {
			diff.OnlyInA = append(diff.OnlyInA, p)
			continue
		}
		if ea.SHA256 != eb.SHA256 || ea.SymlinkTarget != eb.SymlinkTarget || ea.Size != eb.Size {
			if normalizer != nil && normalizer(p, ea, eb) {
				diff.Normalized = append(diff.Normalized, p)
			} else {
				diff.Changed = append(diff.Changed, p)
			}
			continue
		}
		if ea.Mode != eb.Mode {
			diff.ModeChanged = append(diff.ModeChanged, p)
		}
	}
	for p := range mapB {
		if _, ok := mapA[p]; !ok {
			diff.OnlyInB = append(diff.OnlyInB, p)
		}
	}

	// Sort all diff slices deterministically and compute overall parity flag.
	slices.Sort(diff.OnlyInA)
	slices.Sort(diff.OnlyInB)
	slices.Sort(diff.Changed)
	slices.Sort(diff.ModeChanged)
	slices.Sort(diff.Normalized)
	diff.Identical = len(diff.OnlyInA) == 0 &&
		len(diff.OnlyInB) == 0 &&
		len(diff.Changed) == 0 &&
		len(diff.ModeChanged) == 0
	return diff
}
