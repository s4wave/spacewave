package os_sources_buildroot

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/csv"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// Provider implements os_sources.Provider for direct Buildroot configurations
// (supporting standalone Buildroot exports as well as Spacewave OS board and
// root/kernel outputs).
type Provider struct{}

// NewProvider constructs a Buildroot system source provider.
func NewProvider() *Provider {
	return &Provider{}
}

// Kind returns ProviderBuildroot.
func (p *Provider) Kind() os_sources.ProviderKind {
	return os_sources.ProviderBuildroot
}

// SupportedRoles returns every Spacewave OS output role Buildroot can supply.
func (p *Provider) SupportedRoles() []os_sources.OutputRole {
	return []os_sources.OutputRole{
		os_sources.OutputRoleBaseRoot,
		os_sources.OutputRoleKernel,
		os_sources.OutputRoleModules,
		os_sources.OutputRoleFirmware,
		os_sources.OutputRoleDeviceTrees,
		os_sources.OutputRoleBootloader,
		os_sources.OutputRoleInitramfsInputs,
	}
}

// CanSupplyBoardAdapter returns true because Buildroot can build board boot
// loaders, firmware, device trees, kernels, and initramfs inputs directly.
func (p *Provider) CanSupplyBoardAdapter() bool {
	return true
}

// Resolve verifies pinned Buildroot revision, defconfig/Linux config digests,
// and show-info JSON, checks defconfig architecture and libc ABI against the
// target profile, parses the full show-info package DAG, and returns a frozen
// LockedPlan with source Kconfig editability preserved.
func (p *Provider) Resolve(ctx context.Context, req *os_sources.ResolveRequest) (*os_sources.LockedPlan, error) {
	// Validate request, target profile, and pinned Buildroot inputs.
	_ = ctx
	cfg, err := validateResolveRequest(req)
	if err != nil {
		return nil, err
	}
	defDigest, showDigest, linuxDigest, err := verifyPinnedConfigDigests(cfg)
	if err != nil {
		return nil, err
	}

	// Enforce Buildroot defconfig architecture and libc ABI compatibility.
	if err := checkDefconfigArchAndABI(cfg.DefconfigRaw, req.Profile.Arch, req.Profile.UserspaceABI); err != nil {
		return nil, err
	}
	if cfg.BootProtocol != "" && req.Profile.BootProtocol != "" && cfg.BootProtocol != req.Profile.BootProtocol {
		return nil, errors.Wrapf(os_sources.ErrBootProtocolMismatch, "buildroot boot protocol %s mismatches profile %s", cfg.BootProtocol, req.Profile.BootProtocol)
	}

	// Parse real Buildroot show-info JSON DAG and optional Linux kernel config.
	pkgs, err := ParseShowInfoGraph(cfg.ShowInfoJSON)
	if err != nil {
		return nil, err
	}
	linuxCfg := os_sources.ParseKernelConfig(cfg.LinuxConfigRaw)
	return buildBuildrootLockedPlan(req, cfg, pkgs, linuxCfg, defDigest, showDigest, linuxDigest), nil
}

// StagePlan verifies Buildroot output archive digests, injects the Buildroot
// package manifest into base_root, executes inside Forge Sandbox when wired,
// imports every owned role into Space UnixFS with ELF arch/ABI verification,
// and returns verified StagedOutputs.
func (p *Provider) StagePlan(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Validate LockedPlan and typed Buildroot StageConfig.
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	if sctx == nil || sctx.Engine == nil || sctx.Profile == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot stage context requires Engine and TargetProfile")
	}
	cfg, ok := sctx.Config.(*StageConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot StagePlan requires *buildroot.StageConfig")
	}

	// Enforce fail-closed production sandbox mode vs explicit fixture-only mode.
	useSandbox, err := sctx.RequireSandboxOrFixture(cfg.ToolRoot)
	if err != nil {
		return nil, err
	}

	// Parse optional packages-file-list.txt and verify/stage every owned role.
	pathOwners := parsePackagesFileList(cfg.PackagesFileList)
	manifestCSV, err := buildManifestCSV(plan.Packages)
	if err != nil {
		return nil, err
	}
	licenses := collectBuildrootLicenses(plan.Packages)
	var outputs []*os_sources.StagedOutput
	for _, role := range plan.OwnedOutputs {
		out, err := stageBuildrootRole(ctx, plan, sctx, cfg, role, useSandbox, pathOwners, manifestCSV, licenses)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, out)
	}
	return outputs, nil
}

// validateResolveRequest checks required Buildroot pins before solving.
func validateResolveRequest(req *os_sources.ResolveRequest) (*ResolveConfig, error) {
	// Require non-nil request, profile, ResolveConfig, revision, and toolchain pin.
	if req == nil || req.Profile == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot resolve request requires target profile")
	}
	cfg, ok := req.Config.(*ResolveConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot Resolve requires *buildroot.ResolveConfig")
	}
	if strings.TrimSpace(cfg.BuildrootSnapshot.Revision) == "" {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot source revision pin is required")
	}
	if strings.TrimSpace(cfg.ToolchainPin) == "" {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot toolchain pin is required")
	}
	for _, ext := range cfg.ExternalTrees {
		if strings.TrimSpace(ext.Revision) == "" {
			return nil, errors.Wrapf(os_sources.ErrInvalidPin, "BR2_EXTERNAL tree %q requires revision pin", ext.Name)
		}
	}
	return cfg, nil
}

// verifyPinnedConfigDigests checks SHA-256 pins on defconfig, show-info, and
// optional Linux kernel config bytes.
func verifyPinnedConfigDigests(cfg *ResolveConfig) (string, string, string, error) {
	// Verify mandatory defconfig and show-info SHA-256 digests.
	defDigest, err := os_sources.VerifyDigestSHA256("buildroot defconfig", cfg.DefconfigRaw, cfg.DefconfigDigest)
	if err != nil {
		return "", "", "", err
	}
	showDigest, err := os_sources.VerifyDigestSHA256("buildroot show-info", cfg.ShowInfoJSON, cfg.ShowInfoDigest)
	if err != nil {
		return "", "", "", err
	}

	// Verify optional Linux kernel .config digest when present.
	linuxDigest := ""
	if len(cfg.LinuxConfigRaw) > 0 {
		linuxDigest, err = os_sources.VerifyDigestSHA256("buildroot linux.config", cfg.LinuxConfigRaw, cfg.LinuxConfigDigest)
		if err != nil {
			return "", "", "", err
		}
	}
	return defDigest, showDigest, linuxDigest, nil
}

// checkDefconfigArchAndABI verifies BR2_ architecture and C-library symbols in
// defconfig against the target profile, failing closed on any mismatch.
func checkDefconfigArchAndABI(defconfig []byte, wantArch os_sources.Arch, wantABI os_sources.UserspaceABI) error {
	// Parse active BR2_*=y options from defconfig.
	opts := parseBR2Options(defconfig)
	if detArch := detectBR2Arch(opts); detArch != "" && detArch != wantArch {
		return errors.Wrapf(os_sources.ErrArchMismatch, "buildroot defconfig selects arch %s, want %s", detArch, wantArch)
	}
	if detABI := detectBR2ABI(opts); detABI != "" && wantABI != os_sources.ABIStatic && detABI != wantABI {
		return errors.Wrapf(os_sources.ErrABIMismatch, "buildroot defconfig selects ABI %s, want %s", detABI, wantABI)
	}
	return nil
}

// parseBR2Options parses active BR2_* key=value lines from a Buildroot config.
func parseBR2Options(raw []byte) map[string]string {
	// Scan line by line ignoring comments and blank lines.
	opts := make(map[string]string)
	for rawLine := range bytes.Lines(raw) {
		line := string(bytes.TrimSpace(rawLine))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			opts[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return opts
}

// detectBR2Arch maps Buildroot BR2_ architecture flags to canonical Arch.
func detectBR2Arch(opts map[string]string) os_sources.Arch {
	// Match standard Buildroot architecture selection symbols.
	if opts["BR2_x86_64"] == "y" {
		return os_sources.ArchAMD64
	}
	if opts["BR2_aarch64"] == "y" {
		return os_sources.ArchARM64
	}
	if opts["BR2_riscv"] == "y" {
		return os_sources.ArchRISCV64
	}
	if opts["BR2_arm"] == "y" {
		return os_sources.ArchARMHF
	}
	return ""
}

// detectBR2ABI maps Buildroot toolchain C-library flags to UserspaceABI.
func detectBR2ABI(opts map[string]string) os_sources.UserspaceABI {
	if opts["BR2_TOOLCHAIN_USES_GLIBC"] == "y" || opts["BR2_TOOLCHAIN_BUILDROOT_GLIBC"] == "y" {
		return os_sources.ABIGlibc
	}
	if opts["BR2_TOOLCHAIN_USES_MUSL"] == "y" || opts["BR2_TOOLCHAIN_BUILDROOT_MUSL"] == "y" {
		return os_sources.ABIMusl
	}
	return ""
}

// buildBuildrootLockedPlan builds the verified LockedPlan for Buildroot.
func buildBuildrootLockedPlan(
	req *os_sources.ResolveRequest,
	cfg *ResolveConfig,
	pkgs []ShowInfoPackage,
	linuxCfg map[string]string,
	defDigest, showDigest, linuxDigest string,
) *os_sources.LockedPlan {
	// Convert show-info packages into deterministic PackageRecord entries.
	records := make([]os_sources.PackageRecord, 0, len(pkgs))
	pkgDigests := make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		role := os_sources.OutputRoleBaseRoot
		if p.Name == "linux" {
			role = os_sources.OutputRoleKernel
		} else if strings.Contains(p.Name, "firmware") {
			role = os_sources.OutputRoleFirmware
		}
		records = append(records, os_sources.PackageRecord{
			Name:     p.Name,
			Version:  p.Version,
			Arch:     string(req.Profile.Arch),
			Filename: p.SourceFilename,
			SHA256:   p.DownloadSHA256,
			Depends:  slices.Clone(p.Dependencies),
			License:  p.Licenses,
			Role:     role,
		})
		if p.DownloadSHA256 != "" {
			pkgDigests[p.Name] = p.DownloadSHA256
		}
	}

	// Assemble pinned snapshots, metadata digests, and verification timestamp.
	snaps := append([]os_sources.RepoSnapshotPin{cfg.BuildrootSnapshot}, cfg.ExternalTrees...)
	metaDigests := map[string]string{"defconfig": defDigest, "show-info.json": showDigest}
	if linuxDigest != "" {
		metaDigests["linux.config"] = linuxDigest
	}
	now := req.Now
	if now.IsZero() {
		now = time.Unix(1700000000, 0).UTC()
	}

	// Default owned roles and boot protocol from target profile when unset.
	owned := slices.Clone(req.OwnedOutputs)
	if len(owned) == 0 {
		owned = []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}
	}
	bootProto := cfg.BootProtocol
	if bootProto == "" {
		bootProto = req.Profile.BootProtocol
	}
	plan := &os_sources.LockedPlan{
		Provider:              os_sources.ProviderBuildroot,
		EntryLevel:            req.EntryLevel,
		TargetArch:            req.Profile.Arch,
		TargetABI:             req.Profile.UserspaceABI,
		BootProtocol:          bootProto,
		OwnedOutputs:          owned,
		Packages:              records,
		KernelRelease:         cfg.KernelRelease,
		KernelConfigMode:      os_sources.KernelConfigModeSourceKconfig,
		PublishedKernelConfig: linuxCfg,
		Reproducible:          true,
		Pins: os_sources.SourcePin{
			Provider:             os_sources.ProviderBuildroot,
			Snapshots:            snaps,
			ConfigDigest:         defDigest,
			ToolchainPin:         cfg.ToolchainPin,
			ContainerImageDigest: cfg.ContainerImageDigest,
		},
		Trust: os_sources.TrustEvidence{
			Provider:          os_sources.ProviderBuildroot,
			Verified:          true,
			Scheme:            "digest-pin",
			MetadataDigests:   metaDigests,
			PackageDigests:    pkgDigests,
			VerifiedAt:        now.UTC(),
			ReleaseAuthorized: false,
		},
	}
	plan.PlanDigest = plan.ComputeDigest()
	return plan
}

// stageBuildrootRole verifies one Buildroot role archive, optionally stages
// through a live Forge Sandbox, imports into Space UnixFS, and returns StagedOutput.
func stageBuildrootRole(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	cfg *StageConfig,
	role os_sources.OutputRole,
	useSandbox bool,
	pathOwners map[string]string,
	manifestCSV []byte,
	licenses []os_sources.LicenseRecord,
) (*os_sources.StagedOutput, error) {
	// Verify the pinned SHA-256 digest of the role archive before touching bytes.
	rawArchive, ok := cfg.RoleArchives[role]
	if !ok || len(rawArchive) == 0 {
		return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "buildroot missing archive for role %s", role)
	}
	if _, err := os_sources.VerifyDigestSHA256("buildroot "+string(role), rawArchive, cfg.RoleArchiveDigests[role]); err != nil {
		return nil, err
	}

	// Stage through Forge Sandbox (streaming UnixFS->UnixFS) or fixture-only mode.
	objKey := "os-sources/buildroot/" + string(role) + "-" + plan.PlanDigest[:12]
	importOpts := os_sources.TarImportOptions{
		Provider:          os_sources.ProviderBuildroot,
		DefaultPackage:    "buildroot",
		PathPackageOwners: pathOwners,
		ExpectedArch:      plan.TargetArch,
		ExpectedABI:       plan.TargetABI,
		Limits:            sctx.Limits,
		Timestamp:         sctx.Now,
	}
	var imported *os_sources.ImportedTree
	var err error
	if useSandbox {
		var handle *os_sources.StageTreeHandle
		handle, err = runBuildrootSandboxPass(ctx, sctx, cfg, role, rawArchive, manifestCSV)
		if err != nil {
			return nil, err
		}
		imported, err = os_sources.ImportTarFromUnixFS(ctx, sctx.Engine, objKey, handle.RootRef, "role.tar", importOpts)
	} else {
		stageTar := rawArchive
		if role == os_sources.OutputRoleBaseRoot {
			stageTar, err = appendManifestToTar(rawArchive, "etc/buildroot-packages-manifest.csv", manifestCSV, sctx.Limits.Effective())
			if err != nil {
				return nil, err
			}
		}
		imported, err = os_sources.ImportTarToUnixFS(ctx, sctx.Engine, objKey, bytes.NewReader(stageTar), importOpts)
	}
	if err != nil {
		return nil, err
	}

	// Merge published kernel config and reconcile immutable root when base_root.
	mergedKCfg := maps.Clone(plan.PublishedKernelConfig)
	if mergedKCfg == nil {
		mergedKCfg = make(map[string]string)
	}
	maps.Copy(mergedKCfg, imported.KernelConfig)
	pkgDB, reconcile, err := reconcileBuildrootBaseRoot(plan, sctx, role, imported)
	if err != nil {
		return nil, err
	}

	// Fill fallback target metadata and return the verified StagedOutput.
	detArch := imported.DetectedArch
	if detArch == "" {
		detArch = plan.TargetArch
	}
	detABI := imported.DetectedABI
	if detABI == "" {
		detABI = plan.TargetABI
	}
	krel := imported.KernelRelease
	if krel == "" {
		krel = plan.KernelRelease
	}
	return &os_sources.StagedOutput{
		Provider:              os_sources.ProviderBuildroot,
		Role:                  role,
		CanSupplyBoardAdapter: true,
		PlanDigest:            plan.PlanDigest,
		UnixFSObjectKey:       objKey,
		UnixFSRootRef:         imported.RootRef.MarshalString(),
		ManifestDigest:        imported.ManifestDigest,
		TotalBytes:            imported.TotalBytes,
		FileCount:             imported.FileCount,
		DetectedArch:          detArch,
		DetectedABI:           detABI,
		BootProtocol:          plan.BootProtocol,
		KernelRelease:         krel,
		KernelConfigMode:      os_sources.KernelConfigModeSourceKconfig,
		KernelConfig:          mergedKCfg,
		DetectedDrivers:       imported.DetectedDrivers,
		DetectedFirmware:      imported.DetectedFirmware,
		Packages:              slices.Clone(plan.Packages),
		PackageDB:             pkgDB,
		Licenses:              slices.Clone(licenses),
		Services:              imported.Services,
		FileOwners:            imported.FileOwners,
		Trust:                 plan.Trust,
		Reconciliation:        reconcile,
		SandboxIsolated:       true,
	}, nil
}

// runBuildrootSandboxPass unpacks and repacks a Buildroot role archive inside
// a validated offline Forge Sandbox (bwrap, NETWORK_MODE_NONE, tmpfs scratch).
func runBuildrootSandboxPass(
	ctx context.Context,
	sctx *os_sources.StageContext,
	cfg *StageConfig,
	role os_sources.OutputRole,
	rawArchive []byte,
	manifestCSV []byte,
) (*os_sources.StageTreeHandle, error) {
	// Store verified input archive and manifest under a unique ULID input key.
	inFiles := map[string][]byte{
		"input.tar":    rawArchive,
		"manifest.csv": manifestCSV,
	}
	ts := time.Unix(1700000000, 0).UTC()
	inRef, err := os_sources.StoreBytesMapToUnixFS(ctx, sctx.Engine, "os-sources/buildroot/in-"+string(role)+"-"+ulid.NewULID(), inFiles, ts)
	if err != nil {
		return nil, err
	}

	// Execute deterministic extraction and repacking inside /tmp/stage-root.
	inject := ""
	if role == os_sources.OutputRoleBaseRoot {
		inject = "mkdir -p /tmp/stage-root/etc && cp /tmp/in/br/manifest.csv /tmp/stage-root/etc/buildroot-packages-manifest.csv\n"
	}
	script := "set -eu\nmkdir -p /tmp/stage-root /tmp/out/staged\n" +
		"tar -xf /tmp/in/br/input.tar -C /tmp/stage-root\n" +
		inject +
		"tar --sort=name --mtime='@1700000000' --owner=0 --group=0 --numeric-owner -cf /tmp/out/staged/role.tar -C /tmp/stage-root .\n"
	return sctx.SandboxRunner.RunStage(ctx, &os_sources.SandboxStageRequest{
		SpaceID:     sctx.SpaceID,
		StepName:    "buildroot-" + role.StepSlug(),
		ToolRoot:    cfg.ToolRoot,
		InputRefs:   map[string]*block.BlockRef{"br": inRef},
		Entrypoint:  []string{"/bin/sh", "-ec", script},
		OutputTrees: []string{"staged"},
	})
}

// reconcileBuildrootBaseRoot attaches the Buildroot package manifest DB spec
// and runs Spacewave OS immutable-root reconciliation when required.
func reconcileBuildrootBaseRoot(
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	role os_sources.OutputRole,
	imported *os_sources.ImportedTree,
) (os_sources.PackageDBSpec, *os_sources.ReconciliationReport, error) {
	// Skip package DB and reconciliation checks for non-base_root outputs.
	if role != os_sources.OutputRoleBaseRoot {
		return os_sources.PackageDBSpec{}, nil, nil
	}
	pkgDB := os_sources.PackageDBSpec{
		Format:           "buildroot-manifest",
		RootRelativePath: "etc/buildroot-packages-manifest.csv",
		EntryCount:       len(plan.Packages),
	}
	if plan.EntryLevel != os_sources.EntryLevelSpacewaveOS {
		return pkgDB, nil, nil
	}
	reconcile, err := os_sources.ReconcileRootEntries(sctx.Profile.RootPolicy, imported.FileOwners, imported.Services, pkgDB)
	return pkgDB, reconcile, err
}

// appendManifestToTar copies an existing tar archive in one pass and appends
// entryPath when absent without touching host disk.
func appendManifestToTar(rawTar []byte, entryPath string, content []byte, limits os_sources.StageLimits) ([]byte, error) {
	// Stream every existing entry from rawTar with bounded CopyN into output tar.
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	tr := tar.NewReader(bytes.NewReader(rawTar))
	ts := time.Unix(1700000000, 0).UTC()
	hasManifest := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "read buildroot rootfs tar")
		}
		if strings.TrimPrefix(hdr.Name, "./") == entryPath {
			hasManifest = true
		}
		if hdr.Size < 0 || hdr.Size > limits.MaxFileBytes {
			return nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "buildroot file %q exceeds max file bytes", hdr.Name)
		}
		outHdr := *hdr
		outHdr.ModTime = ts
		if err := tw.WriteHeader(&outHdr); err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := io.CopyN(tw, tr, hdr.Size); err != nil {
				return nil, err
			}
		}
	}

	// Append the package manifest entry when not already present in rawTar.
	if !hasManifest {
		if err := tw.WriteHeader(&tar.Header{Name: entryPath, Mode: 0o644, Size: int64(len(content)), ModTime: ts}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(content); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// parsePackagesFileList parses Buildroot's packages-file-list.txt ("pkg,./path").
func parsePackagesFileList(raw []byte) map[string]string {
	// Split each comma-separated line into package name and clean root-relative path.
	owners := make(map[string]string)
	for line := range bytes.Lines(raw) {
		pkg, rel, ok := strings.Cut(string(line), ",")
		if !ok {
			continue
		}
		clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rel), "./"), "/")
		if clean != "" {
			owners[clean] = strings.TrimSpace(pkg)
		}
	}
	return owners
}

// buildManifestCSV formats resolved Buildroot packages as a deterministic CSV.
func buildManifestCSV(pkgs []os_sources.PackageRecord) ([]byte, error) {
	// Write one row per package, quoting fields such as comma-separated licenses.
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	rows := [][]string{{"package", "version", "license"}}
	for _, p := range pkgs {
		rows = append(rows, []string{p.Name, p.Version, p.License})
	}
	if err := w.WriteAll(rows); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// collectBuildrootLicenses converts resolved Buildroot packages to LicenseRecords.
func collectBuildrootLicenses(pkgs []os_sources.PackageRecord) []os_sources.LicenseRecord {
	out := make([]os_sources.LicenseRecord, 0, len(pkgs))
	for _, p := range pkgs {
		if p.License == "" {
			continue
		}
		out = append(out, os_sources.LicenseRecord{
			Package:    p.Name,
			Version:    p.Version,
			Expression: p.License,
		})
	}
	return out
}

var _ os_sources.Provider = (*Provider)(nil)
