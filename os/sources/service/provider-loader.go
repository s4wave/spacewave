package os_sources_service

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_arch "github.com/s4wave/spacewave/os/sources/arch"
	os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_sources_gentoo "github.com/s4wave/spacewave/os/sources/gentoo"
	os_sources_skiffos "github.com/s4wave/spacewave/os/sources/skiffos"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// loadedProviderConfigs holds the typed ResolveConfig and StageConfig loaded
// strictly from verified Space World objects for one system source provider.
type loadedProviderConfigs struct {
	// resolveConfig is the typed *<provider>.ResolveConfig passed to Provider.Resolve.
	resolveConfig any
	// stageConfig is the typed *<provider>.StageConfig passed to Provider.StagePlan.
	stageConfig any
}

// loadProviderConfigs verifies all Space World inputs referenced by sel (or
// workspace SkiffOS/Buildroot sources) and constructs typed ResolveConfig and
// StageConfig structs without ever reading host filesystem paths.
func loadProviderConfigs(
	ctx context.Context,
	parentWS world.WorldState,
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	prov os_sources.ProviderKind,
	sel *os_workspace.ProviderSourceSelection,
	ownedRoles []os_sources.OutputRole,
	boardRoleArchives map[os_sources.OutputRole][]byte,
	toolRoot *forge_sandbox.SandboxRoot,
) (*loadedProviderConfigs, error) {
	// Dispatch per provider kind using only verified Space World trees.
	ownsKernel := slices.Contains(ownedRoles, os_sources.OutputRoleKernel) ||
		slices.Contains(ownedRoles, os_sources.OutputRoleModules)
	switch prov {
	case os_sources.ProviderDebian:
		return loadDebianConfigs(ctx, parentWS, profile, sel, toolRoot)
	case os_sources.ProviderGentoo:
		return loadGentooConfigs(ctx, parentWS, profile, sel, toolRoot)
	case os_sources.ProviderArch:
		return loadArchConfigs(ctx, parentWS, profile, sel, toolRoot)
	case os_sources.ProviderBuildroot:
		return loadBuildrootConfigs(ctx, parentWS, ws, profile, sel, ownsKernel, boardRoleArchives, toolRoot)
	case os_sources.ProviderSkiffOS:
		return loadSkiffOSConfigs(ctx, parentWS, ws, profile, sel, ownsKernel, boardRoleArchives, toolRoot)
	default:
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "unsupported provider %q", prov)
	}
}

// loadDebianConfigs loads a pinned Debian APT snapshot and keyring strictly from parentWS.
func loadDebianConfigs(
	ctx context.Context,
	parentWS world.WorldState,
	profile *os_sources.TargetProfile,
	sel *os_workspace.ProviderSourceSelection,
	toolRoot *forge_sandbox.SandboxRoot,
) (*loadedProviderConfigs, error) {
	// Verify snapshot and keyring pins in parentWS and load bounded file bytes.
	snapSrc, snapFiles, keyringPins, err := loadExternalSnapshotAndKeyring(ctx, parentWS, sel)
	if err != nil {
		return nil, err
	}
	inRelease := snapFiles["InRelease"]
	release := snapFiles["Release"]
	releaseSig := firstNonEmpty(snapFiles["Release.gpg"], snapFiles["Release.sig"])
	metaBytes := inRelease
	if len(metaBytes) == 0 {
		metaBytes = release
	}

	// Resolve the Debian Packages index path and raw payload inside the verified snapshot.
	suite := firstNonEmptyString(sel.GetSuite(), "bookworm")
	comp := firstNonEmptyString(sel.GetComponent(), "main")
	idxPath := strings.TrimSpace(sel.GetPackagesIndexPath())
	var idxRaw []byte
	if idxPath != "" {
		idxRaw = snapFiles[idxPath]
	} else {
		archName := profile.Arch.DebianArch()
		candidates := []string{
			comp + "/binary-" + archName + "/Packages",
			comp + "/binary-" + archName + "/Packages.gz",
			comp + "/binary-" + archName + "/Packages.zst",
			"Packages",
		}
		for _, cand := range candidates {
			if raw, ok := snapFiles[cand]; ok {
				idxPath = cand
				idxRaw = raw
				break
			}
		}
	}
	if len(idxRaw) == 0 {
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "debian snapshot %q missing Packages index %q", snapSrc.ObjectKey, idxPath)
	}

	// Collect all .deb archive payloads stored in the verified Space snapshot.
	debs := make(map[string][]byte)
	for rel, raw := range snapFiles {
		if strings.HasSuffix(rel, ".deb") {
			debs[rel] = raw
			debs[path.Base(rel)] = raw
		}
	}
	rev := firstNonEmptyString(sel.GetSnapshotRevision(), snapSrc.CanonicalPin)
	resCfg := &os_sources_debian.ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:           "debian-" + suite + "-" + comp,
			URI:            snapSrc.ObjectKey,
			Suite:          suite,
			Component:      comp,
			Revision:       rev,
			MetadataDigest: sha256Hex(metaBytes),
			Keyring:        keyringPins,
		},
		InRelease:            inRelease,
		Release:              release,
		ReleaseSig:           releaseSig,
		PackagesIndexPath:    idxPath,
		PackagesIndexRaw:     idxRaw,
		RequestedPackages:    slices.Clone(sel.GetRequestedPackages()),
		ContainerImageDigest: strings.TrimSpace(sel.GetContainerImageDigest()),
	}
	stageCfg := &os_sources_debian.StageConfig{
		DebBlobs:            debs,
		ToolRoot:            toolRoot,
		KernelPackagePrefix: strings.TrimSpace(sel.GetKernelPackagePrefix()),
	}
	return &loadedProviderConfigs{resolveConfig: resCfg, stageConfig: stageCfg}, nil
}

// loadGentooConfigs loads a pinned Gentoo Portage binhost snapshot and keyring from parentWS.
func loadGentooConfigs(
	ctx context.Context,
	parentWS world.WorldState,
	profile *os_sources.TargetProfile,
	sel *os_workspace.ProviderSourceSelection,
	toolRoot *forge_sandbox.SandboxRoot,
) (*loadedProviderConfigs, error) {
	// Verify snapshot and keyring pins in parentWS and load bounded file bytes.
	snapSrc, snapFiles, keyringPins, err := loadExternalSnapshotAndKeyring(ctx, parentWS, sel)
	if err != nil {
		return nil, err
	}

	// Resolve the signed or clearsigned Gentoo Packages index bytes.
	idxPath := firstNonEmptyString(sel.GetPackagesIndexPath(), "Packages")
	pkgSigned := snapFiles[idxPath+".asc"]
	pkgRaw := snapFiles[idxPath]
	pkgSig := firstNonEmpty(snapFiles[idxPath+".sig"], snapFiles[idxPath+".gpg"])
	metaBytes := pkgSigned
	if len(metaBytes) == 0 {
		metaBytes = pkgRaw
	}
	if len(metaBytes) == 0 {
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "gentoo snapshot %q missing %q", snapSrc.ObjectKey, idxPath)
	}

	// Collect all .gpkg.tar / .tar.zst / .tar.gz package archives from the verified snapshot.
	pkgs := make(map[string][]byte)
	for rel, raw := range snapFiles {
		if strings.HasSuffix(rel, ".gpkg.tar") || strings.HasSuffix(rel, ".tar.zst") || strings.HasSuffix(rel, ".tar.gz") {
			pkgs[rel] = raw
			pkgs[path.Base(rel)] = raw
		}
	}

	// Construct the Gentoo ResolveConfig and StageConfig with canonical CHOST and profile.
	chost := strings.TrimSpace(sel.GetChost())
	if chost == "" {
		chost = defaultGentooCHOST(profile.Arch, profile.UserspaceABI)
	}
	profPath := firstNonEmptyString(sel.GetProfilePath(), "default/linux/"+profile.Arch.GentooArch()+"/23.0")
	suite := firstNonEmptyString(sel.GetSuite(), profPath)
	rev := firstNonEmptyString(sel.GetSnapshotRevision(), snapSrc.CanonicalPin)
	resCfg := &os_sources_gentoo.ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:           "gentoo-binhost",
			URI:            snapSrc.ObjectKey,
			Suite:          suite,
			Component:      strings.TrimSpace(sel.GetComponent()),
			Revision:       rev,
			MetadataDigest: sha256Hex(metaBytes),
			Keyring:        keyringPins,
		},
		ProfilePath:          profPath,
		CHOST:                chost,
		USEFlags:             slices.Clone(sel.GetUseFlags()),
		PackagesIndexSigned:  pkgSigned,
		PackagesIndexRaw:     pkgRaw,
		PackagesIndexSig:     pkgSig,
		ManifestRaw:          snapFiles["Manifest"],
		RequestedAtoms:       slices.Clone(sel.GetRequestedPackages()),
		ContainerImageDigest: strings.TrimSpace(sel.GetContainerImageDigest()),
	}
	stageCfg := &os_sources_gentoo.StageConfig{
		PackageBlobs: pkgs,
		ToolRoot:     toolRoot,
	}
	return &loadedProviderConfigs{resolveConfig: resCfg, stageConfig: stageCfg}, nil
}

// loadArchConfigs loads a pinned Arch Linux pacman sync DB, signatures, and packages from parentWS.
func loadArchConfigs(
	ctx context.Context,
	parentWS world.WorldState,
	_ *os_sources.TargetProfile,
	sel *os_workspace.ProviderSourceSelection,
	toolRoot *forge_sandbox.SandboxRoot,
) (*loadedProviderConfigs, error) {
	// Verify snapshot and keyring pins in parentWS and locate the signed sync DB.
	snapSrc, snapFiles, keyringPins, err := loadExternalSnapshotAndKeyring(ctx, parentWS, sel)
	if err != nil {
		return nil, err
	}
	suite := firstNonEmptyString(sel.GetSuite(), "core")
	idxPath := strings.TrimSpace(sel.GetPackagesIndexPath())
	var syncDBRaw []byte
	if idxPath != "" {
		syncDBRaw = snapFiles[idxPath]
	} else {
		for _, cand := range []string{suite + ".db.tar.zst", suite + ".db.tar.gz", suite + ".db"} {
			if raw, ok := snapFiles[cand]; ok {
				idxPath = cand
				syncDBRaw = raw
				break
			}
		}
	}
	syncDBSig := firstNonEmpty(snapFiles[idxPath+".sig"], snapFiles[suite+".db.sig"])
	if len(syncDBRaw) == 0 {
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "arch snapshot %q missing sync DB %q", snapSrc.ObjectKey, idxPath)
	}

	// Collect all .pkg.tar.* archive payloads and optional detached signatures.
	pkgBlobs := make(map[string][]byte)
	pkgSigs := make(map[string][]byte)
	for rel, raw := range snapFiles {
		if strings.HasSuffix(rel, ".pkg.tar.zst.sig") || strings.HasSuffix(rel, ".pkg.tar.gz.sig") {
			base := strings.TrimSuffix(rel, ".sig")
			pkgSigs[base] = raw
			pkgSigs[path.Base(base)] = raw
		} else if strings.HasSuffix(rel, ".pkg.tar.zst") || strings.HasSuffix(rel, ".pkg.tar.gz") {
			pkgBlobs[rel] = raw
			pkgBlobs[path.Base(rel)] = raw
		}
	}
	rev := firstNonEmptyString(sel.GetSnapshotRevision(), snapSrc.CanonicalPin)
	resCfg := &os_sources_arch.ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:           "arch-" + suite,
			URI:            snapSrc.ObjectKey,
			Suite:          suite,
			Revision:       rev,
			MetadataDigest: sha256Hex(syncDBRaw),
			Keyring:        keyringPins,
		},
		SyncDBRaw:            syncDBRaw,
		SyncDBSig:            syncDBSig,
		RequestedPackages:    slices.Clone(sel.GetRequestedPackages()),
		ContainerImageDigest: strings.TrimSpace(sel.GetContainerImageDigest()),
	}
	stageCfg := &os_sources_arch.StageConfig{
		PackageBlobs: pkgBlobs,
		PackageSigs:  pkgSigs,
		ToolRoot:     toolRoot,
	}
	return &loadedProviderConfigs{resolveConfig: resCfg, stageConfig: stageCfg}, nil
}

// loadBuildrootConfigs loads pinned Buildroot defconfig, show-info, and role archives from parentWS.
func loadBuildrootConfigs(
	ctx context.Context,
	parentWS world.WorldState,
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	sel *os_workspace.ProviderSourceSelection,
	ownsKernel bool,
	boardRoleArchives map[os_sources.OutputRole][]byte,
	toolRoot *forge_sandbox.SandboxRoot,
) (*loadedProviderConfigs, error) {
	// Resolve the Buildroot source input from sel.SnapshotInput or workspace Buildroot/SkiffOS pins.
	snapInput := resolveBuildrootSnapshotInput(ws, sel)
	snapSrc, err := VerifyPinnedSpaceInput(ctx, parentWS, snapInput)
	if err != nil {
		return nil, err
	}
	snapFiles, err := ReadPinnedSourceFiles(ctx, parentWS, snapSrc)
	if err != nil {
		return nil, err
	}

	// Assemble Buildroot ResolveConfig and role archives with verified SHA-256 digests.
	brCfg, err := buildBuildrootResolveConfig(ws, profile, sel, ownsKernel, snapSrc, snapFiles)
	if err != nil {
		return nil, err
	}
	archives, digests := collectRoleArchives(snapFiles, boardRoleArchives)
	stageCfg := &os_sources_buildroot.StageConfig{
		RoleArchives:       archives,
		RoleArchiveDigests: digests,
		PackagesFileList:   snapFiles["packages-file-list.txt"],
		ToolRoot:           toolRoot,
	}
	return &loadedProviderConfigs{resolveConfig: brCfg, stageConfig: stageCfg}, nil
}

// loadSkiffOSConfigs loads pinned SkiffOS layers, workspace overrides, Buildroot
// show-info, and role archives strictly from parentWS.
func loadSkiffOSConfigs(
	ctx context.Context,
	parentWS world.WorldState,
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	sel *os_workspace.ProviderSourceSelection,
	ownsKernel bool,
	boardRoleArchives map[os_sources.OutputRole][]byte,
	toolRoot *forge_sandbox.SandboxRoot,
) (*loadedProviderConfigs, error) {
	// Verify the SkiffOS Space snapshot input and read its bounded files.
	snapInput := resolveSkiffOSSnapshotInput(ws, sel)
	snapSrc, err := VerifyPinnedSpaceInput(ctx, parentWS, snapInput)
	if err != nil {
		return nil, err
	}
	snapFiles, err := ReadPinnedSourceFiles(ctx, parentWS, snapSrc)
	if err != nil {
		return nil, err
	}
	brCfg, err := buildBuildrootResolveConfig(ws, profile, sel, ownsKernel, snapSrc, snapFiles)
	if err != nil {
		return nil, err
	}

	// Compose SkiffOS board layer and workspace override fragments bottom-to-top.
	layers := buildSkiffOSLayerSpecs(ws, profile, ownsKernel, snapSrc, snapFiles)
	skiffRev := firstNonEmptyString(ws.GetSkiffosRevision(), sel.GetSnapshotRevision(), snapSrc.CanonicalPin)
	resCfg := &os_sources_skiffos.ResolveConfig{
		SkiffOSSnapshot: os_sources.RepoSnapshotPin{
			Name:     "skiffos",
			URI:      snapSrc.ObjectKey,
			Revision: skiffRev,
		},
		Layers:    layers,
		Buildroot: *brCfg,
	}
	archives, digests := collectRoleArchives(snapFiles, boardRoleArchives)
	stageCfg := &os_sources_skiffos.StageConfig{
		Buildroot: os_sources_buildroot.StageConfig{
			RoleArchives:       archives,
			RoleArchiveDigests: digests,
			PackagesFileList:   snapFiles["packages-file-list.txt"],
			ToolRoot:           toolRoot,
		},
	}
	return &loadedProviderConfigs{resolveConfig: resCfg, stageConfig: stageCfg}, nil
}

// loadExternalSnapshotAndKeyring verifies and reads the snapshot and keyring
// Space objects required by Debian, Gentoo, or Arch.
func loadExternalSnapshotAndKeyring(
	ctx context.Context,
	parentWS world.WorldState,
	sel *os_workspace.ProviderSourceSelection,
) (*VerifiedSpaceSource, map[string][]byte, []os_sources.KeyringPin, error) {
	// Verify snapshot and keyring pins strictly against parentWS.
	if sel == nil {
		return nil, nil, nil, errors.Wrap(ErrUnpinnedSource, "provider selection is required")
	}
	snapSrc, err := VerifyPinnedSpaceInput(ctx, parentWS, sel.GetSnapshotInput())
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "snapshot_input")
	}
	keySrc, err := VerifyPinnedSpaceInput(ctx, parentWS, sel.GetKeyringInput())
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "keyring_input")
	}

	// Read bounded snapshot and keyring bytes and extract public key pins.
	snapFiles, err := ReadPinnedSourceFiles(ctx, parentWS, snapSrc)
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "read snapshot_input")
	}
	keyFiles, err := ReadPinnedSourceFiles(ctx, parentWS, keySrc)
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "read keyring_input")
	}
	pins, err := parseKeyringPins(keySrc.ObjectKey, keyFiles)
	if err != nil {
		return nil, nil, nil, err
	}
	return snapSrc, snapFiles, pins, nil
}

// parseKeyringPins extracts Ed25519 and OpenPGP public key pins from verified
// Space World keyring files.
func parseKeyringPins(objKey string, files map[string][]byte) ([]os_sources.KeyringPin, error) {
	// Parse keys in sorted filename order for deterministic trust evidence.
	var pins []os_sources.KeyringPin
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		raw := files[name]
		if len(raw) == 0 {
			continue
		}
		lower := strings.ToLower(name)
		switch {
		case strings.HasSuffix(lower, ".gpg") || strings.HasSuffix(lower, ".pgp") || strings.HasSuffix(lower, ".asc") ||
			strings.Contains(string(raw), "BEGIN PGP PUBLIC KEY BLOCK"):
			pins = append(pins, os_sources.KeyringPin{
				Format:    "openpgp",
				KeyID:     sha256Hex(raw)[:16],
				PublicKey: raw,
			})
		case len(raw) == ed25519.PublicKeySize:
			pins = append(pins, os_sources.KeyringPin{
				Format:    "ed25519",
				KeyID:     sha256Hex(raw)[:16],
				PublicKey: raw,
			})
		default:
			trimmed := strings.TrimSpace(string(raw))
			if decoded, derr := hex.DecodeString(trimmed); derr == nil && len(decoded) == ed25519.PublicKeySize {
				pins = append(pins, os_sources.KeyringPin{
					Format:    "ed25519",
					KeyID:     sha256Hex(decoded)[:16],
					PublicKey: decoded,
				})
			}
		}
	}
	if len(pins) == 0 {
		return nil, errors.Wrapf(os_sources.ErrUntrustedSignature, "keyring object %q contains no valid ed25519 or openpgp public key", objKey)
	}
	return pins, nil
}

// buildBuildrootResolveConfig extracts defconfig, linux config, and show-info
// from verified Space files and workspace pins.
func buildBuildrootResolveConfig(
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	sel *os_workspace.ProviderSourceSelection,
	ownsKernel bool,
	snapSrc *VerifiedSpaceSource,
	snapFiles map[string][]byte,
) (*os_sources_buildroot.ResolveConfig, error) {
	// Read show-info.json and defconfig from the verified Space snapshot.
	showInfo := firstNonEmpty(snapFiles["show-info.json"], snapFiles["buildroot/show-info.json"])
	if len(showInfo) == 0 {
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "source %q missing show-info.json", snapSrc.ObjectKey)
	}
	defconfig := firstNonEmpty(snapFiles["defconfig"], snapFiles[".config"], snapFiles["buildroot/defconfig"])
	if len(defconfig) == 0 {
		defconfig = []byte(ws.GetOverrideFragment("buildroot/override"))
	}
	var linuxCfg []byte
	if ownsKernel {
		linuxCfg = firstNonEmpty(snapFiles["linux.config"], snapFiles["kernel/config"])
		if len(linuxCfg) == 0 && strings.TrimSpace(ws.GetOverrideFragment("kernel/override")) != "" {
			linuxCfg = []byte(ws.GetOverrideFragment("kernel/override"))
		}
	}

	// Build the pinned Buildroot ResolveConfig with computed SHA-256 digests.
	brRev := firstNonEmptyString(ws.GetBuildrootRevision(), ws.GetSkiffosRevision(), sel.GetSnapshotRevision(), snapSrc.CanonicalPin)
	krel := ""
	if ownsKernel {
		krel = firstNonEmptyString(ws.GetLinuxRevision(), strings.TrimSpace(string(snapFiles["kernel.release"])))
	}
	cfg := &os_sources_buildroot.ResolveConfig{
		BuildrootSnapshot: os_sources.RepoSnapshotPin{
			Name:     "buildroot",
			URI:      snapSrc.ObjectKey,
			Revision: brRev,
		},
		ToolchainPin:         "buildroot-" + string(profile.Arch) + "-" + string(profile.UserspaceABI),
		DefconfigRaw:         defconfig,
		DefconfigDigest:      sha256Hex(defconfig),
		LinuxConfigRaw:       linuxCfg,
		KernelRelease:        krel,
		ShowInfoJSON:         showInfo,
		ShowInfoDigest:       sha256Hex(showInfo),
		BootProtocol:         profile.BootProtocol,
		ContainerImageDigest: strings.TrimSpace(sel.GetContainerImageDigest()),
	}
	if len(linuxCfg) > 0 {
		cfg.LinuxConfigDigest = sha256Hex(linuxCfg)
	}
	return cfg, nil
}

// buildSkiffOSLayerSpecs builds ordered LayerSpecs from workspace layers,
// verified snapshot configs, and workspace Kconfig override fragments.
func buildSkiffOSLayerSpecs(
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	ownsKernel bool,
	snapSrc *VerifiedSpaceSource,
	snapFiles map[string][]byte,
) []os_sources_skiffos.LayerSpec {
	// Seed the pinned board layer with defconfig and optional linux config when owning kernel.
	boardName := firstNonEmptyString(ws.GetBoard(), "intel/x64")
	skiffRev := firstNonEmptyString(ws.GetSkiffosRevision(), snapSrc.CanonicalPin)
	boardBR := make(map[string][]byte)
	if def := firstNonEmpty(snapFiles["defconfig"], snapFiles[".config"], snapFiles["buildroot/defconfig"]); len(def) > 0 {
		boardBR["buildroot/defconfig"] = def
	}
	boardKernel := make(map[string][]byte)
	if ownsKernel {
		if lcfg := firstNonEmpty(snapFiles["linux.config"], snapFiles["kernel/config"]); len(lcfg) > 0 {
			boardKernel["kernel/config"] = lcfg
		}
	}
	layers := []os_sources_skiffos.LayerSpec{
		{
			Name:               boardName,
			Revision:           skiffRev,
			SourceURI:          snapSrc.ObjectKey,
			IsBoardLayer:       true,
			BootProtocol:       profile.BootProtocol,
			BuildrootFragments: boardBR,
			KernelFragments:    boardKernel,
		},
	}

	// Append workspace override fragments as the topmost layer so provenance tracks local edits.
	brOv := make(map[string][]byte)
	kOv := make(map[string][]byte)
	for _, frag := range ws.GetOverrideFragments() {
		p := strings.TrimSpace(frag.GetPath())
		if p == "" || strings.TrimSpace(frag.GetContent()) == "" {
			continue
		}
		if strings.Contains(strings.ToLower(p), "kernel") {
			if ownsKernel {
				kOv[p] = []byte(frag.GetContent())
			}
		} else {
			brOv[p] = []byte(frag.GetContent())
		}
	}
	if len(brOv) > 0 || len(kOv) > 0 {
		layers = append(layers, os_sources_skiffos.LayerSpec{
			Name:               "workspace/override",
			Revision:           ws.GetBaseRevisionDigest(),
			SourceURI:          ws.GetName(),
			BuildrootFragments: brOv,
			KernelFragments:    kOv,
		})
	}
	return layers
}

// collectRoleArchives extracts role tar archives from snapshot files and overlays
// any explicit caller-supplied boardRoleArchives with SHA-256 digests.
func collectRoleArchives(
	snapFiles map[string][]byte,
	explicit map[os_sources.OutputRole][]byte,
) (map[os_sources.OutputRole][]byte, map[os_sources.OutputRole]string) {
	// Map conventional role tar filenames from the verified Space snapshot.
	roleFiles := map[os_sources.OutputRole]string{
		os_sources.OutputRoleBaseRoot:        "base_root.tar",
		os_sources.OutputRoleKernel:          "kernel.tar",
		os_sources.OutputRoleModules:         "modules.tar",
		os_sources.OutputRoleFirmware:        "firmware.tar",
		os_sources.OutputRoleDeviceTrees:     "device_trees.tar",
		os_sources.OutputRoleBootloader:      "bootloader.tar",
		os_sources.OutputRoleInitramfsInputs: "initramfs_inputs.tar",
	}
	archives := make(map[os_sources.OutputRole][]byte)
	digests := make(map[os_sources.OutputRole]string)
	for role, fname := range roleFiles {
		if raw := firstNonEmpty(snapFiles[fname], snapFiles["roles/"+fname]); len(raw) > 0 {
			archives[role] = raw
			digests[role] = sha256Hex(raw)
		}
	}
	for role, raw := range explicit {
		if len(raw) > 0 {
			archives[role] = raw
			digests[role] = sha256Hex(raw)
		}
	}
	return archives, digests
}

// extractDraftState builds an os_sources.DraftState for slot from ws so
// os_sources.SwitchProvider lists every uncarried provider-specific setting.
func extractDraftState(
	ws *os_workspace.SkiffOSWorkspace,
	slot SourceSlot,
) *os_sources.DraftState {
	// Select the active provider and selection for slot.
	var prov os_sources.ProviderKind
	var sel *os_workspace.ProviderSourceSelection
	if slot == SourceSlot_SOURCE_SLOT_KERNEL {
		prov, _ = providerKindFromWorkspace(ws.EffectiveKernelProvider())
		sel = ws.GetSystemSources().GetKernel()
	} else {
		prov, _ = providerKindFromWorkspace(ws.EffectiveBaseRootProvider())
		sel = ws.GetSystemSources().GetBaseRoot()
	}
	settings := extractSelectionSettings(ws, slot, prov, sel)
	kmode := kernelConfigModeFromProto(sel.GetKernelConfigMode(), prov)
	return &os_sources.DraftState{
		Provider:         prov,
		Settings:         settings,
		KernelConfigMode: kmode,
	}
}

// extractSelectionSettings collects provider-specific configuration keys from
// a selection and workspace Kconfig override fragments for SwitchProvider diffing.
func extractSelectionSettings(
	ws *os_workspace.SkiffOSWorkspace,
	slot SourceSlot,
	prov os_sources.ProviderKind,
	sel *os_workspace.ProviderSourceSelection,
) map[string]string {
	// Extract workspace Kconfig override symbols for SkiffOS/Buildroot providers.
	out := make(map[string]string)
	if prov == os_sources.ProviderSkiffOS || prov == os_sources.ProviderBuildroot {
		prefix := "BR2_"
		if slot == SourceSlot_SOURCE_SLOT_KERNEL {
			prefix = "CONFIG_"
		}
		for _, frag := range ws.GetOverrideFragments() {
			for line := range strings.Lines(frag.GetContent()) {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" {
					continue
				}
				if strings.HasPrefix(trimmed, "# ") && strings.HasSuffix(trimmed, " is not set") {
					sym := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "# "), " is not set"))
					if strings.HasPrefix(sym, prefix) {
						out[sym] = "n"
					}
					continue
				}
				if k, v, ok := strings.Cut(trimmed, "="); ok && strings.HasPrefix(strings.TrimSpace(k), prefix) {
					out[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
		}
	}

	// Extract distribution-specific package, USE flag, profile, and CHOST settings.
	if sel == nil {
		return out
	}
	for _, pkg := range sel.GetRequestedPackages() {
		if p := strings.TrimSpace(pkg); p != "" {
			out["pkg:"+p] = "requested"
		}
	}
	for _, flag := range sel.GetUseFlags() {
		if f := strings.TrimSpace(flag); f != "" {
			out["USE:"+f] = "enabled"
		}
	}
	if p := strings.TrimSpace(sel.GetProfilePath()); p != "" {
		out["PROFILE"] = p
	}
	if c := strings.TrimSpace(sel.GetChost()); c != "" {
		out["CHOST"] = c
	}
	return out
}

// resolveBuildrootSnapshotInput selects the pinned Space input for Buildroot.
func resolveBuildrootSnapshotInput(
	ws *os_workspace.SkiffOSWorkspace,
	sel *os_workspace.ProviderSourceSelection,
) *os_workspace.PinnedSpaceInput {
	if sel != nil && strings.TrimSpace(sel.GetSnapshotInput().GetObjectKey()) != "" {
		return sel.GetSnapshotInput()
	}
	if key := strings.TrimSpace(ws.GetBuildrootSourceKey()); key != "" {
		return &os_workspace.PinnedSpaceInput{ObjectKey: key, Pin: ws.GetBuildrootRevision()}
	}
	return &os_workspace.PinnedSpaceInput{ObjectKey: ws.GetSkiffosSourceKey(), Pin: ws.GetSkiffosRevision()}
}

// resolveSkiffOSSnapshotInput selects the pinned Space input for SkiffOS.
func resolveSkiffOSSnapshotInput(
	ws *os_workspace.SkiffOSWorkspace,
	sel *os_workspace.ProviderSourceSelection,
) *os_workspace.PinnedSpaceInput {
	if sel != nil && strings.TrimSpace(sel.GetSnapshotInput().GetObjectKey()) != "" {
		return sel.GetSnapshotInput()
	}
	return &os_workspace.PinnedSpaceInput{ObjectKey: ws.GetSkiffosSourceKey(), Pin: ws.GetSkiffosRevision()}
}

// defaultGentooCHOST derives a canonical CHOST tuple from target arch and ABI.
func defaultGentooCHOST(arch os_sources.Arch, abi os_sources.UserspaceABI) string {
	libc := "gnu"
	if abi == os_sources.ABIMusl {
		libc = "musl"
	}
	switch arch {
	case os_sources.ArchARM64:
		return "aarch64-unknown-linux-" + libc
	case os_sources.ArchRISCV64:
		return "riscv64-unknown-linux-" + libc
	case os_sources.ArchARMHF:
		return "armv7a-unknown-linux-" + libc + "eabihf"
	default:
		return "x86_64-pc-linux-" + libc
	}
}

// sha256Hex computes the lowercase SHA-256 hex digest of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// firstNonEmpty returns the first non-empty byte slice in vals.
func firstNonEmpty(vals ...[]byte) []byte {
	for _, v := range vals {
		if len(v) > 0 {
			return v
		}
	}
	return nil
}

// firstNonEmptyString returns the first non-whitespace string in vals.
func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
