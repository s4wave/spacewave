package os_sources_debian

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// Provider implements os_sources.Provider for Debian APT repositories and
// disposable sandboxed dpkg staging.
type Provider struct{}

// NewProvider returns a Debian APT system source provider.
func NewProvider() *Provider {
	return &Provider{}
}

// Kind returns ProviderDebian.
func (p *Provider) Kind() os_sources.ProviderKind {
	return os_sources.ProviderDebian
}

// SupportedRoles returns the Spacewave OS output roles Debian can supply.
// Debian is a distribution provider and does not replace board boot adapters.
func (p *Provider) SupportedRoles() []os_sources.OutputRole {
	return []os_sources.OutputRole{
		os_sources.OutputRoleBaseRoot,
		os_sources.OutputRoleKernel,
		os_sources.OutputRoleModules,
		os_sources.OutputRoleFirmware,
	}
}

// CanSupplyBoardAdapter returns false because Debian packages do not replace
// board firmware, bootloader configuration, or Spacewave initramfs adapters.
func (p *Provider) CanSupplyBoardAdapter() bool {
	return false
}

// Resolve cryptographically verifies the signed Debian Release/InRelease
// snapshot, verifies the Packages index SHA-256 against Release, resolves all
// transitive dependencies deterministically, and returns a frozen LockedPlan.
func (p *Provider) Resolve(ctx context.Context, req *os_sources.ResolveRequest) (*os_sources.LockedPlan, error) {
	// Validate request, target profile, and typed Debian ResolveConfig.
	cfg, debArch, err := validateResolveRequest(req)
	if err != nil {
		return nil, err
	}
	verifier := req.Verifier
	if verifier == nil {
		verifier = os_sources.NewCompositeTrustVerifier()
	}

	// Verify cryptographic signature over InRelease or Release+ReleaseSig.
	relBody, keyID, scheme, err := verifyReleaseSignature(ctx, verifier, cfg)
	if err != nil {
		return nil, err
	}
	rel, err := ParseRelease(relBody)
	if err != nil {
		return nil, err
	}
	if err := checkReleaseTarget(rel, cfg, debArch); err != nil {
		return nil, err
	}

	// Verify Packages index SHA-256 against signed Release table before parsing.
	idxPath := strings.TrimPrefix(strings.TrimSpace(cfg.PackagesIndexPath), "./")
	idxEntry, ok := rel.SHA256[idxPath]
	if !ok {
		return nil, errors.Wrapf(os_sources.ErrDigestMismatch, "Packages index %q absent from signed Release SHA256 table", idxPath)
	}
	idxDigest, err := os_sources.VerifyDigestSHA256("debian "+idxPath, cfg.PackagesIndexRaw, idxEntry.Digest)
	if err != nil {
		return nil, err
	}

	// Parse Packages index, run APT dependency solver, and enforce explicit artifact pins.
	entries, err := ParsePackagesIndex(cfg.PackagesIndexRaw)
	if err != nil {
		return nil, err
	}
	ordered, depEdges, err := resolvePackages(entries, cfg.RequestedPackages, debArch)
	if err != nil {
		return nil, err
	}
	pkgRecords, pkgDigests, kernelRel, err := buildResolvedPackageRecords(ordered, depEdges, cfg.PinnedArtifacts)
	if err != nil {
		return nil, err
	}

	// Assemble verified LockedPlan with trust evidence and deterministic PlanDigest.
	return buildDebianLockedPlan(req, cfg, relBody, idxPath, idxDigest, keyID, scheme, pkgRecords, pkgDigests, kernelRel), nil
}

// StagePlan verifies every .deb SHA-256 against plan, stages the packages into
// a disposable root (never mounting host / or running maintainer scripts on the
// host), preserves /var/lib/dpkg/status and info files inside the staged root,
// imports each owned role into Space UnixFS with ELF/ABI/s4fs verification,
// and returns verified StagedOutputs ready for AssembleHandoff.
func (p *Provider) StagePlan(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Validate the frozen LockedPlan and StageContext inputs.
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	if sctx == nil || sctx.Engine == nil || sctx.Profile == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "stage context requires Engine and TargetProfile")
	}
	cfg, ok := sctx.Config.(*StageConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "debian StagePlan requires *debian.StageConfig")
	}

	// Enforce fail-closed production sandbox mode vs explicit fixture-only mode.
	useSandbox, err := sctx.RequireSandboxOrFixture(cfg.ToolRoot)
	if err != nil {
		return nil, err
	}

	// Verify every .deb archive SHA-256 before staging or unpacking any bytes.
	if useSandbox {
		return stageDebsViaForgeSandboxStreaming(ctx, plan, cfg, sctx)
	}
	archives, err := verifyAndParseDebs(plan, cfg)
	if err != nil {
		return nil, err
	}
	staged, err := stageDebsToRoleTars(plan, archives, sctx.Limits.Effective())
	if err != nil {
		return nil, err
	}
	return importDebianRoleOutputs(ctx, plan, sctx, staged)
}

// validateResolveRequest validates req and extracts *ResolveConfig and Debian arch.
func validateResolveRequest(req *os_sources.ResolveRequest) (*ResolveConfig, string, error) {
	// Require non-nil request, profile, Debian arch, and ResolveConfig.
	if req == nil || req.Profile == nil {
		return nil, "", errors.Wrap(os_sources.ErrInvalidPin, "resolve request and target profile are required")
	}
	cfg, ok := req.Config.(*ResolveConfig)
	if !ok || cfg == nil {
		return nil, "", errors.Wrap(os_sources.ErrInvalidPin, "debian Resolve requires *debian.ResolveConfig")
	}
	debArch := req.Profile.Arch.DebianArch()
	if debArch == "" {
		return nil, "", errors.Wrapf(os_sources.ErrArchMismatch, "unsupported Debian arch for %s", req.Profile.Arch)
	}

	// Require a pinned keyring and forbid claiming board adapter roles.
	if len(cfg.Snapshot.Keyring) == 0 {
		return nil, "", errors.Wrap(os_sources.ErrUntrustedSignature, "debian snapshot requires pinned keyring")
	}
	for _, role := range req.OwnedOutputs {
		if role.IsBoardAdapterRole() {
			return nil, "", errors.Wrapf(os_sources.ErrRootOnlyBoardReplace, "debian cannot own board adapter role %s", role)
		}
	}
	return cfg, debArch, nil
}

// verifyReleaseSignature verifies InRelease or Release+ReleaseSig against the pinned keyring.
func verifyReleaseSignature(
	ctx context.Context,
	verifier os_sources.TrustVerifier,
	cfg *ResolveConfig,
) ([]byte, string, string, error) {
	// Verify clearsigned InRelease when provided.
	if len(cfg.InRelease) > 0 {
		body, keyID, err := verifier.VerifyClearsigned(ctx, cfg.InRelease, cfg.Snapshot.Keyring)
		if err != nil {
			return nil, "", "", err
		}
		return body, keyID, "clearsigned", nil
	}

	// Otherwise verify detached Release + ReleaseSig.
	if len(cfg.Release) == 0 || len(cfg.ReleaseSig) == 0 {
		return nil, "", "", errors.Wrap(os_sources.ErrUntrustedSignature, "debian requires signed InRelease or Release+ReleaseSig")
	}
	keyID, scheme, err := verifier.VerifyDetached(ctx, cfg.Release, cfg.ReleaseSig, cfg.Snapshot.Keyring)
	if err != nil {
		return nil, "", "", err
	}
	return cfg.Release, keyID, scheme, nil
}

// checkReleaseTarget verifies suite/codename and target architecture in Release.
func checkReleaseTarget(rel *ReleaseFile, cfg *ResolveConfig, debArch string) error {
	// Confirm pinned suite matches Release Suite or Codename.
	wantSuite := strings.TrimSpace(cfg.Snapshot.Suite)
	if wantSuite != "" && rel.Suite != wantSuite && rel.Codename != wantSuite {
		return errors.Wrapf(os_sources.ErrInvalidPin, "Release suite/codename (%s/%s) does not match pinned %q", rel.Suite, rel.Codename, wantSuite)
	}
	if !slices.Contains(rel.Architectures, debArch) {
		return errors.Wrapf(os_sources.ErrArchMismatch, "Release does not publish Debian arch %q", debArch)
	}
	return nil
}

// buildResolvedPackageRecords converts resolved PackageEntry items to
// PackageRecord slices while verifying optional per-package artifact pins.
func buildResolvedPackageRecords(
	ordered []PackageEntry,
	depEdges map[string][]string,
	pins map[string]os_sources.ArtifactPin,
) ([]os_sources.PackageRecord, map[string]string, string, error) {
	// Convert each package entry and enforce explicit SHA-256 pins when present.
	records := make([]os_sources.PackageRecord, 0, len(ordered))
	digests := make(map[string]string, len(ordered))
	kernelRel := ""
	for _, e := range ordered {
		if err := checkPackagePin(e, pins); err != nil {
			return nil, nil, "", err
		}
		role, krel := classifyDebianPackageRole(e.Package)
		if kernelRel == "" && krel != "" {
			kernelRel = krel
		}
		deps := slices.Clone(depEdges[e.Package])
		slices.Sort(deps)
		records = append(records, os_sources.PackageRecord{
			Name:          e.Package,
			Version:       e.Version,
			Arch:          e.Architecture,
			Filename:      e.Filename,
			SHA256:        e.SHA256,
			InstalledSize: e.InstalledSize,
			Depends:       deps,
			Provides:      parseProvidesNames(e.Provides),
			License:       e.License,
			Role:          role,
		})
		digests[e.Package] = e.SHA256
	}
	return records, digests, kernelRel, nil
}

// checkPackagePin verifies optional user-pinned digest and version for e.
func checkPackagePin(e PackageEntry, pins map[string]os_sources.ArtifactPin) error {
	// Enforce exact digest and version when e.Package is explicitly pinned.
	pin, pinned := pins[e.Package]
	if !pinned {
		return nil
	}
	if pin.SHA256 != "" && !strings.EqualFold(pin.SHA256, e.SHA256) {
		return errors.Wrapf(os_sources.ErrDigestMismatch, "pinned SHA256 for %s (%s) differs from signed Packages index (%s)", e.Package, pin.SHA256, e.SHA256)
	}
	if pin.Version != "" && pin.Version != e.Version {
		return errors.Wrapf(os_sources.ErrInvalidPin, "pinned version for %s (%s) differs from resolved (%s)", e.Package, pin.Version, e.Version)
	}
	return nil
}

// classifyDebianPackageRole identifies kernel and firmware packages by name.
func classifyDebianPackageRole(pkgName string) (os_sources.OutputRole, string) {
	if rel, ok := strings.CutPrefix(pkgName, "linux-image-"); ok {
		if len(rel) > 0 && rel[0] >= '0' && rel[0] <= '9' {
			return os_sources.OutputRoleKernel, rel
		}
		return os_sources.OutputRoleKernel, ""
	}
	if strings.HasPrefix(pkgName, "firmware-") {
		return os_sources.OutputRoleFirmware, ""
	}
	return os_sources.OutputRoleBaseRoot, ""
}

// buildDebianLockedPlan constructs the verified LockedPlan and computes PlanDigest.
func buildDebianLockedPlan(
	req *os_sources.ResolveRequest,
	cfg *ResolveConfig,
	relBody []byte,
	idxPath string,
	idxDigest string,
	keyID string,
	scheme string,
	records []os_sources.PackageRecord,
	pkgDigests map[string]string,
	kernelRel string,
) *os_sources.LockedPlan {
	// Hash verified Release body and resolve deterministic defaults.
	relSum := sha256.Sum256(relBody)
	relDigest := hex.EncodeToString(relSum[:])
	now := req.Now
	if now.IsZero() {
		now = time.Unix(1700000000, 0).UTC()
	}
	owned := slices.Clone(req.OwnedOutputs)
	if len(owned) == 0 {
		owned = []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}
	}

	// Select prebuilt kernel config mode when Debian owns kernel or modules.
	kMode := os_sources.KernelConfigMode("")
	if slices.Contains(owned, os_sources.OutputRoleKernel) || slices.Contains(owned, os_sources.OutputRoleModules) {
		kMode = os_sources.KernelConfigModePrebuiltPublished
	}
	plan := &os_sources.LockedPlan{
		Provider:         os_sources.ProviderDebian,
		EntryLevel:       req.EntryLevel,
		TargetArch:       req.Profile.Arch,
		TargetABI:        req.Profile.UserspaceABI,
		OwnedOutputs:     owned,
		KernelRelease:    kernelRel,
		KernelConfigMode: kMode,
		Reproducible:     true,
		Packages:         records,
		Pins: os_sources.SourcePin{
			Provider:             os_sources.ProviderDebian,
			Snapshots:            []os_sources.RepoSnapshotPin{cfg.Snapshot},
			ConfigDigest:         idxDigest,
			ContainerImageDigest: cfg.ContainerImageDigest,
		},
		Trust: os_sources.TrustEvidence{
			Provider:          os_sources.ProviderDebian,
			Verified:          true,
			Scheme:            scheme,
			KeyIDs:            []string{keyID},
			MetadataDigests:   map[string]string{"Release": relDigest, idxPath: idxDigest},
			PackageDigests:    pkgDigests,
			VerifiedAt:        now.UTC(),
			ReleaseAuthorized: false,
		},
	}
	plan.PlanDigest = plan.ComputeDigest()
	return plan
}

// verifyAndParseDebs validates every resolved package's .deb SHA-256 and
// unpacks its ar structure before any staging writes occur.
func verifyAndParseDebs(plan *os_sources.LockedPlan, cfg *StageConfig) ([]*DebArchive, error) {
	// Check every package blob against its signed SHA-256 pin first.
	archives := make([]*DebArchive, 0, len(plan.Packages))
	for _, pkg := range plan.Packages {
		blob, ok := lookupDebBlob(cfg.DebBlobs, pkg)
		if !ok || len(blob) == 0 {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "missing .deb archive bytes for %s (%s)", pkg.Name, pkg.Filename)
		}
		if _, err := os_sources.VerifyDigestSHA256("deb "+pkg.Name, blob, pkg.SHA256); err != nil {
			return nil, err
		}
		ar, err := ParseDebArchive(blob)
		if err != nil {
			return nil, errors.Wrapf(err, "parse .deb %s", pkg.Name)
		}
		if arArch := strings.TrimSpace(ar.Control["architecture"]); arArch != "" && arArch != "all" && arArch != plan.TargetArch.DebianArch() {
			return nil, errors.Wrapf(os_sources.ErrArchMismatch, ".deb %s control arch %q mismatches target %s", pkg.Name, arArch, plan.TargetArch.DebianArch())
		}
		archives = append(archives, ar)
	}
	return archives, nil
}

// stagedDebianBundle collects role-partitioned tar archives, package ownership,
// and extracted license records from one Debian transaction.
type stagedDebianBundle struct {
	// roleTars maps OutputRole to uncompressed deterministic tar bytes.
	roleTars map[os_sources.OutputRole][]byte
	// pathOwners maps clean root-relative file path to owning Debian package name.
	pathOwners map[string]string
	// licenses records per-package licenses and copyright files.
	licenses []os_sources.LicenseRecord
}

// stageDebsToRoleTars stages verified .deb packages in fixture-only mode into
// deterministic per-role tar streams preserving /var/lib/dpkg/status + info.
func stageDebsToRoleTars(
	plan *os_sources.LockedPlan,
	archives []*DebArchive,
	limits os_sources.StageLimits,
) (*stagedDebianBundle, error) {
	// Create deterministic per-role tar writers without touching host /.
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

	// Unpack every verified .deb in topological order and build /var/lib/dpkg DB.
	pathOwners := make(map[string]string)
	var licenses []os_sources.LicenseRecord
	var dpkgStatus bytes.Buffer
	ts := time.Unix(1700000000, 0).UTC()
	for i, pkg := range plan.Packages {
		licFiles, pkgFiles, err := unpackSingleDebIntoRoles(pkg, archives[i], roleWriters, wantKernel, wantMods, wantFW, limits, ts, pathOwners)
		if err != nil {
			return nil, err
		}
		appendDpkgStatusEntry(&dpkgStatus, archives[i].ControlRaw)
		if baseTW, ok := roleWriters[os_sources.OutputRoleBaseRoot]; ok {
			if err := writeDpkgInfoFiles(baseTW, pkg.Name, pkgFiles, archives[i].MD5Sums, ts, pathOwners); err != nil {
				return nil, err
			}
		}
		expr := pkg.License
		if expr == "" {
			expr = "Debian-copyright"
		}
		licenses = append(licenses, os_sources.LicenseRecord{
			Package:      pkg.Name,
			Version:      pkg.Version,
			Expression:   expr,
			LicenseFiles: licFiles,
		})
	}

	// Write /var/lib/dpkg/status and finalize deterministic role tar buffers.
	if baseTW, ok := roleWriters[os_sources.OutputRoleBaseRoot]; ok {
		if err := writeRegularTarEntry(baseTW, "var/lib/dpkg/status", dpkgStatus.Bytes(), 0o644, ts); err != nil {
			return nil, err
		}
		pathOwners["var/lib/dpkg/status"] = "dpkg"
	}
	roleTars := make(map[os_sources.OutputRole][]byte, len(roleWriters))
	for r, tw := range roleWriters {
		if err := tw.Close(); err != nil {
			return nil, err
		}
		roleTars[r] = roleBufs[r].Bytes()
	}
	return &stagedDebianBundle{
		roleTars:   roleTars,
		pathOwners: pathOwners,
		licenses:   licenses,
	}, nil
}

// unpackSingleDebIntoRoles routes each file from one verified .deb data.tar to
// its owning OutputRole writer and returns discovered license and file paths.
func unpackSingleDebIntoRoles(
	pkg os_sources.PackageRecord,
	ar *DebArchive,
	roleWriters map[os_sources.OutputRole]*tar.Writer,
	wantKernel, wantMods, wantFW bool,
	limits os_sources.StageLimits,
	ts time.Time,
	pathOwners map[string]string,
) ([]string, []string, error) {
	// Stream entries from ar.DataTarRaw into the appropriate role tar writer.
	var licFiles, pkgFiles []string
	tr := tar.NewReader(bytes.NewReader(ar.DataTarRaw))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return licFiles, pkgFiles, nil
		}
		if err != nil {
			return nil, nil, errors.Wrapf(err, "read data tar for %s", pkg.Name)
		}
		clean := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		if clean == "" || clean == "." {
			continue
		}
		if hdr.Size < 0 || hdr.Size > limits.MaxFileBytes {
			return nil, nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "debian file %q exceeds max file bytes", clean)
		}
		destRole := classifyDebianPathRole(clean, wantKernel, wantMods, wantFW)
		tw, ok := roleWriters[destRole]
		if !ok {
			continue
		}
		outHdr := *hdr
		outHdr.Name = clean
		outHdr.ModTime = ts
		if err := tw.WriteHeader(&outHdr); err != nil {
			return nil, nil, err
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := io.CopyN(tw, tr, hdr.Size); err != nil {
				return nil, nil, err
			}
		}
		pathOwners[clean] = pkg.Name
		pkgFiles = append(pkgFiles, "/"+clean)
		if strings.HasSuffix(clean, "/copyright") && strings.HasPrefix(clean, "usr/share/doc/") {
			licFiles = append(licFiles, clean)
		}
	}
}

// stageDebsViaForgeSandboxStreaming verifies every .deb SHA-256, executes
// dpkg-deb/ar extraction inside a validated offline Forge Sandbox (bwrap,
// NETWORK_MODE_NONE, tmpfs disposable root), and streams staged/rootfs.tar
// directly from the sandbox UnixFS output tree into the destination UnixFS
// root without buffering the entire rootfs in RAM.
func stageDebsViaForgeSandboxStreaming(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	cfg *StageConfig,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Verify every .deb archive SHA-256 before storing into read-only UnixFS input.
	inFiles := make(map[string][]byte, len(plan.Packages)+1)
	var orderLines []string
	var licenses []os_sources.LicenseRecord
	for _, pkg := range plan.Packages {
		blob, ok := lookupDebBlob(cfg.DebBlobs, pkg)
		if !ok || len(blob) == 0 {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "missing .deb archive bytes for %s (%s)", pkg.Name, pkg.Filename)
		}
		if _, err := os_sources.VerifyDigestSHA256("deb "+pkg.Name, blob, pkg.SHA256); err != nil {
			return nil, err
		}
		name := pkg.Name + ".deb"
		inFiles[name] = blob
		orderLines = append(orderLines, pkg.Name+" "+name)
		expr := pkg.License
		if expr == "" {
			expr = "Debian-copyright"
		}
		licenses = append(licenses, os_sources.LicenseRecord{Package: pkg.Name, Version: pkg.Version, Expression: expr})
	}

	// Store verified inputs under a unique ULID key and execute inside Forge Sandbox.
	inFiles["install.order"] = []byte(strings.Join(orderLines, "\n") + "\n")
	inRef, err := os_sources.StoreBytesMapToUnixFS(ctx, sctx.Engine, "os-sources/debian/in-"+ulid.NewULID(), inFiles, time.Unix(1700000000, 0).UTC())
	if err != nil {
		return nil, err
	}

	// Build the offline extraction script and run it inside Forge Sandbox.
	wantBase := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleBaseRoot)
	wantKernel := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleKernel)
	wantMods := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleModules)
	wantFW := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleFirmware)
	script := buildDebianSandboxScript(wantBase)
	handle, err := sctx.SandboxRunner.RunStage(ctx, &os_sources.SandboxStageRequest{
		SpaceID:     sctx.SpaceID,
		StepName:    "debian-stage",
		ToolRoot:    cfg.ToolRoot,
		InputRefs:   map[string]*block.BlockRef{"debs": inRef},
		Entrypoint:  []string{"/bin/sh", "-ec", script},
		OutputTrees: []string{"staged"},
	})
	if err != nil {
		return nil, err
	}

	// Partition staged/rootfs.tar in one streaming pass into disjoint per-role UnixFS trees.
	roleObjKeys := make(map[os_sources.OutputRole]string, len(plan.OwnedOutputs))
	for _, role := range plan.OwnedOutputs {
		roleObjKeys[role] = "os-sources/debian/" + string(role) + "-" + plan.PlanDigest[:12]
	}
	importedByRole, err := os_sources.ImportRoleTreesFromUnixFS(
		ctx,
		sctx.Engine,
		handle.RootRef,
		"rootfs.tar",
		roleObjKeys,
		func(clean string) os_sources.OutputRole {
			return classifyDebianPathRole(clean, wantKernel, wantMods, wantFW)
		},
		os_sources.TarImportOptions{
			Provider:       os_sources.ProviderDebian,
			DefaultPackage: "debian",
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
		out, oerr := buildDebianStagedOutput(plan, sctx, role, roleObjKeys[role], importedByRole[role], licenses)
		if oerr != nil {
			return nil, oerr
		}
		outputs = append(outputs, out)
	}
	return outputs, nil
}

// importDebianRoleOutputs streams each staged role tar into Space UnixFS,
// verifying ELF arch/ABI, kernel configs, modules, and immutable root policy.
func importDebianRoleOutputs(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	bundle *stagedDebianBundle,
) ([]*os_sources.StagedOutput, error) {
	// Import each owned role tar into Space UnixFS and construct StagedOutput.
	var outputs []*os_sources.StagedOutput
	for _, role := range plan.OwnedOutputs {
		rawTar, ok := bundle.roleTars[role]
		if !ok {
			continue
		}
		out, err := importSingleDebianRole(ctx, plan, sctx, bundle, role, rawTar)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, out)
	}
	return outputs, nil
}

// importSingleDebianRole imports one Debian role tar into Space UnixFS and
// builds its verified StagedOutput.
func importSingleDebianRole(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	bundle *stagedDebianBundle,
	role os_sources.OutputRole,
	rawTar []byte,
) (*os_sources.StagedOutput, error) {
	// Stream the role tar into UnixFS enforcing ELF arch, ABI, and size limits.
	objKey := "os-sources/debian/" + string(role) + "-" + plan.PlanDigest[:12]
	imported, err := os_sources.ImportTarToUnixFS(ctx, sctx.Engine, objKey, bytes.NewReader(rawTar), os_sources.TarImportOptions{
		Provider:          os_sources.ProviderDebian,
		DefaultPackage:    "debian",
		PathPackageOwners: bundle.pathOwners,
		ExpectedArch:      plan.TargetArch,
		ExpectedABI:       plan.TargetABI,
		Limits:            sctx.Limits,
		Timestamp:         sctx.Now,
	})
	if err != nil {
		return nil, err
	}
	return buildDebianStagedOutput(plan, sctx, role, objKey, imported, bundle.licenses)
}

// buildDebianStagedOutput reconciles base_root /var/lib/dpkg policy and builds
// the verified StagedOutput from an ImportedTree.
func buildDebianStagedOutput(
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	role os_sources.OutputRole,
	objKey string,
	imported *os_sources.ImportedTree,
	licenses []os_sources.LicenseRecord,
) (*os_sources.StagedOutput, error) {
	// Reconcile immutable root policy and /var/lib/dpkg preservation on base_root.
	pkgDB := os_sources.PackageDBSpec{}
	var reconcile *os_sources.ReconciliationReport
	if role == os_sources.OutputRoleBaseRoot {
		pkgDB = os_sources.PackageDBSpec{
			Format:           "dpkg",
			RootRelativePath: "var/lib/dpkg",
			EntryCount:       len(plan.Packages),
		}
		var err error
		reconcile, err = os_sources.ReconcileRootEntries(sctx.Profile.RootPolicy, imported.FileOwners, imported.Services, pkgDB)
		if err != nil {
			return nil, err
		}
	}

	// Assemble final verified StagedOutput with fallback target metadata.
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
		Provider:              os_sources.ProviderDebian,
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

// classifyDebianPathRole assigns a staged file path to kernel, modules,
// firmware, or base_root according to the plan's owned roles.
func classifyDebianPathRole(clean string, wantKernel, wantMods, wantFW bool) os_sources.OutputRole {
	// Route kernel images/configs, /lib/modules, and /lib/firmware to their roles.
	if wantKernel && (strings.HasPrefix(clean, "boot/vmlinuz") || strings.HasPrefix(clean, "boot/bzImage") ||
		strings.HasPrefix(clean, "boot/Image") || strings.HasPrefix(clean, "boot/config-") || strings.HasPrefix(clean, "boot/System.map")) {
		return os_sources.OutputRoleKernel
	}
	if wantMods && (strings.HasPrefix(clean, "lib/modules/") || strings.HasPrefix(clean, "usr/lib/modules/")) {
		return os_sources.OutputRoleModules
	}
	if wantFW && (strings.HasPrefix(clean, "lib/firmware/") || strings.HasPrefix(clean, "usr/lib/firmware/")) {
		return os_sources.OutputRoleFirmware
	}
	return os_sources.OutputRoleBaseRoot
}

// appendDpkgStatusEntry writes one installed-package stanza to dpkg status.
func appendDpkgStatusEntry(buf *bytes.Buffer, controlRaw string) {
	// Normalize trailing newlines and attach dpkg install status line.
	trimmed := strings.TrimSpace(controlRaw)
	if trimmed == "" {
		return
	}
	buf.WriteString(trimmed)
	buf.WriteString("\nStatus: install ok installed\n\n")
}

// writeDpkgInfoFiles writes /var/lib/dpkg/info/<pkg>.list and optional .md5sums.
func writeDpkgInfoFiles(
	tw *tar.Writer,
	pkgName string,
	pkgFiles []string,
	md5sums []byte,
	ts time.Time,
	pathOwners map[string]string,
) error {
	// Write sorted file list for dpkg query parity inside the immutable root.
	slices.Sort(pkgFiles)
	listPath := "var/lib/dpkg/info/" + pkgName + ".list"
	if err := writeRegularTarEntry(tw, listPath, []byte(strings.Join(pkgFiles, "\n")+"\n"), 0o644, ts); err != nil {
		return err
	}
	pathOwners[listPath] = pkgName
	if len(md5sums) > 0 {
		md5Path := "var/lib/dpkg/info/" + pkgName + ".md5sums"
		if err := writeRegularTarEntry(tw, md5Path, md5sums, 0o644, ts); err != nil {
			return err
		}
		pathOwners[md5Path] = pkgName
	}
	return nil
}

// writeRegularTarEntry writes one deterministic regular file into tw.
func writeRegularTarEntry(tw *tar.Writer, name string, data []byte, mode int64, ts time.Time) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: ts}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// lookupDebBlob resolves a package's .deb bytes by full repository path, base
// filename, or package name.
func lookupDebBlob(blobs map[string][]byte, pkg os_sources.PackageRecord) ([]byte, bool) {
	if b, ok := blobs[pkg.Filename]; ok && len(b) > 0 {
		return b, true
	}
	if base := path.Base(pkg.Filename); base != "" && base != "." {
		if b, ok := blobs[base]; ok && len(b) > 0 {
			return b, true
		}
	}
	b, ok := blobs[pkg.Name]
	return b, ok && len(b) > 0
}

// buildDebianSandboxScript builds the offline Bubblewrap extraction script,
// materializing /var/lib/dpkg metadata only when base_root is owned.
func buildDebianSandboxScript(wantBase bool) string {
	// Unpack each verified .deb data archive preserving merged-usr symlinks and
	// dereferencing hardlinks for UnixFS compatibility.
	if !wantBase {
		return "set -eu\n" +
			"mkdir -p /tmp/stage-root /tmp/out/staged\n" +
			"while read -r pkg debfile; do\n" +
			"  [ -z \"$pkg\" ] && continue\n" +
			"  mkdir -p \"/tmp/work/$pkg\"\n" +
			"  if command -v dpkg-deb >/dev/null 2>&1; then\n" +
			"    dpkg-deb -x \"/tmp/in/debs/$debfile\" /tmp/stage-root\n" +
			"  else\n" +
			"    (cd \"/tmp/work/$pkg\" && ar x \"/tmp/in/debs/$debfile\")\n" +
			"    tar --keep-directory-symlink -xf /tmp/work/\"$pkg\"/data.tar.* -C /tmp/stage-root\n" +
			"  fi\n" +
			"done < /tmp/in/debs/install.order\n" +
			"tar --hard-dereference --sort=name --mtime='@1700000000' --owner=0 --group=0 --numeric-owner -cf /tmp/out/staged/rootfs.tar -C /tmp/stage-root .\n"
	}
	return "set -eu\n" +
		"mkdir -p /tmp/stage-root/var/lib/dpkg/info /tmp/out/staged\n" +
		": > /tmp/stage-root/var/lib/dpkg/status\n" +
		"while read -r pkg debfile; do\n" +
		"  [ -z \"$pkg\" ] && continue\n" +
		"  mkdir -p \"/tmp/work/$pkg\"\n" +
		"  if command -v dpkg-deb >/dev/null 2>&1; then\n" +
		"    dpkg-deb -x \"/tmp/in/debs/$debfile\" /tmp/stage-root\n" +
		"    dpkg-deb -e \"/tmp/in/debs/$debfile\" \"/tmp/work/$pkg\"\n" +
		"    dpkg-deb --fsys-tarfile \"/tmp/in/debs/$debfile\" | tar -tf - > \"/tmp/stage-root/var/lib/dpkg/info/$pkg.list\"\n" +
		"  else\n" +
		"    (cd \"/tmp/work/$pkg\" && ar x \"/tmp/in/debs/$debfile\")\n" +
		"    tar --keep-directory-symlink -xf /tmp/work/\"$pkg\"/data.tar.* -C /tmp/stage-root\n" +
		"    tar -xf /tmp/work/\"$pkg\"/control.tar.* -C \"/tmp/work/$pkg\"\n" +
		"    tar -tf /tmp/work/\"$pkg\"/data.tar.* > \"/tmp/stage-root/var/lib/dpkg/info/$pkg.list\"\n" +
		"  fi\n" +
		"  while IFS= read -r line || [ -n \"$line\" ]; do\n" +
		"    [ -n \"$line\" ] && printf '%s\\n' \"$line\"\n" +
		"  done < \"/tmp/work/$pkg/control\" >> /tmp/stage-root/var/lib/dpkg/status\n" +
		"  printf 'Status: install ok installed\\n\\n' >> /tmp/stage-root/var/lib/dpkg/status\n" +
		"  if [ -f \"/tmp/work/$pkg/md5sums\" ]; then\n" +
		"    cp \"/tmp/work/$pkg/md5sums\" \"/tmp/stage-root/var/lib/dpkg/info/$pkg.md5sums\"\n" +
		"  fi\n" +
		"done < /tmp/in/debs/install.order\n" +
		"tar --hard-dereference --sort=name --mtime='@1700000000' --owner=0 --group=0 --numeric-owner -cf /tmp/out/staged/rootfs.tar -C /tmp/stage-root .\n"
}

var _ os_sources.Provider = (*Provider)(nil)
