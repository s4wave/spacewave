package os_sources_gentoo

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
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// Provider implements os_sources.Provider for Gentoo Portage snapshots,
// USE-flag resolution, and disposable GPKG/VDB staging into Space UnixFS.
type Provider struct{}

// NewProvider returns a Gentoo Portage system source provider.
func NewProvider() *Provider {
	return &Provider{}
}

// Kind returns ProviderGentoo.
func (p *Provider) Kind() os_sources.ProviderKind {
	return os_sources.ProviderGentoo
}

// SupportedRoles returns the Spacewave OS output roles Gentoo can supply.
func (p *Provider) SupportedRoles() []os_sources.OutputRole {
	return []os_sources.OutputRole{
		os_sources.OutputRoleBaseRoot,
		os_sources.OutputRoleKernel,
		os_sources.OutputRoleModules,
		os_sources.OutputRoleFirmware,
	}
}

// CanSupplyBoardAdapter returns false because Gentoo roots do not replace the
// board firmware, bootloader, and Spacewave initramfs adapter.
func (p *Provider) CanSupplyBoardAdapter() bool {
	return false
}

// Resolve cryptographically verifies the signed Portage Packages index, checks
// profile/ARCH/CHOST/ABI compatibility, evaluates USE-conditional RDEPEND
// graphs, verifies optional Manifest and artifact pins, and returns a frozen
// LockedPlan.
func (p *Provider) Resolve(ctx context.Context, req *os_sources.ResolveRequest) (*os_sources.LockedPlan, error) {
	// Validate request, pinned keyring, profile, and CHOST arch/ABI.
	cfg, err := validateGentooResolveRequest(req)
	if err != nil {
		return nil, err
	}
	verifier := req.Verifier
	if verifier == nil {
		verifier = os_sources.NewCompositeTrustVerifier()
	}

	// Verify cryptographic signature over the Portage binhost Packages index.
	idxBody, keyIDs, scheme, err := verifyPackagesSignature(ctx, verifier, cfg)
	if err != nil {
		return nil, err
	}
	header, entries, err := ParsePackagesIndex(idxBody)
	if err != nil {
		return nil, err
	}
	if hdrArch := strings.TrimSpace(header["ARCH"]); hdrArch != "" && hdrArch != req.Profile.Arch.GentooArch() {
		return nil, errors.Wrapf(os_sources.ErrArchMismatch, "gentoo Packages ARCH %q mismatches target %s", hdrArch, req.Profile.Arch.GentooArch())
	}

	// Resolve USE-conditional dependencies and check optional Manifest/artifact pins.
	ordered, depEdges, err := resolveGentooPackages(entries, cfg.RequestedAtoms, cfg.USEFlags, req.Profile.Arch, req.Profile.UserspaceABI)
	if err != nil {
		return nil, err
	}
	manifest := ParseManifest(cfg.ManifestRaw)
	records, pkgDigests, metaDigests, kernelRel, kMode, err := buildGentooPackageRecords(ordered, depEdges, manifest, cfg.PinnedArtifacts)
	if err != nil {
		return nil, err
	}

	// Freeze deterministic LockedPlan with verified trust evidence.
	return buildGentooLockedPlan(req, cfg, idxBody, keyIDs, scheme, records, pkgDigests, metaDigests, kernelRel, kMode), nil
}

// StagePlan verifies every Gentoo binary package SHA-256 (and BLAKE2b when
// present), stages packages into a disposable root (via Forge Sandbox when
// wired, never touching host / or host /var/db/pkg), writes Portage VDB entries
// under var/db/pkg/<category>/<PF>/, imports into Space UnixFS with ELF/ABI
// verification, and reconciles immutable root policy.
func (p *Provider) StagePlan(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Validate plan and StageConfig before verifying binary package blobs.
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	if sctx == nil || sctx.Engine == nil || sctx.Profile == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo StagePlan requires Engine and TargetProfile")
	}
	cfg, ok := sctx.Config.(*StageConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo StagePlan requires *gentoo.StageConfig")
	}

	// Enforce fail-closed production sandbox mode vs explicit fixture-only mode.
	useSandbox, err := sctx.RequireSandboxOrFixture(cfg.ToolRoot)
	if err != nil {
		return nil, err
	}
	if useSandbox {
		return stageGentooViaForgeSandboxStreaming(ctx, plan, cfg, sctx)
	}

	// Fixture-only path: verify every binary package digest and signature before unpacking.
	archives, err := verifyAndParseGPKGs(ctx, plan, cfg, sctx.Verifier)
	if err != nil {
		return nil, err
	}
	bundle, err := stageGPKGsToRoleTars(plan, archives, sctx.Limits.Effective())
	if err != nil {
		return nil, err
	}
	return importGentooRoleOutputs(ctx, plan, sctx, bundle)
}

// validateGentooResolveRequest checks required Gentoo pins and CHOST arch/ABI.
func validateGentooResolveRequest(req *os_sources.ResolveRequest) (*ResolveConfig, error) {
	// Require target profile, ResolveConfig, profile path, and pinned keyring.
	if req == nil || req.Profile == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo resolve request requires target profile")
	}
	cfg, ok := req.Config.(*ResolveConfig)
	if !ok || cfg == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo Resolve requires *gentoo.ResolveConfig")
	}
	if strings.TrimSpace(cfg.ProfilePath) == "" {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo profile path pin is required")
	}
	if len(cfg.Snapshot.Keyring) == 0 {
		return nil, errors.Wrap(os_sources.ErrUntrustedSignature, "gentoo snapshot requires pinned keyring")
	}

	// Enforce CHOST architecture/ABI and block board adapter role claims.
	if err := checkCHOST(cfg.CHOST, req.Profile.Arch, req.Profile.UserspaceABI); err != nil {
		return nil, err
	}
	for _, role := range req.OwnedOutputs {
		if role.IsBoardAdapterRole() {
			return nil, errors.Wrapf(os_sources.ErrRootOnlyBoardReplace, "gentoo cannot own board adapter role %s", role)
		}
	}
	return cfg, nil
}

// verifyPackagesSignature verifies clearsigned or detached-signed Packages index,
// or authorizes deferred per-archive GLEP 78 verification when VerifyGPKGSignatures
// is explicitly enabled.
func verifyPackagesSignature(
	ctx context.Context,
	verifier os_sources.TrustVerifier,
	cfg *ResolveConfig,
) ([]byte, []string, string, error) {
	// Verify clearsigned Packages index when supplied.
	if len(cfg.PackagesIndexSigned) > 0 {
		body, keyID, err := verifier.VerifyClearsigned(ctx, cfg.PackagesIndexSigned, cfg.Snapshot.Keyring)
		if err != nil {
			return nil, nil, "", err
		}
		return body, []string{keyID}, "clearsigned", nil
	}

	// Verify detached Packages + PackagesIndexSig when supplied.
	if len(cfg.PackagesIndexSig) > 0 {
		if len(cfg.PackagesIndexRaw) == 0 {
			return nil, nil, "", errors.Wrap(os_sources.ErrUntrustedSignature, "gentoo requires Packages index bytes alongside signature")
		}
		keyID, scheme, err := verifier.VerifyDetached(ctx, cfg.PackagesIndexRaw, cfg.PackagesIndexSig, cfg.Snapshot.Keyring)
		if err != nil {
			return nil, nil, "", err
		}
		return cfg.PackagesIndexRaw, []string{keyID}, scheme, nil
	}

	// Fail closed unless per-GPKG GLEP 78 OpenPGP verification is explicitly enabled.
	if !cfg.VerifyGPKGSignatures {
		return nil, nil, "", errors.Wrap(os_sources.ErrUntrustedSignature, "gentoo requires signed Packages index")
	}
	if len(cfg.Snapshot.Keyring) == 0 || len(cfg.PackagesIndexRaw) == 0 {
		return nil, nil, "", errors.Wrap(os_sources.ErrUntrustedSignature, "gentoo VerifyGPKGSignatures requires keyring and PackagesIndexRaw")
	}
	if strings.TrimSpace(cfg.PackagesIndexSHA256) != "" {
		if _, err := os_sources.VerifyDigestSHA256("gentoo Packages index", cfg.PackagesIndexRaw, cfg.PackagesIndexSHA256); err != nil {
			return nil, nil, "", err
		}
	}
	keyIDs := make([]string, 0, len(cfg.Snapshot.Keyring))
	for _, k := range cfg.Snapshot.Keyring {
		if k.KeyID != "" {
			keyIDs = append(keyIDs, k.KeyID)
		}
	}
	return cfg.PackagesIndexRaw, keyIDs, "gentoo-gpkg-openpgp", nil
}

// buildGentooPackageRecords checks Manifest and explicit pins and builds records.
func buildGentooPackageRecords(
	ordered []PackageEntry,
	depEdges map[string][]string,
	manifest map[string]ManifestEntry,
	pins map[string]os_sources.ArtifactPin,
) ([]os_sources.PackageRecord, map[string]string, map[string]string, string, os_sources.KernelConfigMode, error) {
	// Convert each resolved package checking Manifest and explicit digest pins.
	records := make([]os_sources.PackageRecord, 0, len(ordered))
	digests := make(map[string]string, len(ordered))
	metaDigests := make(map[string]string, len(ordered)*2)
	kernelRel := ""
	kMode := os_sources.KernelConfigMode("")
	for _, e := range ordered {
		if err := checkGentooPins(e, manifest, pins); err != nil {
			return nil, nil, nil, "", "", err
		}
		role, rel, mode := classifyGentooPackage(e)
		if kernelRel == "" && rel != "" {
			kernelRel = rel
		}
		if kMode == "" && mode != "" {
			kMode = mode
		}
		catPkg := e.Category + "/" + e.PN
		deps := slices.Clone(depEdges[catPkg])
		slices.Sort(deps)
		records = append(records, os_sources.PackageRecord{
			Name:          e.CPV,
			Version:       e.Version,
			Arch:          e.CHOST,
			Filename:      e.Path,
			SHA256:        e.SHA256,
			InstalledSize: e.Size,
			Depends:       deps,
			License:       e.License,
			Role:          role,
			USEFlags:      slices.Clone(e.USE),
		})
		if e.SHA256 != "" {
			digests[e.CPV] = e.SHA256
		} else if e.BLAKE2b != "" {
			digests[e.CPV] = e.BLAKE2b
		} else {
			digests[e.CPV] = e.SHA512
		}
		if e.BLAKE2b != "" {
			metaDigests["blake2b:"+e.CPV] = e.BLAKE2b
		}
		if e.SHA512 != "" {
			metaDigests["sha512:"+e.CPV] = e.SHA512
		}
	}
	return records, digests, metaDigests, kernelRel, kMode, nil
}

// checkGentooPins cross-checks Manifest and user ArtifactPin digests for e.
func checkGentooPins(e PackageEntry, manifest map[string]ManifestEntry, pins map[string]os_sources.ArtifactPin) error {
	// Cross-check Portage Manifest strong digests when listed.
	if m, ok := manifest[path.Base(e.Path)]; ok {
		if m.SHA256 != "" && e.SHA256 != "" && !strings.EqualFold(m.SHA256, e.SHA256) {
			return errors.Wrapf(os_sources.ErrDigestMismatch, "gentoo Manifest SHA256 for %s disagrees with Packages index", e.CPV)
		}
		if m.BLAKE2b != "" && e.BLAKE2b != "" && !strings.EqualFold(m.BLAKE2b, e.BLAKE2b) {
			return errors.Wrapf(os_sources.ErrDigestMismatch, "gentoo Manifest BLAKE2B for %s disagrees with Packages index", e.CPV)
		}
		if m.SHA512 != "" && e.SHA512 != "" && !strings.EqualFold(m.SHA512, e.SHA512) {
			return errors.Wrapf(os_sources.ErrDigestMismatch, "gentoo Manifest SHA512 for %s disagrees with Packages index", e.CPV)
		}
	}
	if pin, ok := pins[e.CPV]; ok {
		if pin.SHA256 != "" && !strings.EqualFold(pin.SHA256, e.SHA256) {
			return errors.Wrapf(os_sources.ErrDigestMismatch, "gentoo pinned SHA256 for %s disagrees with Packages index", e.CPV)
		}
	}
	return nil
}

// classifyGentooPackage identifies kernel and firmware packages and config mode.
func classifyGentooPackage(e PackageEntry) (os_sources.OutputRole, string, os_sources.KernelConfigMode) {
	// Distinguish prebuilt gentoo-kernel-bin from source-built gentoo-kernel.
	if e.Category == "sys-kernel" && strings.Contains(e.PN, "firmware") {
		return os_sources.OutputRoleFirmware, "", ""
	}
	if e.Category == "sys-kernel" && strings.Contains(e.PN, "kernel") {
		mode := os_sources.KernelConfigModeSourceKconfig
		if strings.HasSuffix(e.PN, "-bin") {
			mode = os_sources.KernelConfigModePrebuiltPublished
		}
		return os_sources.OutputRoleKernel, e.Version + "-gentoo", mode
	}
	return os_sources.OutputRoleBaseRoot, "", ""
}

// buildGentooLockedPlan freezes the verified Gentoo LockedPlan.
func buildGentooLockedPlan(
	req *os_sources.ResolveRequest,
	cfg *ResolveConfig,
	idxBody []byte,
	keyIDs []string,
	scheme string,
	records []os_sources.PackageRecord,
	pkgDigests map[string]string,
	metaDigests map[string]string,
	kernelRel string,
	kMode os_sources.KernelConfigMode,
) *os_sources.LockedPlan {
	// Hash verified Packages index and sorted USE flags into ConfigDigest.
	idxSum := sha256.Sum256(idxBody)
	idxDigest := hex.EncodeToString(idxSum[:])
	useSorted := slices.Clone(cfg.USEFlags)
	slices.Sort(useSorted)
	cfgSum := sha256.Sum256([]byte(cfg.ProfilePath + "\x00" + cfg.CHOST + "\x00" + strings.Join(useSorted, " ") + "\x00" + idxDigest))
	now := req.Now
	if now.IsZero() {
		now = time.Unix(1700000000, 0).UTC()
	}

	// Combine Packages index digest with per-package BLAKE2B and SHA512 metadata pins.
	allMeta := make(map[string]string, len(metaDigests)+1)
	allMeta["Packages"] = idxDigest
	maps.Copy(allMeta, metaDigests)

	// Build LockedPlan with verified trust evidence and deterministic PlanDigest.
	owned := slices.Clone(req.OwnedOutputs)
	if len(owned) == 0 {
		owned = []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}
	}
	plan := &os_sources.LockedPlan{
		Provider:         os_sources.ProviderGentoo,
		EntryLevel:       req.EntryLevel,
		TargetArch:       req.Profile.Arch,
		TargetABI:        req.Profile.UserspaceABI,
		OwnedOutputs:     owned,
		Packages:         records,
		KernelRelease:    kernelRel,
		KernelConfigMode: kMode,
		Reproducible:     true,
		Pins: os_sources.SourcePin{
			Provider:             os_sources.ProviderGentoo,
			Snapshots:            []os_sources.RepoSnapshotPin{cfg.Snapshot},
			ConfigDigest:         hex.EncodeToString(cfgSum[:]),
			ToolchainPin:         cfg.CHOST,
			ContainerImageDigest: cfg.ContainerImageDigest,
		},
		Trust: os_sources.TrustEvidence{
			Provider:          os_sources.ProviderGentoo,
			Verified:          true,
			Scheme:            scheme,
			KeyIDs:            slices.Clone(keyIDs),
			MetadataDigests:   allMeta,
			PackageDigests:    pkgDigests,
			VerifiedAt:        now.UTC(),
			ReleaseAuthorized: false,
		},
	}
	plan.PlanDigest = plan.ComputeDigest()
	return plan
}

// verifyGentooPackageBlob verifies all pinned strong digests (SHA256, BLAKE2B,
// SHA512) and, when plan.Trust.Scheme is "gentoo-gpkg-openpgp", verifies the
// outer .gpkg.tar container's internal GLEP 78 signatures before unpacking.
func verifyGentooPackageBlob(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	pkg os_sources.PackageRecord,
	blob []byte,
	verifier os_sources.TrustVerifier,
) error {
	// Verify every pinned strong digest and fail closed when none are pinned.
	label := "gentoo " + pkg.Name
	verified := 0
	if pkg.SHA256 != "" {
		if _, err := os_sources.VerifyDigestSHA256(label, blob, pkg.SHA256); err != nil {
			return err
		}
		verified++
	}
	if b2 := plan.Trust.MetadataDigests["blake2b:"+pkg.Name]; b2 != "" {
		if _, err := os_sources.VerifyDigestBLAKE2b512(label, blob, b2); err != nil {
			return err
		}
		verified++
	}
	if s512 := plan.Trust.MetadataDigests["sha512:"+pkg.Name]; s512 != "" {
		if _, err := os_sources.VerifyDigestSHA512(label, blob, s512); err != nil {
			return err
		}
		verified++
	}
	if verified == 0 {
		return errors.Wrapf(os_sources.ErrInvalidPin, "gentoo package %s has no pinned strong digest", pkg.Name)
	}

	// Enforce per-archive GLEP 78 OpenPGP verification when required by the plan.
	if plan.Trust.Scheme == "gentoo-gpkg-openpgp" {
		var keyring []os_sources.KeyringPin
		for _, snap := range plan.Pins.Snapshots {
			keyring = append(keyring, snap.Keyring...)
		}
		if err := VerifyGPKGSignatures(ctx, label, blob, verifier, keyring); err != nil {
			return err
		}
	}
	return nil
}

// verifyAndParseGPKGs checks every binary package digest and optional GLEP 78
// signature before unpacking.
func verifyAndParseGPKGs(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	cfg *StageConfig,
	verifier os_sources.TrustVerifier,
) ([]*GPKGArchive, error) {
	// Verify each package archive digest and signature, then unpack in memory.
	archives := make([]*GPKGArchive, 0, len(plan.Packages))
	for _, pkg := range plan.Packages {
		blob, ok := lookupGentooPkgBlob(cfg.PackageBlobs, pkg)
		if !ok || len(blob) == 0 {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "missing gentoo binary archive for %s (%s)", pkg.Name, pkg.Filename)
		}
		if err := verifyGentooPackageBlob(ctx, plan, pkg, blob, verifier); err != nil {
			return nil, err
		}
		ar, err := ParseGPKGArchive(blob)
		if err != nil {
			return nil, errors.Wrapf(err, "parse gentoo package %s", pkg.Name)
		}
		if ch := strings.TrimSpace(string(ar.Metadata["CHOST"])); ch != "" {
			if err := checkCHOST(ch, plan.TargetArch, plan.TargetABI); err != nil {
				return nil, err
			}
		}
		archives = append(archives, ar)
	}
	return archives, nil
}

// stagedGentooBundle holds role-partitioned tar streams and ownership metadata.
type stagedGentooBundle struct {
	// roleTars maps OutputRole to deterministic uncompressed tar bytes.
	roleTars map[os_sources.OutputRole][]byte
	// pathOwners maps clean root-relative path to owning Gentoo CPV.
	pathOwners map[string]string
	// licenses records per-package licenses.
	licenses []os_sources.LicenseRecord
}

// stageGPKGsToRoleTars stages verified Gentoo binary packages in fixture-only
// mode into per-role tar streams preserving /var/db/pkg/<cat>/<PF>/ VDB.
func stageGPKGsToRoleTars(
	plan *os_sources.LockedPlan,
	archives []*GPKGArchive,
	limits os_sources.StageLimits,
) (*stagedGentooBundle, error) {
	// Open deterministic tar writers per owned OutputRole.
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

	// Unpack each verified GPKG in topological order and emit Portage VDB records.
	pathOwners := make(map[string]string)
	var licenses []os_sources.LicenseRecord
	ts := time.Unix(1700000000, 0).UTC()
	for i, pkg := range plan.Packages {
		contentsLines, err := unpackSingleGPKG(pkg, archives[i], roleWriters, wantKernel, wantMods, wantFW, limits, ts, pathOwners)
		if err != nil {
			return nil, err
		}
		if baseTW, ok := roleWriters[os_sources.OutputRoleBaseRoot]; ok {
			if err := writePortageVDB(baseTW, pkg, archives[i].Metadata, contentsLines, ts, pathOwners); err != nil {
				return nil, err
			}
		}
		licenses = append(licenses, os_sources.LicenseRecord{
			Package:    pkg.Name,
			Version:    pkg.Version,
			Expression: pkg.License,
		})
	}

	// Close all role tar writers and return the staged bundle.
	roleTars := make(map[os_sources.OutputRole][]byte, len(roleWriters))
	for r, tw := range roleWriters {
		if err := tw.Close(); err != nil {
			return nil, err
		}
		roleTars[r] = roleBufs[r].Bytes()
	}
	return &stagedGentooBundle{roleTars: roleTars, pathOwners: pathOwners, licenses: licenses}, nil
}

// unpackSingleGPKG strips leading "image/" prefix from GPKG image tar entries
// and routes them to their target OutputRole tar writer.
func unpackSingleGPKG(
	pkg os_sources.PackageRecord,
	ar *GPKGArchive,
	roleWriters map[os_sources.OutputRole]*tar.Writer,
	wantKernel, wantMods, wantFW bool,
	limits os_sources.StageLimits,
	ts time.Time,
	pathOwners map[string]string,
) ([]string, error) {
	// Stream every entry from ar.ImageTarRaw into the appropriate role writer.
	var contents []string
	tr := tar.NewReader(bytes.NewReader(ar.ImageTarRaw))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return contents, nil
		}
		if err != nil {
			return nil, err
		}
		clean := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		clean = strings.TrimPrefix(clean, "image/")
		if clean == "" || clean == "." || clean == "image" {
			continue
		}
		if hdr.Size < 0 || hdr.Size > limits.MaxFileBytes {
			return nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "gentoo file %q exceeds max file bytes", clean)
		}
		dest := classifyGentooPathRole(clean, wantKernel, wantMods, wantFW)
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
		switch hdr.Typeflag {
		case tar.TypeReg:
			h := sha256.New()
			if _, err := io.CopyN(io.MultiWriter(tw, h), tr, hdr.Size); err != nil {
				return nil, err
			}
			contents = append(contents, "obj /"+clean+" "+hex.EncodeToString(h.Sum(nil))+" 1700000000")
		case tar.TypeSymlink:
			contents = append(contents, "sym /"+clean+" -> "+hdr.Linkname+" 1700000000")
		}
		pathOwners[clean] = pkg.Name
	}
}

// writePortageVDB writes /var/db/pkg/<category>/<PF>/* files inside base_root.
func writePortageVDB(
	tw *tar.Writer,
	pkg os_sources.PackageRecord,
	meta map[string][]byte,
	contents []string,
	ts time.Time,
	pathOwners map[string]string,
) error {
	// Populate canonical Portage VDB files under var/db/pkg/<CPV>/.
	vdbDir := "var/db/pkg/" + strings.TrimPrefix(pkg.Name, "/")
	slices.Sort(contents)
	files := map[string][]byte{
		"PF":       []byte(path.Base(pkg.Name) + "\n"),
		"SLOT":     []byte("0\n"),
		"USE":      []byte(strings.Join(pkg.USEFlags, " ") + "\n"),
		"LICENSE":  []byte(pkg.License + "\n"),
		"CHOST":    []byte(pkg.Arch + "\n"),
		"SIZE":     []byte(strconv.FormatInt(pkg.InstalledSize, 10) + "\n"),
		"CONTENTS": []byte(strings.Join(contents, "\n") + "\n"),
	}
	for k, v := range meta {
		files[k] = v
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fullPath := vdbDir + "/" + name
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: fullPath, Mode: 0o644, Size: int64(len(data)), ModTime: ts}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		pathOwners[fullPath] = pkg.Name
	}
	return nil
}

// stageGentooViaForgeSandboxStreaming verifies every GPKG SHA-256, executes
// disposable extraction inside Forge Sandbox (bwrap, NETWORK_MODE_NONE), and
// streams staged/rootfs.tar directly from UnixFS into the final root tree.
func stageGentooViaForgeSandboxStreaming(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	cfg *StageConfig,
	sctx *os_sources.StageContext,
) ([]*os_sources.StagedOutput, error) {
	// Verify every binary package digest before storing into read-only UnixFS input.
	inFiles := make(map[string][]byte, len(plan.Packages)+1)
	var orderLines []string
	var licenses []os_sources.LicenseRecord
	for i, pkg := range plan.Packages {
		blob, ok := lookupGentooPkgBlob(cfg.PackageBlobs, pkg)
		if !ok || len(blob) == 0 {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "missing gentoo binary archive for %s (%s)", pkg.Name, pkg.Filename)
		}
		if err := verifyGentooPackageBlob(ctx, plan, pkg, blob, sctx.Verifier); err != nil {
			return nil, err
		}
		fname := "pkg-" + strconv.Itoa(i) + ".gpkg.tar"
		inFiles[fname] = blob
		orderLines = append(orderLines, pkg.Name+" "+fname)
		licenses = append(licenses, os_sources.LicenseRecord{Package: pkg.Name, Version: pkg.Version, Expression: pkg.License})
	}

	// Store verified inputs under a unique ULID key and execute inside Forge Sandbox.
	inFiles["install.order"] = []byte(strings.Join(orderLines, "\n") + "\n")
	inRef, err := os_sources.StoreBytesMapToUnixFS(ctx, sctx.Engine, "os-sources/gentoo/in-"+ulid.NewULID(), inFiles, time.Unix(1700000000, 0).UTC())
	if err != nil {
		return nil, err
	}

	// Build the offline extraction script and run it inside Forge Sandbox.
	wantBase := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleBaseRoot)
	wantKernel := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleKernel)
	wantMods := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleModules)
	wantFW := slices.Contains(plan.OwnedOutputs, os_sources.OutputRoleFirmware)
	script := buildGentooSandboxScript(wantBase)
	handle, err := sctx.SandboxRunner.RunStage(ctx, &os_sources.SandboxStageRequest{
		SpaceID:     sctx.SpaceID,
		StepName:    "gentoo-stage",
		ToolRoot:    cfg.ToolRoot,
		InputRefs:   map[string]*block.BlockRef{"gpkgs": inRef},
		Entrypoint:  []string{"/bin/sh", "-ec", script},
		OutputTrees: []string{"staged"},
	})
	if err != nil {
		return nil, err
	}

	// Partition staged/rootfs.tar in one streaming pass into disjoint per-role UnixFS trees.
	roleObjKeys := make(map[os_sources.OutputRole]string, len(plan.OwnedOutputs))
	for _, role := range plan.OwnedOutputs {
		roleObjKeys[role] = "os-sources/gentoo/" + string(role) + "-" + plan.PlanDigest[:12]
	}
	importedByRole, err := os_sources.ImportRoleTreesFromUnixFS(
		ctx,
		sctx.Engine,
		handle.RootRef,
		"rootfs.tar",
		roleObjKeys,
		func(clean string) os_sources.OutputRole {
			return classifyGentooPathRole(clean, wantKernel, wantMods, wantFW)
		},
		os_sources.TarImportOptions{
			Provider:       os_sources.ProviderGentoo,
			DefaultPackage: "gentoo",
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
		out, oerr := buildGentooStagedOutput(plan, sctx, role, roleObjKeys[role], importedByRole[role], licenses)
		if oerr != nil {
			return nil, oerr
		}
		outputs = append(outputs, out)
	}
	return outputs, nil
}

// importGentooRoleOutputs imports staged role tars into Space UnixFS and
// enforces ELF arch/ABI checks and Portage VDB immutable-root reconciliation.
func importGentooRoleOutputs(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	bundle *stagedGentooBundle,
) ([]*os_sources.StagedOutput, error) {
	// Import every owned OutputRole tar into Space UnixFS.
	var outputs []*os_sources.StagedOutput
	for _, role := range plan.OwnedOutputs {
		rawTar, ok := bundle.roleTars[role]
		if !ok {
			continue
		}
		out, err := importSingleGentooRole(ctx, plan, sctx, bundle, role, rawTar)
		if err != nil {
			return nil, err
		}
		outputs = append(outputs, out)
	}
	return outputs, nil
}

// importSingleGentooRole imports one Gentoo role tar into Space UnixFS.
func importSingleGentooRole(
	ctx context.Context,
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	bundle *stagedGentooBundle,
	role os_sources.OutputRole,
	rawTar []byte,
) (*os_sources.StagedOutput, error) {
	// Stream role tar into UnixFS enforcing ELF arch, ABI, and size limits.
	objKey := "os-sources/gentoo/" + string(role) + "-" + plan.PlanDigest[:12]
	imported, err := os_sources.ImportTarToUnixFS(ctx, sctx.Engine, objKey, bytes.NewReader(rawTar), os_sources.TarImportOptions{
		Provider:          os_sources.ProviderGentoo,
		DefaultPackage:    "gentoo",
		PathPackageOwners: bundle.pathOwners,
		ExpectedArch:      plan.TargetArch,
		ExpectedABI:       plan.TargetABI,
		Limits:            sctx.Limits,
		Timestamp:         sctx.Now,
	})
	if err != nil {
		return nil, err
	}
	return buildGentooStagedOutput(plan, sctx, role, objKey, imported, bundle.licenses)
}

// buildGentooStagedOutput reconciles Portage VDB policy and returns StagedOutput.
func buildGentooStagedOutput(
	plan *os_sources.LockedPlan,
	sctx *os_sources.StageContext,
	role os_sources.OutputRole,
	objKey string,
	imported *os_sources.ImportedTree,
	licenses []os_sources.LicenseRecord,
) (*os_sources.StagedOutput, error) {
	// Reconcile immutable root policy and /var/db/pkg VDB presence on base_root.
	pkgDB := os_sources.PackageDBSpec{}
	var reconcile *os_sources.ReconciliationReport
	if role == os_sources.OutputRoleBaseRoot {
		pkgDB = os_sources.PackageDBSpec{
			Format:           "portage-vdb",
			RootRelativePath: "var/db/pkg",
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
		Provider:              os_sources.ProviderGentoo,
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

// classifyGentooPathRole routes kernel, modules, firmware, or root paths.
func classifyGentooPathRole(clean string, wantKernel, wantMods, wantFW bool) os_sources.OutputRole {
	// Route /boot/vmlinuz*, /lib/modules*, and /lib/firmware* to owned roles.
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

// lookupGentooPkgBlob resolves a Gentoo binary archive by repository path,
// base filename, or CPV name.
func lookupGentooPkgBlob(blobs map[string][]byte, pkg os_sources.PackageRecord) ([]byte, bool) {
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

// buildGentooSandboxScript builds the offline Bubblewrap extraction script,
// materializing /var/db/pkg VDB entries only when base_root is owned.
func buildGentooSandboxScript(wantBase bool) string {
	// Extract each verified gpkg image archive and optionally record Portage VDB.
	dbInit := "mkdir -p /tmp/stage-root /tmp/out/staged\n"
	metaWork := "  mkdir -p \"$work\"\n"
	metaExtract := ""
	if wantBase {
		dbInit = "mkdir -p /tmp/stage-root/var/db/pkg /tmp/out/staged\n"
		metaWork = "  mkdir -p \"$work\" \"/tmp/stage-root/var/db/pkg/$cpv\"\n"
		metaExtract = "  meta=$(find \"$work\" -name 'metadata.tar*' ! -name '*.sig' | head -n 1)\n" +
			"  [ -n \"$meta\" ] && tar --strip-components=1 -xf \"$meta\" -C \"/tmp/stage-root/var/db/pkg/$cpv\"\n"
	}
	return "set -eu\n" +
		dbInit +
		"while read -r cpv gpkg; do\n" +
		"  [ -z \"$cpv\" ] && continue\n" +
		"  work=\"/tmp/work/$cpv\"\n" +
		metaWork +
		"  tar -xf \"/tmp/in/gpkgs/$gpkg\" -C \"$work\"\n" +
		"  img=$(find \"$work\" -name 'image.tar*' ! -name '*.sig' | head -n 1)\n" +
		"  [ -n \"$img\" ] && tar --keep-directory-symlink --strip-components=1 -xf \"$img\" -C /tmp/stage-root\n" +
		metaExtract +
		"done < /tmp/in/gpkgs/install.order\n" +
		"tar --hard-dereference --sort=name --mtime='@1700000000' --owner=0 --group=0 --numeric-owner -cf /tmp/out/staged/rootfs.tar -C /tmp/stage-root .\n"
}

var _ os_sources.Provider = (*Provider)(nil)
