package os_sources

import (
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// ImmutableRootPolicy defines how a staged distribution root must be reconciled
// with Spacewave OS's immutable read-only / and persistent /data layout.
type ImmutableRootPolicy struct {
	// ImmutableRoot requires / to be mounted read-only at runtime.
	ImmutableRoot bool
	// PersistentDataPath is the persistent writable volume mountpoint (default "data").
	PersistentDataPath string
	// RequiredMountpoints lists paths that must exist or be created as bind/tmpfs
	// targets inside the immutable root.
	RequiredMountpoints []string
	// WritablePaths lists paths redirected to tmpfs or /data at boot so an
	// immutable root never needs read-write mutations.
	WritablePaths []string
	// AllowedInitSystems lists init systems accepted by this profile.
	AllowedInitSystems []string
	// ForbiddenUpgradePaths lists in-place host upgrade triggers that must be
	// masked or absent on deployed machines.
	ForbiddenUpgradePaths []string
	// RequirePackageDBInRoot requires the distribution's native package database
	// to be staged inside the root tree itself.
	RequirePackageDBInRoot bool
}

// DefaultImmutableRootPolicy returns the standard Spacewave OS immutable root
// and /data persistence policy.
func DefaultImmutableRootPolicy() ImmutableRootPolicy {
	return ImmutableRootPolicy{
		ImmutableRoot:      true,
		PersistentDataPath: "data",
		RequiredMountpoints: []string{
			"etc/resolv.conf",
			"var/lib/spacewave",
			"etc/spacewave/grant",
			"data",
		},
		WritablePaths: []string{
			"tmp",
			"run",
			"var/log",
			"var/tmp",
			"data",
		},
		AllowedInitSystems: []string{
			"spacewave-init",
			"systemd",
			"openrc",
			"busybox",
		},
		ForbiddenUpgradePaths: []string{
			"etc/cron.daily/apt-compat",
			"lib/systemd/system/apt-daily-upgrade.timer",
			"usr/lib/systemd/system/apt-daily-upgrade.timer",
		},
		RequirePackageDBInRoot: true,
	}
}

// ReconcileRootEntries inspects staged file ownership, services, and package DB
// against policy and produces an explicit ReconciliationReport.
func ReconcileRootEntries(
	policy ImmutableRootPolicy,
	files []FileOwnership,
	services []ServiceUnit,
	pkgDB PackageDBSpec,
) (*ReconciliationReport, error) {
	// Build a path lookup set for fast existence checks across staged files.
	pathSet := make(map[string]FileOwnership, len(files))
	for _, f := range files {
		clean := strings.TrimPrefix(strings.TrimSpace(f.Path), "/")
		pathSet[clean] = f
	}
	report := &ReconciliationReport{
		WritableRedirects: make(map[string]string, len(policy.WritablePaths)),
	}

	// Identify the init system present in the staged root.
	report.DetectedInitSystem = detectInitSystem(pathSet, services)
	if len(policy.AllowedInitSystems) > 0 && report.DetectedInitSystem != "" {
		if !slices.Contains(policy.AllowedInitSystems, report.DetectedInitSystem) {
			report.Diagnostics = append(report.Diagnostics, "unsupported init system "+report.DetectedInitSystem)
			return report, errors.Wrapf(ErrReconciliationFailed, "init system %q not allowed", report.DetectedInitSystem)
		}
	}

	// Verify the native package database is preserved inside the staged root.
	if policy.RequirePackageDBInRoot {
		dbPrefix := strings.Trim(pkgDB.RootRelativePath, "/")
		if dbPrefix == "" || pkgDB.EntryCount <= 0 {
			report.Diagnostics = append(report.Diagnostics, "package database missing from staged root")
			return report, errors.Wrap(ErrReconciliationFailed, "package database must be preserved inside staged root")
		}
		foundDB := false
		for p := range pathSet {
			if p == dbPrefix || strings.HasPrefix(p, dbPrefix+"/") {
				foundDB = true
				break
			}
		}
		if !foundDB {
			report.Diagnostics = append(report.Diagnostics, "package database path absent: "+dbPrefix)
			return report, errors.Wrapf(ErrReconciliationFailed, "package database path %q absent from staged root", dbPrefix)
		}
		report.PackageDBVerified = true
	}

	// Map writable runtime paths to tmpfs or /data so / stays read-only.
	for _, wp := range policy.WritablePaths {
		clean := strings.Trim(wp, "/")
		if clean == "" {
			continue
		}
		if clean == "tmp" || clean == "run" || clean == "var/tmp" {
			report.WritableRedirects[clean] = "tmpfs"
		} else {
			report.WritableRedirects[clean] = "/" + strings.Trim(policy.PersistentDataPath, "/") + "/" + clean
		}
	}

	// Record required Spacewave mountpoints and mask forbidden in-place updaters.
	for _, mp := range policy.RequiredMountpoints {
		clean := strings.Trim(mp, "/")
		report.EnsuredMountpoints = append(report.EnsuredMountpoints, clean)
	}
	for _, forbidden := range policy.ForbiddenUpgradePaths {
		clean := strings.Trim(forbidden, "/")
		if _, exists := pathSet[clean]; exists {
			report.MaskedServices = append(report.MaskedServices, clean)
		}
	}
	slices.Sort(report.EnsuredMountpoints)
	slices.Sort(report.MaskedServices)
	report.Passed = true
	return report, nil
}

// detectInitSystem infers the init system from staged binaries and service units.
func detectInitSystem(pathSet map[string]FileOwnership, services []ServiceUnit) string {
	// Check ordered path markers from Spacewave init through distro inits.
	markers := [][2]string{
		{"workload", "spacewave-init"},
		{"sbin/spacewave-init", "spacewave-init"},
		{"usr/lib/systemd/systemd", "systemd"},
		{"lib/systemd/systemd", "systemd"},
		{"sbin/openrc-init", "openrc"},
		{"usr/bin/openrc", "openrc"},
		{"bin/busybox", "busybox"},
		{"usr/bin/busybox", "busybox"},
	}
	for _, m := range markers {
		if _, ok := pathSet[m[0]]; ok {
			return m[1]
		}
	}
	for _, svc := range services {
		if svc.InitSystem != "" {
			return svc.InitSystem
		}
	}
	return "spacewave-init"
}
