package os_build_showinfo

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"slices"
	"strconv"
)

// PackageNode represents one Buildroot package entry parsed from make show-info.
type PackageNode struct {
	// Name is the unique package identifier key in the show-info map.
	Name string
	// Type is the Buildroot package class such as target, host, or rootfs.
	Type string
	// Virtual reports whether the package is a Buildroot virtual package.
	Virtual bool
	// Version is the package version string.
	Version string
	// Licenses is the Buildroot license expression string.
	Licenses string
	// LicenseFiles lists license file paths relative to the package source tree.
	LicenseFiles []string
	// Redistributable reports whether Buildroot marks the package redistributable.
	Redistributable bool
	// DlDir is the Buildroot download subdirectory name.
	DlDir string
	// Downloads lists the source archives required by the package.
	Downloads []DownloadSource
	// Hashes lists the Buildroot hash file paths for the package.
	Hashes []string
	// Patches lists the patch file paths applied to the package.
	Patches []string
	// PackageDir is the package definition directory in Buildroot or an external tree.
	PackageDir string
	// StampDir is the Buildroot stamp directory for the package.
	StampDir string
	// SourceDir is the Buildroot source extraction directory for the package.
	SourceDir string
	// BuildDir is the Buildroot build directory for the package.
	BuildDir string
	// InstallTarget reports whether the package installs files into the target root.
	InstallTarget bool
	// InstallStaging reports whether the package installs files into the staging sysroot.
	InstallStaging bool
	// InstallImages reports whether the package installs files into the images directory.
	InstallImages bool
	// Dependencies lists the sorted direct dependency package names.
	Dependencies []string
	// ReverseDependencies lists the sorted direct dependent package names.
	ReverseDependencies []string
	// CPEID is the Common Platform Enumeration identifier when declared.
	CPEID string
	// IgnoreCVEs lists CVE identifiers explicitly ignored by the package.
	IgnoreCVEs []string
	// ReuseKey is the deterministic cache reuse key computed from inputs and predecessors.
	ReuseKey string
}

// InputDigest returns a deterministic SHA-256 hex digest of the package's own inputs.
func (n *PackageNode) InputDigest(pins *BuildPins) string {
	// Hash all non-patch metadata, install flags, downloads, hashes, and config digest.
	hasher := sha256.New()
	n.writeNonPatchInputs(hasher, pins)

	// Hash sorted patch paths paired with their pinned patch content digests.
	writeSortedStringsWithDigests(hasher, "patch", n.Patches, pinsPatchDigests(pins))
	return hex.EncodeToString(hasher.Sum(nil))
}

// nonPatchInputDigest hashes all package inputs except patches for invalidation classification.
func (n *PackageNode) nonPatchInputDigest(pins *BuildPins) string {
	hasher := sha256.New()
	n.writeNonPatchInputs(hasher, pins)
	return hex.EncodeToString(hasher.Sum(nil))
}

// patchInputDigest hashes sorted patch paths and their pinned patch digests.
func (n *PackageNode) patchInputDigest(pins *BuildPins) string {
	hasher := sha256.New()
	writeSortedStringsWithDigests(hasher, "patch", n.Patches, pinsPatchDigests(pins))
	return hex.EncodeToString(hasher.Sum(nil))
}

// writeNonPatchInputs writes metadata, flags, downloads, hashes, and package config to hasher.
func (n *PackageNode) writeNonPatchInputs(hasher hash.Hash, pins *BuildPins) {
	// Write core package identity, version, and licensing metadata.
	writeHashField(hasher, "name", n.Name)
	writeHashField(hasher, "type", n.Type)
	writeHashBool(hasher, "virtual", n.Virtual)
	writeHashField(hasher, "version", n.Version)
	writeHashField(hasher, "licenses", n.Licenses)
	writeHashBool(hasher, "redistributable", n.Redistributable)

	// Write Buildroot directory paths and vulnerability identifier metadata.
	writeHashField(hasher, "dl_dir", n.DlDir)
	writeHashField(hasher, "package_dir", n.PackageDir)
	writeHashField(hasher, "stamp_dir", n.StampDir)
	writeHashField(hasher, "source_dir", n.SourceDir)
	writeHashField(hasher, "build_dir", n.BuildDir)
	writeHashField(hasher, "cpe_id", n.CPEID)

	// Write installation target flags.
	writeHashBool(hasher, "install_target", n.InstallTarget)
	writeHashBool(hasher, "install_staging", n.InstallStaging)
	writeHashBool(hasher, "install_images", n.InstallImages)

	// Write sorted license files and ignored CVEs.
	writeSortedStrings(hasher, "license_file", n.LicenseFiles)
	writeSortedStrings(hasher, "ignore_cve", n.IgnoreCVEs)

	// Write sorted download sources paired with source digests and sorted URIs.
	downloads := sortedDownloads(n.Downloads)
	sourceDigests := pinsSourceDigests(pins)
	for i, dl := range downloads {
		prefix := "download." + strconv.Itoa(i)
		writeHashField(hasher, prefix+".source", dl.Source)
		writeHashField(hasher, prefix+".digest", sourceDigests[dl.Source])
		writeSortedStrings(hasher, prefix+".uri", dl.URIs)
	}

	// Write sorted hash files paired with their pinned digests and package config digest.
	writeSortedStringsWithDigests(hasher, "hash_file", n.Hashes, pinsHashFileDigests(pins))
	writeHashField(hasher, "package_config_digest", pinsPackageConfigDigests(pins)[n.Name])
}

// clone returns a deep copy of the package node with its own slice storage.
func (n *PackageNode) clone() *PackageNode {
	// Copy scalar fields and clone every string slice.
	cloned := *n
	cloned.LicenseFiles = slices.Clone(n.LicenseFiles)
	cloned.Hashes = slices.Clone(n.Hashes)
	cloned.Patches = slices.Clone(n.Patches)
	cloned.Dependencies = slices.Clone(n.Dependencies)
	cloned.ReverseDependencies = slices.Clone(n.ReverseDependencies)
	cloned.IgnoreCVEs = slices.Clone(n.IgnoreCVEs)

	// Clone each download entry and its URI slice.
	if len(n.Downloads) > 0 {
		cloned.Downloads = make([]DownloadSource, len(n.Downloads))
		for i, dl := range n.Downloads {
			cloned.Downloads[i] = DownloadSource{
				Source: dl.Source,
				URIs:   slices.Clone(dl.URIs),
			}
		}
	}
	return &cloned
}

// sortedDownloads returns a deterministic copy of downloads ordered by source and URIs.
func sortedDownloads(downloads []DownloadSource) []DownloadSource {
	// Clone each download entry and sort its URI list.
	out := make([]DownloadSource, len(downloads))
	for i, dl := range downloads {
		uris := slices.Clone(dl.URIs)
		slices.Sort(uris)
		out[i] = DownloadSource{
			Source: dl.Source,
			URIs:   uris,
		}
	}

	// Order download entries by source name, breaking ties by URI sequence.
	slices.SortFunc(out, func(a, b DownloadSource) int {
		if c := cmp.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		return slices.Compare(a.URIs, b.URIs)
	})
	return out
}

// writeSortedStrings sorts a copy of values and writes each entry into hasher.
func writeSortedStrings(hasher hash.Hash, label string, values []string) {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	for _, value := range sorted {
		writeHashField(hasher, label, value)
	}
}

// writeSortedStringsWithDigests sorts values and writes each value with its pinned digest.
func writeSortedStringsWithDigests(hasher hash.Hash, label string, values []string, digests map[string]string) {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	for _, value := range sorted {
		writeHashField(hasher, label, value)
		writeHashField(hasher, label+".digest", digests[value])
	}
}

// pinsPackageConfigDigests returns the package config digest map or nil when pins is nil.
func pinsPackageConfigDigests(pins *BuildPins) map[string]string {
	if pins == nil {
		return nil
	}
	return pins.PackageConfigDigests
}

// pinsPatchDigests returns the patch digest map or nil when pins is nil.
func pinsPatchDigests(pins *BuildPins) map[string]string {
	if pins == nil {
		return nil
	}
	return pins.PatchDigests
}

// pinsHashFileDigests returns the hash file digest map or nil when pins is nil.
func pinsHashFileDigests(pins *BuildPins) map[string]string {
	if pins == nil {
		return nil
	}
	return pins.HashFileDigests
}

// pinsSourceDigests returns the source digest map or nil when pins is nil.
func pinsSourceDigests(pins *BuildPins) map[string]string {
	if pins == nil {
		return nil
	}
	return pins.SourceDigests
}
