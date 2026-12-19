package os_sources

import (
	"cmp"
	"slices"
)

// ProviderComparison summarizes the package, size, service, license, and kernel
// Kconfig differences between two staged outputs (for example, comparing a
// SkiffOS/Buildroot root against a Debian root on the same QEMU board).
type ProviderComparison struct {
	// LeftProvider identifies the baseline provider.
	LeftProvider ProviderKind
	// RightProvider identifies the candidate provider.
	RightProvider ProviderKind
	// Role is the compared OutputRole.
	Role OutputRole
	// AddedPackages lists packages present in right but absent from left.
	AddedPackages []PackageRecord
	// RemovedPackages lists packages present in left but absent from right.
	RemovedPackages []PackageRecord
	// ChangedVersions lists packages present in both with differing versions.
	ChangedVersions []PackageVersionDiff
	// SizeDeltaBytes is right.TotalBytes - left.TotalBytes.
	SizeDeltaBytes int64
	// FileCountDelta is right.FileCount - left.FileCount.
	FileCountDelta int
	// AddedServices lists service names present only in right.
	AddedServices []string
	// RemovedServices lists service names present only in left.
	RemovedServices []string
	// AddedLicenses lists license expressions present only in right.
	AddedLicenses []string
	// RemovedLicenses lists license expressions present only in left.
	RemovedLicenses []string
	// ShowLinuxKconfig is true only when right uses a source-built kernel.
	ShowLinuxKconfig bool
	// OfferSwitchToSourceKernel is true when right uses a prebuilt kernel.
	OfferSwitchToSourceKernel bool
}

// CompareOutputs computes the deterministic package, size, service, license,
// and kernel-config comparison between baseline left and candidate right.
func CompareOutputs(left, right *StagedOutput) *ProviderComparison {
	// Compute package additions, removals, and version changes.
	comp := &ProviderComparison{
		LeftProvider:              left.Provider,
		RightProvider:             right.Provider,
		Role:                      right.Role,
		SizeDeltaBytes:            right.TotalBytes - left.TotalBytes,
		FileCountDelta:            right.FileCount - left.FileCount,
		ShowLinuxKconfig:          right.KernelConfigMode == KernelConfigModeSourceKconfig,
		OfferSwitchToSourceKernel: right.KernelConfigMode == KernelConfigModePrebuiltPublished || right.KernelConfigMode == KernelConfigModePrebuiltOpaque,
	}
	comparePackages(left.Packages, right.Packages, comp)
	comp.AddedServices, comp.RemovedServices = diffStringSets(serviceNames(left.Services), serviceNames(right.Services))
	comp.AddedLicenses, comp.RemovedLicenses = diffStringSets(licenseExpressions(left.Licenses), licenseExpressions(right.Licenses))
	return comp
}

// comparePackages populates package diff slices on comp in deterministic order.
func comparePackages(leftPkgs, rightPkgs []PackageRecord, comp *ProviderComparison) {
	// Index baseline and candidate packages by name.
	leftMap := make(map[string]PackageRecord, len(leftPkgs))
	for _, p := range leftPkgs {
		leftMap[p.Name] = p
	}
	rightMap := make(map[string]PackageRecord, len(rightPkgs))
	for _, p := range rightPkgs {
		rightMap[p.Name] = p
	}

	// Collect additions, version changes, and removals, then sort stably.
	for name, rp := range rightMap {
		lp, ok := leftMap[name]
		if !ok {
			comp.AddedPackages = append(comp.AddedPackages, rp)
		} else if lp.Version != rp.Version {
			comp.ChangedVersions = append(comp.ChangedVersions, PackageVersionDiff{
				Name:         name,
				LeftVersion:  lp.Version,
				RightVersion: rp.Version,
			})
		}
	}
	for name, lp := range leftMap {
		if _, ok := rightMap[name]; !ok {
			comp.RemovedPackages = append(comp.RemovedPackages, lp)
		}
	}
	slices.SortFunc(comp.AddedPackages, func(a, b PackageRecord) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(comp.RemovedPackages, func(a, b PackageRecord) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(comp.ChangedVersions, func(a, b PackageVersionDiff) int { return cmp.Compare(a.Name, b.Name) })
}

// serviceNames extracts sorted unique service names from units.
func serviceNames(units []ServiceUnit) map[string]struct{} {
	out := make(map[string]struct{}, len(units))
	for _, u := range units {
		if u.Name != "" {
			out[u.Name] = struct{}{}
		}
	}
	return out
}

// licenseExpressions extracts unique non-empty license expressions.
func licenseExpressions(records []LicenseRecord) map[string]struct{} {
	out := make(map[string]struct{}, len(records))
	for _, r := range records {
		if r.Expression != "" {
			out[r.Expression] = struct{}{}
		}
	}
	return out
}

// diffStringSets returns sorted elements added to right and removed from left.
func diffStringSets(left, right map[string]struct{}) ([]string, []string) {
	// Compute symmetric set difference in sorted order.
	var added, removed []string
	for k := range right {
		if _, ok := left[k]; !ok {
			added = append(added, k)
		}
	}
	for k := range left {
		if _, ok := right[k]; !ok {
			removed = append(removed, k)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}
