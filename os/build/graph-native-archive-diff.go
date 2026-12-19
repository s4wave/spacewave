package os_build

import "slices"

// ArchiveDiff summarizes parity differences between two inspected rootfs archives.
type ArchiveDiff struct {
	// Identical is true when no unnormalized entry, content, or mode differs.
	Identical bool
	// OnlyInA lists paths present only in archive A.
	OnlyInA []string
	// OnlyInB lists paths present only in archive B.
	OnlyInB []string
	// Changed lists paths whose kind, size, SHA-256, or link target differed.
	Changed []string
	// ModeChanged lists paths whose content matched but POSIX permissions differed.
	ModeChanged []string
	// Normalized lists paths whose differences were explicitly accepted by a normalizer.
	Normalized []string
}

// ArchiveNormalizer reports whether a difference at path between entries a and b
// is an explicitly documented volatile difference (for example, build timestamp).
type ArchiveNormalizer func(path string, a, b ArchiveEntry) bool

// CompareArchives compares two inspected rootfs entry slices by path, kind,
// content digest, link targets, and POSIX mode.
func CompareArchives(a, b []ArchiveEntry, normalizer ArchiveNormalizer) *ArchiveDiff {
	// Index both entry sets by normalized path.
	mapA := make(map[string]ArchiveEntry, len(a))
	for _, e := range a {
		mapA[e.Path] = e
	}
	mapB := make(map[string]ArchiveEntry, len(b))
	for _, e := range b {
		mapB[e.Path] = e
	}

	// Classify missing, changed, mode-changed, and normalized paths.
	diff := &ArchiveDiff{}
	for p, ea := range mapA {
		eb, ok := mapB[p]
		if !ok {
			diff.OnlyInA = append(diff.OnlyInA, p)
			continue
		}
		if ea.Kind != eb.Kind || ea.Size != eb.Size || ea.SHA256 != eb.SHA256 ||
			ea.SymlinkTarget != eb.SymlinkTarget || ea.LinkTarget != eb.LinkTarget {
			if normalizer != nil && normalizer(p, ea, eb) {
				diff.Normalized = append(diff.Normalized, p)
			} else {
				diff.Changed = append(diff.Changed, p)
			}
			continue
		}
		if ea.Mode != eb.Mode {
			if normalizer != nil && normalizer(p, ea, eb) {
				diff.Normalized = append(diff.Normalized, p)
			} else {
				diff.ModeChanged = append(diff.ModeChanged, p)
			}
		}
	}
	for p := range mapB {
		if _, ok := mapA[p]; !ok {
			diff.OnlyInB = append(diff.OnlyInB, p)
		}
	}

	// Sort every diff bucket deterministically and set overall parity.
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
