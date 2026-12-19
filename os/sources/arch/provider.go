package os_sources_arch

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// schemeArchPackageOpenPGP identifies trust verification where the pacman sync
// DB is unsigned and every staged package must verify a detached signature.
const schemeArchPackageOpenPGP = "arch-package-openpgp"

// Provider implements os_sources.Provider for Arch Linux signed sync databases
// and atomic coherent pacman transaction staging into Space UnixFS.
type Provider struct{}

// NewProvider returns an Arch Linux system source provider.
func NewProvider() *Provider {
	return &Provider{}
}

// Kind returns ProviderArch.
func (p *Provider) Kind() os_sources.ProviderKind {
	return os_sources.ProviderArch
}

// SupportedRoles returns the Spacewave OS output roles Arch Linux can supply.
func (p *Provider) SupportedRoles() []os_sources.OutputRole {
	return []os_sources.OutputRole{
		os_sources.OutputRoleBaseRoot,
		os_sources.OutputRoleKernel,
		os_sources.OutputRoleModules,
		os_sources.OutputRoleFirmware,
	}
}

// CanSupplyBoardAdapter returns false because Arch package sets do not replace
// board firmware, bootloader configuration, or Spacewave initramfs adapters.
func (p *Provider) CanSupplyBoardAdapter() bool {
	return false
}

// Resolve cryptographically verifies the signed Arch pacman sync database,
// parses package descriptors, solves a single coherent atomic transaction,
// checks optional explicit pins, and returns a frozen LockedPlan.
func (p *Provider) Resolve(ctx context.Context, req *os_sources.ResolveRequest) (*os_sources.LockedPlan, error) {
	// Validate request, pinned keyring, Arch target architecture, and owned roles.
	cfg, archName, err := validateArchResolveRequest(req)
	if err != nil {
		return nil, err
	}
	verifier := req.Verifier
	if verifier == nil {
		verifier = os_sources.NewCompositeTrustVerifier()
	}

	// Verify optional sync DB SHA-256 pin and detached sync DB signature when present.
	if cfg.SyncDBSHA256 != "" {
		if _, err := os_sources.VerifyDigestSHA256("arch sync.db", cfg.SyncDBRaw, cfg.SyncDBSHA256); err != nil {
			return nil, err
		}
	}
	var keyIDs []string
	var scheme string
	if len(cfg.SyncDBSig) > 0 {
		keyID, verScheme, err := verifier.VerifyDetached(ctx, cfg.SyncDBRaw, cfg.SyncDBSig, cfg.Snapshot.Keyring)
		if err != nil {
			return nil, err
		}
		keyIDs = []string{keyID}
		scheme = verScheme
	} else {
		scheme = schemeArchPackageOpenPGP
		keyIDs = collectKeyringKeyIDs(cfg.Snapshot.Keyring)
	}

	// Parse sync DB entries and solve one coherent atomic pacman transaction.
	entries, err := ParseSyncDB(cfg.SyncDBRaw)
	if err != nil {
		return nil, err
	}
	ordered, depEdges, err := resolveTransaction(entries, cfg.RequestedPackages, archName)
	if err != nil {
		return nil, err
	}

	// Require valid base64 %PGPSIG% on every package when sync DB is unsigned.
	var extraMeta map[string]string
	if len(cfg.SyncDBSig) == 0 {
		extraMeta, err = collectArchPackagePGPSigs(ordered)
		if err != nil {
			return nil, err
		}
	}
	records, pkgDigests, kernelRel, err := buildArchPackageRecords(ordered, depEdges, cfg.PinnedArtifacts)
	if err != nil {
		return nil, err
	}
	return buildArchLockedPlan(req, cfg, keyIDs, scheme, extraMeta, records, pkgDigests, kernelRel), nil
}

// StagePlan verifies every .pkg.tar.* SHA-256 (and optional detached signature)
// before unpacking, stages the coherent transaction into a disposable root
// (via Forge Sandbox when wired, never touching host / or host /var/lib/pacman),
// writes /var/lib/pacman/local/<name>-<ver>/{desc,files} inside the staged root,
// imports into Space UnixFS with ELF arch/ABI checks, and reconciles base_root.
func (p *Provider) StagePlan(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Validate plan and StageConfig before verifying package blobs.
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	if sctx == nil || sctx.Engine == nil || sctx.Profile == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "arch StagePlan requires Engine and TargetProfile")
	}
	cfg, ok := sctx.Config.(*StageConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "arch StagePlan requires *arch.StageConfig")
	}
	verifier := sctx.Verifier
	if verifier == nil {
		verifier = os_sources.NewCompositeTrustVerifier()
	}

	// Enforce fail-closed production sandbox mode vs explicit fixture-only mode.
	useSandbox, err := sctx.RequireSandboxOrFixture(cfg.ToolRoot)
	if err != nil {
		return nil, err
	}
	if useSandbox {
		return stageArchViaForgeSandboxStreaming(ctx, plan, cfg, verifier, sctx)
	}

	// Fixture-only path: verify every .pkg.tar.* digest and optional signature.
	archives, err := verifyAndParseArchPkgs(ctx, plan, cfg, verifier)
	if err != nil {
		return nil, err
	}
	bundle, err := stageArchPkgsToRoleTars(plan, archives, sctx.Limits.Effective())
	if err != nil {
		return nil, err
	}
	return importArchRoleOutputs(ctx, plan, sctx, bundle)
}

// validateArchResolveRequest checks pins, architecture, and role constraints.
func validateArchResolveRequest(req *os_sources.ResolveRequest) (*ResolveConfig, string, error) {
	// Require target profile, ResolveConfig, and Arch target architecture.
	if req == nil || req.Profile == nil {
		return nil, "", errors.Wrap(os_sources.ErrInvalidPin, "arch resolve request requires target profile")
	}
	cfg, ok := req.Config.(*ResolveConfig)
	if !ok || cfg == nil {
		return nil, "", errors.Wrap(os_sources.ErrInvalidPin, "arch Resolve requires *arch.ResolveConfig")
	}
	archName := req.Profile.Arch.ArchLinuxArch()
	if archName == "" {
		return nil, "", errors.Wrapf(os_sources.ErrArchMismatch, "unsupported Arch architecture for %s", req.Profile.Arch)
	}

	// Enforce pinned keyring, sync DB trust mode, and non-board output ownership.
	if len(cfg.Snapshot.Keyring) == 0 || len(cfg.SyncDBRaw) == 0 {
		return nil, "", errors.Wrap(os_sources.ErrUntrustedSignature, "arch snapshot requires pinned keyring and sync DB")
	}
	if len(cfg.SyncDBSig) == 0 && !cfg.AllowUnsignedSyncDBWithSignedPackages {
		return nil, "", errors.Wrap(os_sources.ErrUntrustedSignature, "arch snapshot requires signed sync DB or AllowUnsignedSyncDBWithSignedPackages")
	}
	for _, role := range req.OwnedOutputs {
		if role.IsBoardAdapterRole() {
			return nil, "", errors.Wrapf(os_sources.ErrRootOnlyBoardReplace, "arch cannot own board adapter role %s", role)
		}
	}
	return cfg, archName, nil
}

// buildArchPackageRecords enforces optional artifact pins and builds records.
func buildArchPackageRecords(
	ordered []PackageEntry,
	depEdges map[string][]string,
	pins map[string]os_sources.ArtifactPin,
) ([]os_sources.PackageRecord, map[string]string, string, error) {
	// Convert each resolved package checking explicit SHA-256 and version pins.
	records := make([]os_sources.PackageRecord, 0, len(ordered))
	digests := make(map[string]string, len(ordered))
	kernelRel := ""
	for _, e := range ordered {
		if pin, ok := pins[e.Name]; ok {
			if pin.SHA256 != "" && !strings.EqualFold(pin.SHA256, e.SHA256) {
				return nil, nil, "", errors.Wrapf(os_sources.ErrDigestMismatch, "arch pinned SHA256 for %s disagrees with sync DB", e.Name)
			}
			if pin.Version != "" && pin.Version != e.Version {
				return nil, nil, "", errors.Wrapf(os_sources.ErrInvalidPin, "arch pinned version for %s disagrees with sync DB", e.Name)
			}
		}
		role := classifyArchPackageRole(e.Name)
		if role == os_sources.OutputRoleKernel && kernelRel == "" {
			switch {
			case strings.Contains(e.Version, ".arch"):
				kernelRel = strings.Replace(e.Version, ".arch", "-arch", 1)
			case strings.Contains(e.Version, "arch"):
				kernelRel = e.Version
			default:
				kernelRel = e.Version + "-arch"
			}
		}
		deps := slices.Clone(depEdges[e.Name])
		slices.Sort(deps)
		records = append(records, os_sources.PackageRecord{
			Name:          e.Name,
			Version:       e.Version,
			Arch:          e.Arch,
			Filename:      e.Filename,
			SHA256:        e.SHA256,
			InstalledSize: e.ISize,
			Depends:       deps,
			Provides:      slices.Clone(e.Provides),
			License:       strings.Join(e.Licenses, " AND "),
			Role:          role,
		})
		digests[e.Name] = e.SHA256
	}
	return records, digests, kernelRel, nil
}

// classifyArchPackageRole identifies Arch kernel and firmware packages.
func classifyArchPackageRole(name string) os_sources.OutputRole {
	if name == "linux" || name == "linux-lts" || name == "linux-zen" || name == "linux-hardened" {
		return os_sources.OutputRoleKernel
	}
	if strings.HasPrefix(name, "linux-firmware") {
		return os_sources.OutputRoleFirmware
	}
	return os_sources.OutputRoleBaseRoot
}

// collectKeyringKeyIDs returns the sorted, deduplicated non-empty key IDs from
// a pinned keyring.
func collectKeyringKeyIDs(keyring []os_sources.KeyringPin) []string {
	// Extract non-empty key IDs and canonicalize their ordering.
	ids := make([]string, 0, len(keyring))
	for _, k := range keyring {
		if id := strings.TrimSpace(k.KeyID); id != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// collectArchPackagePGPSigs validates that every resolved package carries a
// non-empty valid base64 %PGPSIG% and returns MetadataDigests entries for them.
func collectArchPackagePGPSigs(ordered []PackageEntry) (map[string]string, error) {
	// Decode each package's %PGPSIG% to fail closed on missing or invalid base64.
	sigs := make(map[string]string, len(ordered))
	for _, e := range ordered {
		rawSig := strings.TrimSpace(e.PGPSig)
		if rawSig == "" {
			return nil, errors.Wrapf(os_sources.ErrUntrustedSignature, "arch package %s missing %%PGPSIG%%", e.Name)
		}
		decoded, err := base64.StdEncoding.DecodeString(rawSig)
		if err != nil || len(decoded) == 0 {
			return nil, errors.Wrapf(os_sources.ErrUntrustedSignature, "arch package %s has invalid base64 %%PGPSIG%%", e.Name)
		}
		sigs["pgpsig:"+e.Name] = rawSig
	}
	return sigs, nil
}

// buildArchLockedPlan freezes the verified Arch LockedPlan.
func buildArchLockedPlan(
	req *os_sources.ResolveRequest,
	cfg *ResolveConfig,
	keyIDs []string,
	scheme string,
	extraMeta map[string]string,
	records []os_sources.PackageRecord,
	pkgDigests map[string]string,
	kernelRel string,
) *os_sources.LockedPlan {
	// Hash verified sync DB and set prebuilt kernel config mode when owned.
	dbSum := sha256.Sum256(cfg.SyncDBRaw)
	dbDigest := hex.EncodeToString(dbSum[:])
	now := req.Now
	if now.IsZero() {
		now = time.Unix(1700000000, 0).UTC()
	}
	owned := slices.Clone(req.OwnedOutputs)
	if len(owned) == 0 {
		owned = []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}
	}

	// Build LockedPlan with verified trust evidence and deterministic PlanDigest.
	metaDigests := make(map[string]string, 1+len(extraMeta))
	metaDigests["sync.db"] = dbDigest
	maps.Copy(metaDigests, extraMeta)
	kMode := os_sources.KernelConfigMode("")
	if slices.Contains(owned, os_sources.OutputRoleKernel) || slices.Contains(owned, os_sources.OutputRoleModules) {
		kMode = os_sources.KernelConfigModePrebuiltPublished
	}
	plan := &os_sources.LockedPlan{
		Provider:         os_sources.ProviderArch,
		EntryLevel:       req.EntryLevel,
		TargetArch:       req.Profile.Arch,
		TargetABI:        req.Profile.UserspaceABI,
		OwnedOutputs:     owned,
		Packages:         records,
		KernelRelease:    kernelRel,
		KernelConfigMode: kMode,
		Reproducible:     true,
		Pins: os_sources.SourcePin{
			Provider:             os_sources.ProviderArch,
			Snapshots:            []os_sources.RepoSnapshotPin{cfg.Snapshot},
			ConfigDigest:         dbDigest,
			ContainerImageDigest: cfg.ContainerImageDigest,
		},
		Trust: os_sources.TrustEvidence{
			Provider:          os_sources.ProviderArch,
			Verified:          true,
			Scheme:            scheme,
			KeyIDs:            keyIDs,
			MetadataDigests:   metaDigests,
			PackageDigests:    pkgDigests,
			VerifiedAt:        now.UTC(),
			ReleaseAuthorized: false,
		},
	}
	plan.PlanDigest = plan.ComputeDigest()
	return plan
}

// verifyAndParseArchPkgs verifies every package SHA-256, optional detached
// signature, and .PKGINFO architecture before unpacking.
func verifyAndParseArchPkgs(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	cfg *StageConfig,
	verifier os_sources.TrustVerifier,
) ([]*PkgArchive, error) {
	// Extract keyring pins from plan for optional per-package signature checks.
	var keyring []os_sources.KeyringPin
	if len(plan.Pins.Snapshots) > 0 {
		keyring = plan.Pins.Snapshots[0].Keyring
	}
	wantArch := plan.TargetArch.ArchLinuxArch()
	archives := make([]*PkgArchive, 0, len(plan.Packages))

	// Verify digest, detached sig, and .PKGINFO arch for each package.
	for _, pkg := range plan.Packages {
		blob, err := verifyArchPkgBlob(ctx, plan, cfg, verifier, keyring, pkg)
		if err != nil {
			return nil, err
		}
		ar, err := ParsePkgArchive(blob)
		if err != nil {
			return nil, errors.Wrapf(err, "parse arch package %s", pkg.Name)
		}
		if pkgArch := firstVal(ar.PkgInfo["arch"]); pkgArch != "" && pkgArch != "any" && pkgArch != wantArch {
			return nil, errors.Wrapf(os_sources.ErrArchMismatch, "arch .PKGINFO for %s has arch %q, want %s", pkg.Name, pkgArch, wantArch)
		}
		archives = append(archives, ar)
	}
	return archives, nil
}

// verifyArchPkgBlob locates the package archive blob, verifies its SHA-256
// digest, and verifies its detached signature (required in arch-package-openpgp
// mode and optional in signed-DB mode).
func verifyArchPkgBlob(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	cfg *StageConfig,
	verifier os_sources.TrustVerifier,
	keyring []os_sources.KeyringPin,
	pkg os_sources.PackageRecord,
) ([]byte, error) {
	// Locate the package blob by filename, base filename, then name and verify SHA-256.
	blob, ok := cfg.PackageBlobs[pkg.Filename]
	if !ok {
		if base := path.Base(pkg.Filename); base != "" && base != "." {
			blob, ok = cfg.PackageBlobs[base]
		}
	}
	if !ok {
		blob, ok = cfg.PackageBlobs[pkg.Name]
	}
	if !ok || len(blob) == 0 {
		return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "missing arch package blob for %s (%s)", pkg.Name, pkg.Filename)
	}
	if _, err := os_sources.VerifyDigestSHA256("arch "+pkg.Name, blob, pkg.SHA256); err != nil {
		return nil, err
	}

	// Resolve detached signature from StageConfig or plan %PGPSIG% metadata.
	sig, hasSig, err := resolveArchPkgSig(plan, cfg.PackageSigs, pkg)
	if err != nil {
		return nil, err
	}
	if plan.Trust.Scheme == schemeArchPackageOpenPGP && !hasSig {
		return nil, errors.Wrapf(os_sources.ErrUntrustedSignature, "missing required package signature for arch package %s", pkg.Name)
	}
	if hasSig {
		if _, _, err := verifier.VerifyDetached(ctx, blob, sig, keyring); err != nil {
			return nil, err
		}
	}
	return blob, nil
}

// resolveArchPkgSig looks up a package's detached signature in StageConfig
// (by Filename then Name) and falls back to base64-decoding plan %PGPSIG%.
func resolveArchPkgSig(
	plan *os_sources.LockedPlan,
	sigs map[string][]byte,
	pkg os_sources.PackageRecord,
) ([]byte, bool, error) {
	// Prefer explicit detached signature bytes provided in StageConfig.
	if sig, ok := lookupPkgSig(sigs, pkg); ok {
		return sig, true, nil
	}
	encoded := strings.TrimSpace(plan.Trust.MetadataDigests["pgpsig:"+pkg.Name])
	if encoded == "" {
		return nil, false, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 {
		return nil, false, errors.Wrapf(os_sources.ErrUntrustedSignature, "invalid base64 %%PGPSIG%% in plan for arch package %s", pkg.Name)
	}
	return decoded, true, nil
}

// lookupPkgSig checks for an optional detached signature by filename or name.
func lookupPkgSig(sigs map[string][]byte, pkg os_sources.PackageRecord) ([]byte, bool) {
	// Look up detached signature by package filename first, then package name.
	if len(sigs) == 0 {
		return nil, false
	}
	if s, ok := sigs[pkg.Filename]; ok && len(s) > 0 {
		return s, true
	}
	if base := path.Base(pkg.Filename); base != "" && base != "." {
		if s, ok := sigs[base]; ok && len(s) > 0 {
			return s, true
		}
	}
	s, ok := sigs[pkg.Name]
	return s, ok && len(s) > 0
}

// firstVal returns s[0] when non-empty.
func firstVal(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// stagedArchBundle holds role-partitioned tar streams and ownership metadata.
type stagedArchBundle struct {
	// roleTars maps OutputRole to uncompressed deterministic tar bytes.
	roleTars map[os_sources.OutputRole][]byte
	// pathOwners maps clean root-relative path to owning Arch package name.
	pathOwners map[string]string
	// licenses records per-package licenses.
	licenses []os_sources.LicenseRecord
}

// stageArchPkgsToRoleTars stages verified Arch packages in fixture-only mode
// preserving /var/lib/pacman/local/<name>-<ver>/{desc,files}.
func stageArchPkgsToRoleTars(
	plan *os_sources.LockedPlan,
	archives []*PkgArchive,
	limits os_sources.StageLimits,
) (*stagedArchBundle, error) {
	// Open deterministic per-role tar writers without touching host /.
	wantKernel := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleKernel)
	wantMods := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleModules)
	wantFW := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleFirmware)
	roleBufs := make(map[os_sources.OutputRole]*bytes.Buffer, len(plan.OwnedOutputs))
	roleWriters := make(map[os_sources.OutputRole]*tar.Writer, len(plan.OwnedOutputs))
	for _, r := range plan.OwnedOutputs {
		var b bytes.Buffer
		roleBufs[r] = &b
		roleWriters[r] = tar.NewWriter(&b)
	}

	// Unpack every verified .pkg.tar.* in transaction order and write pacman local DB.
	pathOwners := make(map[string]string)
	var licenses []os_sources.LicenseRecord
	ts := time.Unix(1700000000, 0).UTC()
	for i, pkg := range plan.Packages {
		pkgFiles, err := unpackSingleArchPkg(pkg, archives[i], roleWriters, wantKernel, wantMods, wantFW, limits, ts, pathOwners)
		if err != nil {
			return nil, err
		}
		if baseTW, ok := roleWriters[os_sources.OutputRoleBaseRoot]; ok {
			if err := writePacmanLocalDB(baseTW, pkg, archives[i].InstallScript, pkgFiles, ts, pathOwners); err != nil {
				return nil, err
			}
		}
		licenses = append(licenses, os_sources.LicenseRecord{
			Package:    pkg.Name,
			Version:    pkg.Version,
			Expression: pkg.License,
		})
	}

	// Close all tar writers and return the staged bundle.
	roleTars := make(map[os_sources.OutputRole][]byte, len(roleWriters))
	for r, tw := range roleWriters {
		if err := tw.Close(); err != nil {
			return nil, err
		}
		roleTars[r] = roleBufs[r].Bytes()
	}
	return &stagedArchBundle{roleTars: roleTars, pathOwners: pathOwners, licenses: licenses}, nil
}

// unpackSingleArchPkg routes entries from one verified .pkg.tar.* to role writers.
func unpackSingleArchPkg(
	pkg os_sources.PackageRecord,
	ar *PkgArchive,
	roleWriters map[os_sources.OutputRole]*tar.Writer,
	wantKernel, wantMods, wantFW bool,
	limits os_sources.StageLimits,
	ts time.Time,
	pathOwners map[string]string,
) ([]string, error) {
	// Stream root entries routing Arch's usr/lib/modules/<kver>/vmlinuz cleanly.
	var pkgFiles []string
	tr := tar.NewReader(bytes.NewReader(ar.RootTarRaw))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return pkgFiles, nil
		}
		if err != nil {
			return nil, err
		}
		clean := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		if clean == "" || clean == "." {
			continue
		}
		if hdr.Size < 0 || hdr.Size > limits.MaxFileBytes {
			return nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "arch file %q exceeds max file bytes", clean)
		}
		dest := classifyArchPathRole(clean, wantKernel, wantMods, wantFW)
		tw, ok := roleWriters[dest]
		if !ok {
			continue
		}
		outHdr := *hdr
		outHdr.Name = clean
		outHdr.ModTime = ts
		if err := tw.WriteHeader(&outHdr); err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := io.CopyN(tw, tr, hdr.Size); err != nil {
				return nil, err
			}
		}
		pathOwners[clean] = pkg.Name
		pkgFiles = append(pkgFiles, clean)
	}
}

// writePacmanLocalDB writes /var/lib/pacman/local/<name>-<ver>/{desc,files,install}.
func writePacmanLocalDB(
	tw *tar.Writer,
	pkg os_sources.PackageRecord,
	installScript []byte,
	pkgFiles []string,
	ts time.Time,
	pathOwners map[string]string,
) error {
	// Format pacman local desc and sorted files list inside base_root.
	dir := "var/lib/pacman/local/" + pkg.Name + "-" + pkg.Version
	desc := "%NAME%\n" + pkg.Name + "\n\n%VERSION%\n" + pkg.Version + "\n\n%ARCH%\n" + pkg.Arch + "\n\n%SIZE%\n" + strconv.FormatInt(pkg.InstalledSize, 10) + "\n"
	if err := writeTarBytes(tw, dir+"/desc", []byte(desc), 0o644, ts); err != nil {
		return err
	}
	pathOwners[dir+"/desc"] = pkg.Name

	// Write sorted %FILES% manifest and optional preserved install hook.
	slices.Sort(pkgFiles)
	filesTxt := "%FILES%\n" + strings.Join(pkgFiles, "\n") + "\n"
	if err := writeTarBytes(tw, dir+"/files", []byte(filesTxt), 0o644, ts); err != nil {
		return err
	}
	pathOwners[dir+"/files"] = pkg.Name
	if len(installScript) > 0 {
		if err := writeTarBytes(tw, dir+"/install", installScript, 0o644, ts); err != nil {
			return err
		}
		pathOwners[dir+"/install"] = pkg.Name
	}
	return nil
}

// stageArchViaForgeSandboxStreaming verifies every package digest and optional
// signature, executes disposable Arch staging inside Forge Sandbox (bwrap,
// NETWORK_MODE_NONE), and streams staged/rootfs.tar directly from UnixFS into
// the final root tree without full-tar RAM buffering.
func stageArchViaForgeSandboxStreaming(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	cfg *StageConfig,
	verifier os_sources.TrustVerifier,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Verify every .pkg.tar.* SHA-256 and optional detached signature before staging.
	var keyring []os_sources.KeyringPin
	if len(plan.Pins.Snapshots) > 0 {
		keyring = plan.Pins.Snapshots[0].Keyring
	}
	inFiles := make(map[string][]byte, len(plan.Packages)+1)
	var orderLines []string
	var licenses []os_sources.LicenseRecord
	for i, pkg := range plan.Packages {
		blob, err := verifyArchPkgBlob(ctx, plan, cfg, verifier, keyring, pkg)
		if err != nil {
			return nil, err
		}
		fname := "pkg-" + strconv.Itoa(i) + ".pkg.tar.zst"
		inFiles[fname] = blob
		orderLines = append(orderLines, pkg.Name+" "+pkg.Version+" "+fname)
		licenses = append(licenses, os_sources.LicenseRecord{Package: pkg.Name, Version: pkg.Version, Expression: pkg.License})
	}

	// Store verified inputs under a unique ULID key and execute inside Forge Sandbox.
	inFiles["install.order"] = []byte(strings.Join(orderLines, "\n") + "\n")
	inRef, err := os_sources.StoreBytesMapToUnixFS(ctx, sctx.Engine, "os-sources/arch/in-"+ulid.NewULID(), inFiles, time.Unix(1700000000, 0).UTC())
	if err != nil {
		return nil, err
	}

	// Build the offline extraction script and run it inside Forge Sandbox.
	wantBase := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleBaseRoot)
	wantKernel := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleKernel)
	wantMods := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleModules)
	wantFW := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleFirmware)
	script := buildArchSandboxScript(wantBase)
	handle, err := sctx.SandboxRunner.RunStage(ctx, &os_sources.SandboxStageRequest{
		SpaceID:     sctx.SpaceID,
		StepName:    "arch-stage",
		ToolRoot:    cfg.ToolRoot,
		InputRefs:   map[string]*block.BlockRef{"pkgs": inRef},
		Entrypoint:  []string{"/bin/sh", "-ec", script},
		OutputTrees: []string{"staged"},
	})
	if err != nil {
		return nil, err
	}

	// Partition staged/rootfs.tar in one streaming pass into disjoint per-role UnixFS trees.
	roleObjKeys := make(map[os_sources.OutputRole]string, len(plan.OwnedOutputs))
	for _, role := range plan.OwnedOutputs {
		roleObjKeys[role] = "os-sources/arch/" + string(role) + "-" + plan.PlanDigest[:12]
	}
	importedByRole, err := os_sources.ImportRoleTreesFromUnixFS(
		ctx,
		sctx.Engine,
		handle.RootRef,
		"rootfs.tar",
		roleObjKeys,
		func(clean string) os_sources.OutputRole {
			return classifyArchPathRole(clean, wantKernel, wantMods, wantFW)
		},
		os_sources.TarImportOptions{
			Provider:       os_sources.ProviderArch,
			DefaultPackage: "arch",
			ExpectedArch:   plan.TargetArch,
			ExpectedABI:    plan.TargetABI,
			Limits:         sctx.Limits,
			Timestamp:      sctx.Now,
		},
	)
	if err != nil {
		return nil, err
	}

	// Construct one verified StagedOutput per owned role from its disjoint UnixFS tree.
	outputs := make([]*os_sources.StagedOutput, 0, len(plan.OwnedOutputs))
	for _, role := range plan.OwnedOutputs {
		out, oerr := buildArchStagedOutput(plan, sctx, role, roleObjKeys[role], importedByRole[role], licenses)
		if oerr != nil {
			return nil, oerr
		}
		outputs = append(outputs, out)
	}
	return outputs, nil
}

// importArchRoleOutputs imports staged role tars into Space UnixFS.
func importArchRoleOutputs(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	bundle *stagedArchBundle,
) ([]*os_sources.StagedOutput, error) {
	// Import every owned OutputRole tar into Space UnixFS.
	var outputs []*os_sources.StagedOutput
	for _, role := range plan.OwnedOutputs {
		rawTar, ok := bundle.roleTars[role]
		if !ok {
			continue
		}
		out, err := importSingleArchRole(ctx, plan, sctx, bundle, role, rawTar)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, out)
	}
	return outputs, nil
}

// importSingleArchRole imports one Arch role tar into Space UnixFS and
// enforces ELF arch/ABI verification and pacman local DB reconciliation.
func importSingleArchRole(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	bundle *stagedArchBundle,
	role os_sources.OutputRole,
	rawTar []byte,
) (*os_sources.StagedOutput, error) {
	// Stream role tar into UnixFS enforcing ELF arch, ABI, and size limits.
	objKey := "os-sources/arch/" + string(role) + "-" + plan.PlanDigest[:12]
	imported, err := os_sources.ImportTarToUnixFS(ctx, sctx.Engine, objKey, bytes.NewReader(rawTar), os_sources.TarImportOptions{
		Provider:          os_sources.ProviderArch,
		DefaultPackage:    "arch",
		PathPackageOwners: bundle.pathOwners,
		ExpectedArch:      plan.TargetArch,
		ExpectedABI:       plan.TargetABI,
		Limits:            sctx.Limits,
		Timestamp:         sctx.Now,
	})
	if err != nil {
		return nil, err
	}
	return buildArchStagedOutput(plan, sctx, role, objKey, imported, bundle.licenses)
}

// buildArchStagedOutput reconciles pacman local DB policy and returns StagedOutput.
func buildArchStagedOutput(
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	role os_sources.OutputRole,
	objKey string,
	imported *os_sources.ImportedTree,
	licenses []os_sources.LicenseRecord,
) (*os_sources.StagedOutput, error) {
	// Reconcile immutable root policy and /var/lib/pacman/local DB on base_root.
	pkgDB := os_sources.PackageDBSpec{}
	var reconcile *os_sources.ReconciliationReport
	if role == os_sources.OutputRoleBaseRoot {
		pkgDB = os_sources.PackageDBSpec{
			Format:           "pacman",
			RootRelativePath: "var/lib/pacman/local",
			EntryCount:       len(plan.Packages),
		}
		var err error
		reconcile, err = os_sources.ReconcileRootEntries(sctx.Profile.RootPolicy, imported.FileOwners, imported.Services, pkgDB)
		if err != nil {
			return nil, err
		}
	}

	// Fill fallback target metadata and return verified StagedOutput.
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
		Provider:              os_sources.ProviderArch,
		Role:                  role,
		CanSupplyBoardAdapter: false,
		PlanDigest:            plan.PlanDigest,
		UnixFSObjectKey:       objKey,
		UnixFSRootRef:         imported.RootRef.MarshalString(),
		ManifestDigest:        imported.ManifestDigest,
		TotalBytes:            imported.TotalBytes,
		FileCount:             imported.FileCount,
		DetectedArch:          detArch,
		DetectedABI:           detABI,
		KernelRelease:         krel,
		KernelConfigMode:      plan.KernelConfigMode,
		KernelConfig:          maps.Clone(imported.KernelConfig),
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

// classifyArchPathRole routes Arch kernel (/usr/lib/modules/<kver>/vmlinuz and
// config), module tree, firmware, and base_root paths cleanly.
func classifyArchPathRole(clean string, wantKernel, wantMods, wantFW bool) os_sources.OutputRole {
	// Route Arch's usr/lib/modules/<kver>/vmlinuz and boot/config-* to kernel role.
	if wantKernel {
		if strings.HasPrefix(clean, "boot/vmlinuz") || strings.HasPrefix(clean, "boot/bzImage") ||
			strings.HasPrefix(clean, "boot/Image") || strings.HasPrefix(clean, "boot/config-") ||
			strings.HasPrefix(clean, "boot/System.map") ||
			(strings.HasPrefix(clean, "usr/lib/modules/") && (strings.HasSuffix(clean, "/vmlinuz") || strings.HasSuffix(clean, "/config"))) {
			return os_sources.OutputRoleKernel
		}
	}
	if wantMods && (strings.HasPrefix(clean, "usr/lib/modules/") || strings.HasPrefix(clean, "lib/modules/")) {
		return os_sources.OutputRoleModules
	}
	if wantFW && (strings.HasPrefix(clean, "usr/lib/firmware/") || strings.HasPrefix(clean, "lib/firmware/")) {
		return os_sources.OutputRoleFirmware
	}
	return os_sources.OutputRoleBaseRoot
}

// buildArchSandboxScript builds the offline Bubblewrap extraction script,
// emitting pacman local DB metadata only when base_root is owned.
func buildArchSandboxScript(wantBase bool) string {
	// Extract each verified package archive into /tmp/stage-root deterministically.
	dbInit := "mkdir -p /tmp/stage-root /tmp/out/staged\n"
	dbWrite := ""
	if wantBase {
		dbInit = "mkdir -p /tmp/stage-root/var/lib/pacman/local /tmp/out/staged\n"
		dbWrite = "  dbdir=\"/tmp/stage-root/var/lib/pacman/local/$name-$ver\"\n" +
			"  mkdir -p \"$dbdir\"\n" +
			"  printf '%%NAME%%\\n%s\\n\\n%%VERSION%%\\n%s\\n' \"$name\" \"$ver\" > \"$dbdir/desc\"\n"
	}
	return "set -eu\n" +
		dbInit +
		"while read -r name ver pkgfile; do\n" +
		"  [ -z \"$name\" ] && continue\n" +
		"  tar --keep-directory-symlink --exclude='.PKGINFO' --exclude='.BUILDINFO' " +
		"--exclude='.MTREE' --exclude='.INSTALL' -xf \"/tmp/in/pkgs/$pkgfile\" -C /tmp/stage-root\n" +
		dbWrite +
		"done < /tmp/in/pkgs/install.order\n" +
		"tar --hard-dereference --sort=name --mtime='@1700000000' --owner=0 --group=0 --numeric-owner -cf /tmp/out/staged/rootfs.tar -C /tmp/stage-root .\n"
}

var _ os_sources.Provider = (*Provider)(nil)
