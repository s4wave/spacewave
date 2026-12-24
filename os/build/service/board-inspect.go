package os_build_service

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

const (
	// maxBoardInspectReadBytes bounds per-file in-memory reads during board
	// artifact ELF/header/Kconfig inspection so large rootfs/kernel blobs never
	// exhaust memory while still streaming full SHA-256 digests.
	maxBoardInspectReadBytes = 4 << 20
	// boardInspectHeaderBytes reads enough leading bytes to detect ELF magic,
	// x86 bzImage boot headers (offset 510..518), and ARM64 Image magic (offset 56..60).
	boardInspectHeaderBytes = 1024
)

// inspectedBoardTree holds strictly verified facts derived by inspecting an
// actual board Forge Job UnixFS output tree (plus optional resolved Kconfig).
type inspectedBoardTree struct {
	// Manifest holds the verified UnixFS tree entries, sizes, and digest.
	Manifest *os_build.TreeManifest
	// FileOwners lists sorted file ownership records extracted from the tree.
	FileOwners []os_sources.FileOwnership
	// Services lists init services detected under systemd or OpenRC paths.
	Services []os_sources.ServiceUnit
	// PackageDB holds any native package database detected in a board base root.
	PackageDB os_sources.PackageDBSpec
	// DetectedArch is the verified architecture from ELF or kernel image headers.
	DetectedArch os_sources.Arch
	// DetectedABI is the verified userspace ABI from non-module ELF PT_INTERP.
	DetectedABI os_sources.UserspaceABI
	// DetectedBootProtocols records boot protocols verified from real boot artifacts.
	DetectedBootProtocols map[os_sources.BootProtocol]struct{}
	// KernelRelease is the verified kernel release extracted from config/paths.
	KernelRelease string
	// ModuleRelease is the verified module release from .modinfo vermagic/paths.
	ModuleRelease string
	// KernelConfig holds parsed CONFIG_* entries from actual Kconfig files.
	KernelConfig map[string]string
	// HasKernelConfig reports whether an actual built Linux Kconfig file was parsed.
	HasKernelConfig bool
	// DetectedDrivers holds normalized driver names from real .ko/modules.builtin files.
	DetectedDrivers map[string]struct{}
	// DetectedFirmware holds firmware relative paths detected under firmware directories.
	DetectedFirmware map[string]struct{}
	// HasKernelImage reports whether an actual kernel image artifact was found.
	HasKernelImage bool
	// HasModulesTree reports whether an actual kernel modules tree was found.
	HasModulesTree bool
	// HasBootloaderArtifact reports whether an actual bootloader artifact was found.
	HasBootloaderArtifact bool
	// HasDeviceTree reports whether an actual .dtb/.dtbo file was found.
	HasDeviceTree bool
	// HasUserspaceELF reports whether a non-module userspace ELF binary was found.
	HasUserspaceELF bool
	// HasFirmwareFiles reports whether actual firmware files were found.
	HasFirmwareFiles bool
	// HasInitramfsInputs reports whether initramfs/cpio input artifacts were found.
	HasInitramfsInputs bool
}

// inspectBoardOutputTree walks rootRef inside childWS and derives verified
// architecture, ABI, boot protocol, kernel release, kernel config, drivers,
// firmware, services, and file ownership from real artifact bytes and paths.
func inspectBoardOutputTree(
	ctx context.Context,
	childWS world.WorldState,
	plan *os_build.Plan,
	rawSnap *os_build.RunSnapshot,
	boardProv os_sources.ProviderKind,
	treeName string,
	rootRef *block.BlockRef,
) (*inspectedBoardTree, error) {
	// Require a mounted child WorldState and non-empty UnixFS root BlockRef.
	if childWS == nil || rootRef == nil || rootRef.GetEmpty() {
		return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board output tree %q is missing", treeName)
	}

	// Stream and inspect every entry beneath rootRef inside childWS.
	var res *inspectedBoardTree
	var entries []os_build.ArtifactEntry
	var totalBytes int64
	err := childWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Start over on a replay.
		entries, totalBytes = nil, 0
		res = &inspectedBoardTree{
			DetectedBootProtocols: make(map[os_sources.BootProtocol]struct{}),
			KernelConfig:          make(map[string]string),
			DetectedDrivers:       make(map[string]struct{}),
			DetectedFirmware:      make(map[string]struct{}),
		}

		// Open a read-only UnixFS directory handle at rootRef and walk recursively.
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		treeFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, herr := unixfs.NewFSHandle(treeFS)
		if herr != nil {
			return herr
		}
		defer handle.Release()
		return walkBoardUnixFSTree(ctx, handle, "", boardProv, res, &entries, &totalBytes)
	})
	if err != nil {
		return nil, err
	}

	// Also inspect resolved kernel configs from whole-mode solve outputs or graph-mode materialized inputs.
	if err := inspectBoardResolvedConfigs(ctx, childWS, plan, rawSnap, res); err != nil {
		return nil, err
	}

	// Finalize deterministic TreeManifest and sorted FileOwnership slice.
	slices.SortFunc(entries, func(a, b os_build.ArtifactEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	slices.SortFunc(res.FileOwners, func(a, b os_sources.FileOwnership) int {
		return cmp.Compare(a.Path, b.Path)
	})
	mh := sha256.New()
	for _, e := range entries {
		_, _ = mh.Write([]byte(e.Path + "\x00" + e.SHA256 + "\x00" + e.SymlinkTarget + "\x00"))
	}
	res.Manifest = &os_build.TreeManifest{
		Name:       treeName,
		RootRef:    rootRef.MarshalString(),
		EntryCount: len(entries),
		TotalBytes: totalBytes,
		Digest:     hex.EncodeToString(mh.Sum(nil)),
		Entries:    entries,
	}
	return res, nil
}

// walkBoardUnixFSTree recursively walks dirHandle, hashing every entry and
// extracting real ELF, kernel image, module, firmware, boot, and root metadata.
func walkBoardUnixFSTree(
	ctx context.Context,
	dirHandle *unixfs.FSHandle,
	prefix string,
	boardProv os_sources.ProviderKind,
	res *inspectedBoardTree,
	entries *[]os_build.ArtifactEntry,
	totalBytes *int64,
) error {
	// List children in sorted order for deterministic inspection.
	var dirents []unixfs.FSCursorDirent
	if err := dirHandle.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		dirents = append(dirents, ent)
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(dirents, func(a, b unixfs.FSCursorDirent) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})
	for _, ent := range dirents {
		name := ent.GetName()
		if name == "." || name == ".." {
			continue
		}
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		switch {
		case ent.GetIsDirectory():
			child, err := dirHandle.Lookup(ctx, name)
			if err != nil {
				return err
			}
			res.FileOwners = append(res.FileOwners, os_sources.FileOwnership{
				Path:     rel,
				Provider: boardProv,
				Package:  "board-adapter",
				Mode:     0o755,
				IsDir:    true,
			})
			walkErr := walkBoardUnixFSTree(ctx, child, rel, boardProv, res, entries, totalBytes)
			child.Release()
			if walkErr != nil {
				return walkErr
			}
		case ent.GetIsSymlink():
			child, err := dirHandle.Lookup(ctx, name)
			if err != nil {
				return err
			}
			parts, isAbs, rerr := child.Readlink(ctx, "")
			child.Release()
			if rerr != nil {
				return rerr
			}
			target := strings.Join(parts, "/")
			if isAbs {
				target = "/" + target
			}
			*entries = append(*entries, os_build.ArtifactEntry{
				Path:          rel,
				Mode:          fs.ModeSymlink | 0o777,
				SymlinkTarget: target,
			})
			res.FileOwners = append(res.FileOwners, os_sources.FileOwnership{
				Path:          rel,
				Provider:      boardProv,
				Package:       "board-adapter",
				Mode:          uint32(fs.ModeSymlink | 0o777),
				SymlinkTarget: target,
			})
			recordBoardPathMetadata(rel, res)
		case ent.GetIsFile():
			size, modePerm, sumHex, inspectErr := inspectBoardRegularFile(ctx, dirHandle, name, rel, res)
			if inspectErr != nil {
				return inspectErr
			}
			*totalBytes += size
			*entries = append(*entries, os_build.ArtifactEntry{
				Path:   rel,
				Size:   size,
				Mode:   fs.FileMode(modePerm),
				SHA256: sumHex,
			})
			res.FileOwners = append(res.FileOwners, os_sources.FileOwnership{
				Path:     rel,
				Provider: boardProv,
				Package:  "board-adapter",
				Size:     size,
				Mode:     modePerm,
				SHA256:   sumHex,
			})
		}
	}
	return nil
}

// inspectBoardRegularFile streams a single regular file to compute its full
// SHA-256 digest while inspecting bounded header/ELF/Kconfig/module bytes.
func inspectBoardRegularFile(
	ctx context.Context,
	dirHandle *unixfs.FSHandle,
	name string,
	rel string,
	res *inspectedBoardTree,
) (int64, uint32, string, error) {
	// Open the UnixFS file handle and record path-level metadata first.
	f, err := unixfs_iofs.NewFS(ctx, dirHandle).Open(name)
	if err != nil {
		return 0, 0, "", err
	}
	defer f.Close() //nolint:errcheck
	modePerm := uint32(0o644)
	if st, serr := f.Stat(); serr == nil {
		modePerm = uint32(st.Mode().Perm())
	}
	recordBoardPathMetadata(rel, res)

	// Read a bounded prefix to classify ELF, kernel header, Kconfig, or release text.
	h := sha256.New()
	var headBuf [boardInspectHeaderBytes]byte
	nHead, readErr := io.ReadFull(f, headBuf[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return 0, 0, "", readErr
	}
	prefix := headBuf[:nHead]
	_, _ = h.Write(prefix)
	total := int64(nHead)

	// Inspect the full bounded payload when the file is an ELF, Kconfig, release, or modules.builtin file.
	isELF := len(prefix) >= 4 && bytes.Equal(prefix[:4], []byte{0x7f, 'E', 'L', 'F'})
	needFull := isELF || isBoardKernelConfigPath(rel) || isBoardReleasePath(rel) || isBoardModulesBuiltinPath(rel)
	var fullData []byte
	if needFull {
		var buf bytes.Buffer
		buf.Write(prefix)
		limited := io.LimitReader(f, maxBoardInspectReadBytes-int64(len(prefix)))
		nMore, cErr := io.Copy(io.MultiWriter(h, &buf), limited)
		if cErr != nil {
			return 0, 0, "", cErr
		}
		total += nMore
		fullData = buf.Bytes()
	}

	// Drain any remaining bytes into the SHA-256 digest without buffering.
	nRest, drainErr := io.Copy(h, f)
	if drainErr != nil {
		return 0, 0, "", drainErr
	}
	total += nRest

	// Extract verified ELF, kernel image header, Kconfig, and module metadata.
	if isELF {
		if err := recordBoardELFMetadata(rel, fullData, res); err != nil {
			return 0, 0, "", err
		}
	} else {
		if err := recordBoardKernelImageHeader(rel, prefix, res); err != nil {
			return 0, 0, "", err
		}
	}
	if isBoardKernelConfigPath(rel) {
		if err := recordBoardKernelConfigBytes(fullData, res, true); err != nil {
			return 0, 0, "", err
		}
		res.HasKernelConfig = true
	}
	if isBoardReleasePath(rel) {
		if relStr := strings.TrimSpace(string(fullData)); relStr != "" {
			if err := recordBoardKernelRelease(relStr, res); err != nil {
				return 0, 0, "", err
			}
		}
	}
	if isBoardModulesBuiltinPath(rel) {
		recordModulesBuiltinBytes(fullData, res)
	}
	return total, modePerm, hex.EncodeToString(h.Sum(nil)), nil
}

// inspectBoardResolvedConfigs inspects actual Linux Kconfig files emitted by
// completed Forge tasks (post-build resolved outputs, graph linux package pkg
// outputs, and whole-mode solve resolved outputs when no post-build config was
// emitted). It never reads pre-build inputs (os-build/input/cfg,
// os-build/input/resolved, or linux.fragment) as evidence of built kernel options.
func inspectBoardResolvedConfigs(
	ctx context.Context,
	childWS world.WorldState,
	plan *os_build.Plan,
	rawSnap *os_build.RunSnapshot,
	res *inspectedBoardTree,
) error {
	// Stop immediately when the final assembled images tree already supplied a built kernel config.
	if res.HasKernelConfig || rawSnap == nil || len(rawSnap.Tasks) == 0 {
		return nil
	}

	// Inspect completed task outputs in strict authority tiers, stopping at the first tier
	// that supplies an actual Linux kernel config file.
	seenRefs := make(map[string]struct{})
	onConfig := func(data []byte) error {
		return recordBoardKernelConfigBytes(data, res, false)
	}
	tiers := [][]*block.BlockRef{
		collectPostBuildResolvedOutputRefs(plan, rawSnap),
		collectKernelPackageOutputRefs(plan, rawSnap),
		collectPreCompileResolvedOutputRefs(plan, rawSnap),
	}
	for _, tier := range tiers {
		foundInTier := false
		for _, ref := range tier {
			key := ref.MarshalString()
			if _, dup := seenRefs[key]; dup {
				continue
			}
			seenRefs[key] = struct{}{}
			found, err := inspectResolvedConfigTree(ctx, childWS, ref, onConfig)
			if err != nil {
				return err
			}
			if found {
				foundInTier = true
			}
		}
		if foundInTier {
			res.HasKernelConfig = true
			return nil
		}
	}
	return nil
}

// collectPostBuildResolvedOutputRefs returns non-empty "resolved" OutputRefs from
// completed post-build tasks in deterministic priority order: PrimaryOutputStep,
// assemble, compile, and any graph kernel package step.
func collectPostBuildResolvedOutputRefs(plan *os_build.Plan, rawSnap *os_build.RunSnapshot) []*block.BlockRef {
	// Order authoritative post-build steps before any pre-compile solve step.
	var names []string
	seen := make(map[string]struct{})
	addName := func(name string) {
		// Append each completed non-handoff, non-solve task name once.
		if name == "" || name == handoffStepName || name == "solve" {
			return
		}
		if _, dup := seen[name]; dup {
			return
		}
		ts := rawSnap.Tasks[name]
		if ts == nil || !ts.Complete {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	if plan != nil {
		addName(plan.PrimaryOutputStep)
	}
	addName("assemble")
	addName("compile")
	for _, stepName := range collectKernelStepNames(plan, rawSnap) {
		addName(stepName)
	}

	// Collect non-empty "resolved" output refs from those completed post-build tasks.
	var refs []*block.BlockRef
	for _, name := range names {
		if ref := rawSnap.Tasks[name].OutputRefs["resolved"]; !ref.GetEmpty() {
			refs = append(refs, ref)
		}
	}
	return refs
}

// collectKernelPackageOutputRefs returns non-empty "pkg" OutputRefs from
// completed graph kernel package tasks (PackageName == "linux" or step "linux").
func collectKernelPackageOutputRefs(plan *os_build.Plan, rawSnap *os_build.RunSnapshot) []*block.BlockRef {
	// Collect verified "pkg" output trees from completed kernel package steps.
	var refs []*block.BlockRef
	for _, name := range collectKernelStepNames(plan, rawSnap) {
		ts := rawSnap.Tasks[name]
		if ts == nil || !ts.Complete || ts.OutputRefs == nil {
			continue
		}
		if ref := ts.OutputRefs["pkg"]; !ref.GetEmpty() {
			refs = append(refs, ref)
		}
	}
	return refs
}

// collectPreCompileResolvedOutputRefs returns non-empty "resolved" OutputRefs
// from completed solve or other non-handoff tasks when no post-build task
// emitted a Linux kernel config.
func collectPreCompileResolvedOutputRefs(plan *os_build.Plan, rawSnap *os_build.RunSnapshot) []*block.BlockRef {
	// Order solve first, then remaining plan.Order steps, then remaining sorted tasks.
	orderedNames := make([]string, 0, len(rawSnap.Tasks))
	seenNames := make(map[string]struct{}, len(rawSnap.Tasks))
	addName := func(name string) {
		// Append each completed non-handoff task name once.
		if name == "" || name == handoffStepName {
			return
		}
		if _, dup := seenNames[name]; dup {
			return
		}
		ts := rawSnap.Tasks[name]
		if ts == nil || !ts.Complete {
			return
		}
		seenNames[name] = struct{}{}
		orderedNames = append(orderedNames, name)
	}
	addName("solve")
	if plan != nil {
		for _, stepName := range plan.Order {
			addName(stepName)
		}
	}

	// Append any remaining completed non-handoff task names in deterministic sorted order.
	remaining := make([]string, 0, len(rawSnap.Tasks))
	for name := range rawSnap.Tasks {
		if _, dup := seenNames[name]; !dup && name != handoffStepName {
			remaining = append(remaining, name)
		}
	}
	slices.Sort(remaining)
	for _, name := range remaining {
		addName(name)
	}

	// Collect non-empty "resolved" output refs from the ordered completed tasks.
	var refs []*block.BlockRef
	for _, name := range orderedNames {
		ts := rawSnap.Tasks[name]
		if ts == nil || ts.OutputRefs == nil {
			continue
		}
		if ref := ts.OutputRefs["resolved"]; !ref.GetEmpty() {
			refs = append(refs, ref)
		}
	}
	return refs
}

// collectKernelStepNames returns completed step names that build the Linux kernel
// package (PackageName == "linux", never linux-headers or linux-firmware).
func collectKernelStepNames(plan *os_build.Plan, rawSnap *os_build.RunSnapshot) []string {
	// Match explicit plan package steps first in plan.Order.
	var out []string
	seen := make(map[string]struct{})
	addIfComplete := func(name string) {
		// Record name once when its task completed in rawSnap.
		if name == "" {
			return
		}
		if _, dup := seen[name]; dup {
			return
		}
		if ts := rawSnap.Tasks[name]; ts == nil || !ts.Complete {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	if plan != nil {
		for _, stepName := range plan.Order {
			step := plan.Steps[stepName]
			if step != nil && step.PackageName == "linux" {
				addIfComplete(stepName)
			}
		}
	}

	// Also match a literal "linux" step name when present without plan metadata.
	addIfComplete("linux")
	return out
}

// inspectResolvedConfigTree walks a verified completed task output UnixFS
// directory at rootRef and invokes onConfig for each explicit Linux kernel
// config file (never Buildroot .config or buildroot.config), reporting whether
// any Linux config was found.
func inspectResolvedConfigTree(
	ctx context.Context,
	childWS world.WorldState,
	rootRef *block.BlockRef,
	onConfig func(data []byte) error,
) (bool, error) {
	// Skip nil or empty roots cleanly.
	if childWS == nil || rootRef.GetEmpty() {
		return false, nil
	}

	// Open the read-only UnixFS directory handle and walk it deterministically.
	found := false
	err := childWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the verified task output UnixFS directory handle inside childWS.
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		treeFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, herr := unixfs.NewFSHandle(treeFS)
		if herr != nil {
			return herr
		}
		defer handle.Release()
		return walkResolvedConfigDir(ctx, handle, "", &found, onConfig)
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// walkResolvedConfigDir recursively scans dirHandle in sorted entry order for
// verified Linux kernel config files.
func walkResolvedConfigDir(
	ctx context.Context,
	dirHandle *unixfs.FSHandle,
	prefix string,
	found *bool,
	onConfig func(data []byte) error,
) error {
	// List and sort directory entries so inspection order is deterministic.
	var dirents []unixfs.FSCursorDirent
	if err := dirHandle.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		dirents = append(dirents, ent)
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(dirents, func(a, b unixfs.FSCursorDirent) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})

	// Recurse into subdirectories and parse matching Linux Kconfig files.
	for _, ent := range dirents {
		name := ent.GetName()
		if name == "." || name == ".." {
			continue
		}
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		if ent.GetIsDirectory() {
			child, err := dirHandle.Lookup(ctx, name)
			if err != nil {
				return err
			}
			walkErr := walkResolvedConfigDir(ctx, child, rel, found, onConfig)
			child.Release()
			if walkErr != nil {
				return walkErr
			}
			continue
		}
		if !ent.GetIsFile() || !isResolvedLinuxConfigPath(rel) {
			continue
		}
		f, oerr := unixfs_iofs.NewFS(ctx, dirHandle).Open(name)
		if oerr != nil {
			return errors.Wrapf(oerr, "open resolved kernel config %s", rel)
		}
		data, rerr := io.ReadAll(io.LimitReader(f, maxBoardInspectReadBytes))
		_ = f.Close()
		if rerr != nil {
			return errors.Wrapf(rerr, "read resolved kernel config %s", rel)
		}
		if err := onConfig(data); err != nil {
			return err
		}
		*found = true
	}
	return nil
}

// recordBoardELFMetadata extracts architecture, ABI, and module vermagic from
// actual ELF bytes and fails closed on conflicting arch, ABI, or vermagic.
func recordBoardELFMetadata(rel string, data []byte, res *inspectedBoardTree) error {
	// Parse the ELF header and optional PT_INTERP / .modinfo sections.
	info, err := os_sources.InspectELFBytes(data)
	if err != nil {
		return errors.Wrapf(err, "inspect board ELF %s", rel)
	}
	if err := recordBoardArch(info.Arch, rel, res); err != nil {
		return err
	}
	if info.IsKernelModule {
		res.HasModulesTree = true
		if info.Vermagic != "" {
			if pathRel := os_sources.DetectKernelReleaseFromPath(rel); pathRel != "" && pathRel != info.Vermagic {
				return errors.Wrapf(
					os_sources.ErrKernelModuleMismatch,
					"board module %s vermagic %q does not match directory release %q",
					rel,
					info.Vermagic,
					pathRel,
				)
			}
			if err := recordBoardModuleRelease(info.Vermagic, res); err != nil {
				return err
			}
		}
		return nil
	}

	// Non-module ELF binaries outside firmware/boot provide userspace ABI evidence.
	if !isBoardNonUserspaceELFPath(rel) {
		res.HasUserspaceELF = true
		if info.ABI != os_sources.ABIStatic {
			if res.DetectedABI != "" && res.DetectedABI != info.ABI {
				return errors.Wrapf(os_sources.ErrABIMismatch, "board ELF %s has ABI %s, conflicting with %s", rel, info.ABI, res.DetectedABI)
			}
			res.DetectedABI = info.ABI
		} else if res.DetectedABI == "" {
			res.DetectedABI = os_sources.ABIStatic
		}
	}
	return nil
}

// recordBoardKernelImageHeader detects x86 bzImage and ARM64 Image boot headers
// from actual file bytes without relying on profile claims.
func recordBoardKernelImageHeader(rel string, header []byte, res *inspectedBoardTree) error {
	// Detect x86 Linux bzImage boot sector magic (0x55 0xaa @ 510 and "HdrS" @ 514).
	if len(header) >= 518 && header[510] == 0x55 && header[511] == 0xaa && bytes.Equal(header[514:518], []byte("HdrS")) {
		res.HasKernelImage = true
		res.HasBootloaderArtifact = true
		res.DetectedBootProtocols[os_sources.BootProtocolBIOSBzImage] = struct{}{}
		if len(header) >= 2 && header[0] == 'M' && header[1] == 'Z' {
			res.DetectedBootProtocols[os_sources.BootProtocolEFI] = struct{}{}
		}
		return recordBoardArch(os_sources.ArchAMD64, rel, res)
	}

	// Detect ARM64 Linux Image header magic ("ARM\x64" @ offset 56).
	if len(header) >= 60 && bytes.Equal(header[56:60], []byte{'A', 'R', 'M', 0x64}) {
		res.HasKernelImage = true
		return recordBoardArch(os_sources.ArchARM64, rel, res)
	}
	return nil
}

// recordBoardKernelConfigBytes parses real Linux Kconfig assignments and header
// release metadata into res. When overwrite is false, keys already discovered
// from built board output trees are preserved.
func recordBoardKernelConfigBytes(data []byte, res *inspectedBoardTree, overwrite bool) error {
	// Parse explicit CONFIG_* assignments via os_sources.ParseKernelConfig.
	parsed := os_sources.ParseKernelConfig(bytes.NewReader(data))
	if overwrite {
		maps.Copy(res.KernelConfig, parsed)
	} else {
		for k, v := range parsed {
			if _, exists := res.KernelConfig[k]; !exists {
				res.KernelConfig[k] = v
			}
		}
	}

	// Extract "# Linux/<arch> <release> Kernel Configuration" when present.
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for i := 0; i < 16 && scanner.Scan(); i++ {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "# Linux/") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[2] != "" {
			if err := recordBoardKernelRelease(fields[2], res); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// recordModulesBuiltinBytes extracts built-in module names from modules.builtin.
func recordModulesBuiltinBytes(data []byte, res *inspectedBoardTree) {
	// Parse each line's .ko basename as a normalized driver name.
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if modName, ok := os_sources.DetectModuleNameFromPath("lib/modules/builtin/" + line); ok {
			res.DetectedDrivers[modName] = struct{}{}
		}
	}
}

// recordBoardPathMetadata records verified path-derived kernel, module, boot,
// firmware, device-tree, service, and package-DB evidence.
func recordBoardPathMetadata(rel string, res *inspectedBoardTree) {
	// Normalize path and extract path-based kernel release and module names.
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	base := path.Base(clean)
	lower := strings.ToLower(clean)

	// Extract module tree release and driver names under lib/modules paths.
	if strings.HasPrefix(clean, "lib/modules/") || strings.HasPrefix(clean, "usr/lib/modules/") {
		if modRel := os_sources.DetectKernelReleaseFromPath(clean); modRel != "" {
			if res.ModuleRelease == "" {
				res.ModuleRelease = modRel
			}
		}
		if modName, ok := os_sources.DetectModuleNameFromPath(clean); ok {
			res.HasModulesTree = true
			res.DetectedDrivers[modName] = struct{}{}
		}
		if base == "modules.builtin" || base == "modules.order" || base == "modules.dep" {
			res.HasModulesTree = true
		}
	} else if krel := os_sources.DetectKernelReleaseFromPath(clean); krel != "" && res.KernelRelease == "" {
		res.KernelRelease = krel
	}

	// Detect kernel image file names.
	if base == "bzImage" || base == "Image" || base == "Image.gz" || base == "zImage" ||
		base == "vmlinux" || strings.HasPrefix(base, "vmlinuz") {
		res.HasKernelImage = true
	}

	// Detect bootloader artifacts and their actual boot protocols.
	if strings.HasSuffix(lower, ".efi") && (strings.HasPrefix(lower, "efi/") || strings.HasPrefix(lower, "boot/efi/")) {
		res.HasBootloaderArtifact = true
		res.DetectedBootProtocols[os_sources.BootProtocolEFI] = struct{}{}
	}
	if strings.HasSuffix(lower, "extlinux/extlinux.conf") || base == "boot.scr" || strings.HasPrefix(strings.ToLower(base), "u-boot") {
		res.HasBootloaderArtifact = true
		res.DetectedBootProtocols[os_sources.BootProtocolUBoot] = struct{}{}
	}
	if base == "bootcode.bin" || base == "start.elf" || base == "start4.elf" {
		res.HasBootloaderArtifact = true
		res.DetectedBootProtocols[os_sources.BootProtocolRPiFirmware] = struct{}{}
	}

	// Detect firmware blobs and device trees.
	if strings.HasPrefix(clean, "lib/firmware/") || strings.HasPrefix(clean, "usr/lib/firmware/") || strings.HasPrefix(clean, "firmware/") {
		res.HasFirmwareFiles = true
		res.DetectedFirmware[clean] = struct{}{}
		if trimmed, ok := strings.CutPrefix(clean, "usr/"); ok {
			res.DetectedFirmware[trimmed] = struct{}{}
		}
		if trimmed, ok := strings.CutPrefix(clean, "firmware/"); ok {
			res.DetectedFirmware["lib/firmware/"+trimmed] = struct{}{}
		}
	}
	if strings.HasSuffix(lower, ".dtb") || strings.HasSuffix(lower, ".dtbo") {
		res.HasDeviceTree = true
	}
	if strings.Contains(lower, "initramfs") || strings.Contains(lower, "initrd") ||
		strings.HasSuffix(lower, ".cpio") || strings.HasSuffix(lower, ".cpio.gz") ||
		strings.HasSuffix(lower, ".cpio.zst") {
		res.HasInitramfsInputs = true
	}

	// Detect init services and native package databases for board-owned base_root.
	if strings.HasSuffix(clean, ".service") && strings.Contains(clean, "systemd/system/") {
		res.Services = append(res.Services, os_sources.ServiceUnit{
			Name:             base,
			InitSystem:       "systemd",
			Path:             clean,
			EnabledByDefault: strings.Contains(clean, ".wants/"),
		})
	} else if strings.HasPrefix(clean, "etc/init.d/") || strings.HasPrefix(clean, "etc/runlevels/") {
		res.Services = append(res.Services, os_sources.ServiceUnit{
			Name:             base,
			InitSystem:       "openrc",
			Path:             clean,
			EnabledByDefault: strings.HasPrefix(clean, "etc/runlevels/"),
		})
	}
	recordBoardPackageDBPath(clean, res)
}

// recordBoardPackageDBPath detects real native package databases inside a
// board-owned base_root tree so immutable-root reconciliation checks real state.
func recordBoardPackageDBPath(clean string, res *inspectedBoardTree) {
	switch {
	case clean == "var/lib/dpkg/status" || strings.HasPrefix(clean, "var/lib/dpkg/"):
		res.PackageDB.Format = "dpkg"
		res.PackageDB.RootRelativePath = "var/lib/dpkg"
		res.PackageDB.EntryCount++
	case strings.HasPrefix(clean, "var/lib/pacman/local/"):
		res.PackageDB.Format = "alpm"
		res.PackageDB.RootRelativePath = "var/lib/pacman/local"
		res.PackageDB.EntryCount++
	case strings.HasPrefix(clean, "var/db/pkg/"):
		res.PackageDB.Format = "portage"
		res.PackageDB.RootRelativePath = "var/db/pkg"
		res.PackageDB.EntryCount++
	case clean == "etc/buildroot-packages" || clean == "usr/share/buildroot/packages-file-list.txt":
		res.PackageDB.Format = "buildroot"
		res.PackageDB.RootRelativePath = clean
		res.PackageDB.EntryCount++
	}
}

// recordBoardArch records a detected architecture and fails closed on conflict.
func recordBoardArch(arch os_sources.Arch, rel string, res *inspectedBoardTree) error {
	// Skip empty detections and reject conflicting architectures across artifacts.
	if arch == "" {
		return nil
	}
	if res.DetectedArch != "" && res.DetectedArch != arch {
		return errors.Wrapf(os_sources.ErrArchMismatch, "board artifact %s has arch %s, conflicting with %s", rel, arch, res.DetectedArch)
	}
	res.DetectedArch = arch
	return nil
}

// recordBoardKernelRelease records the detected kernel release and fails closed
// when multiple kernel artifacts report conflicting release versions.
func recordBoardKernelRelease(release string, res *inspectedBoardTree) error {
	// Reject conflicting kernel release versions across board artifacts.
	clean := strings.TrimSpace(release)
	if clean == "" {
		return nil
	}
	if res.KernelRelease != "" && res.KernelRelease != clean {
		return errors.Wrapf(os_sources.ErrKernelModuleMismatch, "board kernel release %q conflicts with %q", clean, res.KernelRelease)
	}
	res.KernelRelease = clean
	return nil
}

// recordBoardModuleRelease records the detected module release and fails closed
// when multiple module artifacts report conflicting vermagic releases.
func recordBoardModuleRelease(release string, res *inspectedBoardTree) error {
	// Reject conflicting module vermagic release versions across board artifacts.
	clean := strings.TrimSpace(release)
	if clean == "" {
		return nil
	}
	if res.ModuleRelease != "" && res.ModuleRelease != clean {
		return errors.Wrapf(os_sources.ErrKernelModuleMismatch, "board module release %q conflicts with %q", clean, res.ModuleRelease)
	}
	res.ModuleRelease = clean
	return nil
}

// isBoardKernelConfigPath reports whether rel names a Linux Kconfig file inside
// a board output tree.
func isBoardKernelConfigPath(rel string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	return isResolvedLinuxConfigPath(clean) || clean == ".config"
}

// isResolvedLinuxConfigPath reports whether rel names an explicit Linux kernel
// config file inside a resolved/ or cfg/ tree (never Buildroot .config or
// buildroot.config).
func isResolvedLinuxConfigPath(rel string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	base := path.Base(clean)
	return strings.HasPrefix(base, "config-") ||
		clean == "boot/config" ||
		base == "linux.config" ||
		base == "kernel.config"
}

// isBoardReleasePath reports whether rel names a kernel release version file.
func isBoardReleasePath(rel string) bool {
	base := path.Base(strings.TrimPrefix(path.Clean("/"+rel), "/"))
	return base == "kernel.release" || base == "utsrelease"
}

// isBoardModulesBuiltinPath reports whether rel names a Linux modules.builtin index.
func isBoardModulesBuiltinPath(rel string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	return (strings.HasPrefix(clean, "lib/modules/") || strings.HasPrefix(clean, "usr/lib/modules/")) &&
		path.Base(clean) == "modules.builtin"
}

// isBoardNonUserspaceELFPath reports whether an ELF binary belongs to kernel,
// boot, or firmware rather than userspace rootfs executables.
func isBoardNonUserspaceELFPath(rel string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	base := path.Base(clean)
	return base == "vmlinux" ||
		strings.HasPrefix(clean, "boot/") ||
		strings.HasPrefix(clean, "lib/firmware/") ||
		strings.HasPrefix(clean, "usr/lib/firmware/") ||
		strings.HasPrefix(clean, "firmware/")
}

// selectDetectedBootProtocol picks the verified boot protocol observed in insp
// (preferring profile.BootProtocol only when that exact protocol was observed).
func selectDetectedBootProtocol(insp *inspectedBoardTree, want os_sources.BootProtocol) os_sources.BootProtocol {
	// Prefer want only when actually observed, otherwise return the first sorted observed protocol.
	if _, ok := insp.DetectedBootProtocols[want]; ok {
		return want
	}
	if len(insp.DetectedBootProtocols) == 0 {
		return ""
	}
	protos := make([]os_sources.BootProtocol, 0, len(insp.DetectedBootProtocols))
	for p := range insp.DetectedBootProtocols {
		protos = append(protos, p)
	}
	slices.Sort(protos)
	return protos[0]
}

// sortedStringKeys returns the sorted keys of a string set map.
func sortedStringKeys(m map[string]struct{}) []string {
	// Return nil for empty sets and deterministically sorted keys otherwise.
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
