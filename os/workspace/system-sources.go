package os_workspace

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

const (
	// SourceSlotBaseRootName identifies the base_root slot in PreservedProviderDraft.
	SourceSlotBaseRootName = "base_root"
	// SourceSlotKernelName identifies the kernel slot in PreservedProviderDraft.
	SourceSlotKernelName = "kernel"
)

// CanSupplyBoardAdapter reports whether k can own Spacewave OS board adapter
// roles (bootloader, firmware, device trees, initramfs inputs).
func (k SystemSourceProviderKind) CanSupplyBoardAdapter() bool {
	switch k {
	case SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_BUILDROOT:
		return true
	default:
		return false
	}
}

// IsValidProvider reports whether k is a recognized SystemSourceProviderKind enum.
func (k SystemSourceProviderKind) IsValidProvider() bool {
	switch k {
	case SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_BUILDROOT,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_GENTOO,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH:
		return true
	default:
		return false
	}
}

// IsExternalDistribution reports whether k is an independent Linux distribution
// provider (Debian, Gentoo, or Arch) rather than SkiffOS or Buildroot.
func (k SystemSourceProviderKind) IsExternalDistribution() bool {
	switch k {
	case SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_GENTOO,
		SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH:
		return true
	default:
		return false
	}
}

// ValidateSpaceWorldKey checks that key is a clean Space World object key and
// rejects host filesystem paths, URLs, Windows drive prefixes, and traversal.
func ValidateSpaceWorldKey(raw string) error {
	// Reject empty keys, surrounding whitespace, control characters, and backslashes.
	if raw == "" {
		return errors.Wrap(ErrInvalidObjectKey, "object key is empty")
	}
	if strings.TrimSpace(raw) != raw {
		return errors.Wrapf(ErrInvalidObjectKey, "key %q must not have leading or trailing whitespace", raw)
	}
	for i := range len(raw) {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return errors.Wrapf(ErrInvalidObjectKey, "key %q contains control character", raw)
		}
		if raw[i] == '\\' {
			return errors.Wrapf(ErrHostPathDenied, "key %q contains backslash", raw)
		}
	}

	// Reject explicit host path prefixes, file URIs, schemes, and Windows drives.
	lower := strings.ToLower(raw)
	if strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "~") ||
		strings.HasPrefix(raw, ".") ||
		strings.HasPrefix(lower, "file:") ||
		strings.Contains(raw, "://") ||
		(len(raw) >= 2 && ((raw[0] >= 'A' && raw[0] <= 'Z') || (raw[0] >= 'a' && raw[0] <= 'z')) && raw[1] == ':') {
		return errors.Wrapf(ErrHostPathDenied, "key %q", raw)
	}
	if strings.HasSuffix(raw, "/") {
		return errors.Wrapf(ErrInvalidObjectKey, "key %q must not end with slash", raw)
	}

	// Reject dot or parent traversal segments after POSIX path cleaning.
	clean := path.Clean(raw)
	if clean != raw || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return errors.Wrapf(ErrHostPathDenied, "key %q contains path traversal", raw)
	}
	return nil
}

// ValidateRelativeSubpath checks that subpath is a clean relative path without
// leading slashes, parent escapes, or control characters.
func ValidateRelativeSubpath(raw string) error {
	// Allow empty subpaths; reject leading/trailing whitespace and control bytes.
	if raw == "" {
		return nil
	}
	if strings.TrimSpace(raw) != raw {
		return errors.Wrapf(ErrInvalidObjectKey, "subpath %q must not have leading or trailing whitespace", raw)
	}
	for i := range len(raw) {
		if raw[i] < 0x20 || raw[i] == 0x7f || raw[i] == '\\' {
			return errors.Wrapf(ErrHostPathDenied, "subpath %q contains invalid character", raw)
		}
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "~") || strings.Contains(raw, "://") {
		return errors.Wrapf(ErrHostPathDenied, "subpath %q must be relative", raw)
	}
	clean := path.Clean(raw)
	if clean != raw || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return errors.Wrapf(ErrHostPathDenied, "subpath %q escapes root", raw)
	}
	return nil
}

// Validate checks that a PinnedSpaceInput (when non-empty) carries a clean
// Space World object key, a non-empty immutable pin, and valid optional subpath
// and SHA-256 hex digest.
func (p *PinnedSpaceInput) Validate(required bool) error {
	// Allow nil/empty inputs only when not required.
	emptyInput := p == nil || (strings.TrimSpace(p.GetObjectKey()) == "" &&
		strings.TrimSpace(p.GetPin()) == "" &&
		strings.TrimSpace(p.GetSubpath()) == "" &&
		strings.TrimSpace(p.GetExpectedSha256()) == "")
	if emptyInput {
		if required {
			return errors.Wrap(ErrUnpinnedSource, "pinned Space input is required")
		}
		return nil
	}

	// Enforce a valid Space World object key and a non-empty immutable pin.
	if err := ValidateSpaceWorldKey(p.GetObjectKey()); err != nil {
		return err
	}
	if strings.TrimSpace(p.GetPin()) == "" {
		return errors.Wrapf(ErrUnpinnedSource, "object %q requires an immutable pin", p.GetObjectKey())
	}

	// Validate optional relative subpath and SHA-256 hex digest.
	if err := ValidateRelativeSubpath(p.GetSubpath()); err != nil {
		return err
	}
	if digest := strings.TrimSpace(p.GetExpectedSha256()); digest != "" && !isHexDigest64(digest) {
		return errors.Wrapf(ErrInvalidObjectKey, "expected_sha256 %q must be 64 lowercase hex characters", digest)
	}
	return nil
}

// Validate checks that a ProviderSourceSelection names a valid provider,
// carries verified Space World pin syntax, and satisfies provider-specific
// pin requirements.
func (s *ProviderSourceSelection) Validate() error {
	// Treat nil selection as unset (defaults to SkiffOS/Buildroot workspace sources).
	if s == nil {
		return nil
	}
	if !s.GetProvider().IsValidProvider() {
		return errors.Errorf("workspace: invalid system source provider %d", s.GetProvider())
	}

	// External distributions require pinned Space snapshot and keyring inputs.
	requireExternalPins := s.GetProvider().IsExternalDistribution()
	if err := s.GetSnapshotInput().Validate(requireExternalPins); err != nil {
		return errors.Wrapf(err, "provider %s snapshot_input", s.GetProvider().String())
	}
	if err := s.GetKeyringInput().Validate(requireExternalPins); err != nil {
		return errors.Wrapf(err, "provider %s keyring_input", s.GetProvider().String())
	}

	// Validate optional relative index path and package names.
	if err := ValidateRelativeSubpath(s.GetPackagesIndexPath()); err != nil {
		return errors.Wrapf(err, "provider %s packages_index_path", s.GetProvider().String())
	}
	for _, pkg := range s.GetRequestedPackages() {
		if strings.TrimSpace(pkg) == "" {
			return errors.Errorf("workspace: provider %s requested_packages cannot contain empty entry", s.GetProvider().String())
		}
	}
	return nil
}

// Validate checks that SystemSourcesConfig preserves board-capable adapter
// ownership, carries valid target profile constraints, valid independent
// provider selections, and unique sorted preserved drafts.
func (c *SystemSourcesConfig) Validate() error {
	// Allow nil SystemSourcesConfig on legacy SkiffOS or standalone Buildroot workspaces.
	if c == nil {
		return nil
	}

	// Refuse root-only distribution providers claiming board adapter ownership.
	if !c.GetBoardAdapterProvider().IsValidProvider() {
		return errors.Errorf("workspace: invalid board_adapter_provider %d", c.GetBoardAdapterProvider())
	}
	if !c.GetBoardAdapterProvider().CanSupplyBoardAdapter() {
		return errors.Wrapf(ErrBoardAdapterForbidden, "provider %s", c.GetBoardAdapterProvider().String())
	}

	// Validate independent base_root and kernel provider selections.
	if err := c.GetBaseRoot().Validate(); err != nil {
		return errors.Wrap(err, "base_root")
	}
	if err := c.GetKernel().Validate(); err != nil {
		return errors.Wrap(err, "kernel")
	}

	// Validate optional target arch, ABI, boot protocol, and promoted handoff key.
	if err := validateTargetProfileStrings(c.GetTargetArch(), c.GetTargetAbi(), c.GetBootProtocol()); err != nil {
		return err
	}
	if key := strings.TrimSpace(c.GetLastHandoffObjectKey()); key != "" {
		if err := ValidateSpaceWorldKey(key); err != nil {
			return errors.Wrap(err, "last_handoff_object_key")
		}
	}

	// Validate preserved provider drafts and reject duplicate (slot, provider) entries.
	type draftKey struct {
		slot string
		prov SystemSourceProviderKind
	}
	seen := make(map[draftKey]struct{}, len(c.GetPreservedDrafts()))
	for _, d := range c.GetPreservedDrafts() {
		slot := strings.TrimSpace(d.GetSlot())
		if slot != SourceSlotBaseRootName && slot != SourceSlotKernelName {
			return errors.Errorf("workspace: preserved draft has invalid slot %q", d.GetSlot())
		}
		if d.GetSelection().GetProvider() == SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
			return errors.Errorf("workspace: preserved draft for slot %q requires a concrete provider", slot)
		}
		if err := d.GetSelection().Validate(); err != nil {
			return errors.Wrapf(err, "preserved draft %s/%s", slot, d.GetSelection().GetProvider().String())
		}
		dk := draftKey{slot: slot, prov: d.GetSelection().GetProvider()}
		if _, dup := seen[dk]; dup {
			return errors.Errorf("workspace: duplicate preserved draft for %s/%s", slot, dk.prov.String())
		}
		seen[dk] = struct{}{}
	}
	return nil
}

// EffectiveBoardAdapterProvider returns the board-capable provider owning board
// adapter roles on w (defaulting to SKIFFOS, or BUILDROOT for standalone
// Buildroot workspaces).
func (w *SkiffOSWorkspace) EffectiveBoardAdapterProvider() SystemSourceProviderKind {
	if p := w.GetSystemSources().GetBoardAdapterProvider(); p != SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		return p
	}
	if w.GetSourceMode() == SystemSourceMode_SYSTEM_SOURCE_MODE_STANDALONE_BUILDROOT {
		return SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_BUILDROOT
	}
	return SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS
}

// EffectiveBaseRootProvider returns the provider owning base_root on w.
func (w *SkiffOSWorkspace) EffectiveBaseRootProvider() SystemSourceProviderKind {
	if p := w.GetSystemSources().GetBaseRoot().GetProvider(); p != SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		return p
	}
	return w.EffectiveBoardAdapterProvider()
}

// EffectiveKernelProvider returns the provider owning kernel and modules on w.
func (w *SkiffOSWorkspace) EffectiveKernelProvider() SystemSourceProviderKind {
	if p := w.GetSystemSources().GetKernel().GetProvider(); p != SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		return p
	}
	return w.EffectiveBoardAdapterProvider()
}

// UpsertPreservedDraft inserts or replaces the preserved draft for (slot,
// sel.Provider) while keeping PreservedDrafts in deterministic sorted order.
func (c *SystemSourcesConfig) UpsertPreservedDraft(slot string, sel *ProviderSourceSelection, savedAtUnix int64) {
	// Skip invalid or concrete-provider-less drafts.
	cleanSlot := strings.TrimSpace(slot)
	if c == nil || sel == nil || sel.GetProvider() == SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		return
	}
	if cleanSlot != SourceSlotBaseRootName && cleanSlot != SourceSlotKernelName {
		return
	}

	// Replace any existing draft matching (slot, provider) and sort deterministically.
	next := make([]*PreservedProviderDraft, 0, len(c.PreservedDrafts)+1)
	for _, existing := range c.PreservedDrafts {
		if existing == nil || existing.GetSelection().GetProvider() == SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
			continue
		}
		if strings.TrimSpace(existing.GetSlot()) == cleanSlot &&
			existing.GetSelection().GetProvider() == sel.GetProvider() {
			continue
		}
		next = append(next, existing.CloneVT())
	}
	next = append(next, &PreservedProviderDraft{
		Slot:        cleanSlot,
		Selection:   sel.CloneVT(),
		SavedAtUnix: savedAtUnix,
	})
	c.PreservedDrafts = sortedPreservedDrafts(next)
}

// FindPreservedDraft looks up the preserved draft for (slot, prov).
func (c *SystemSourcesConfig) FindPreservedDraft(
	slot string,
	prov SystemSourceProviderKind,
) (*PreservedProviderDraft, bool) {
	cleanSlot := strings.TrimSpace(slot)
	for _, d := range c.GetPreservedDrafts() {
		if strings.TrimSpace(d.GetSlot()) == cleanSlot && d.GetSelection().GetProvider() == prov {
			return d.CloneVT(), true
		}
	}
	return nil, false
}

// sortedPreservedDrafts returns a cloned slice sorted deterministically by
// (slot, provider).
func sortedPreservedDrafts(drafts []*PreservedProviderDraft) []*PreservedProviderDraft {
	out := make([]*PreservedProviderDraft, 0, len(drafts))
	for _, d := range drafts {
		if d == nil || d.GetSelection().GetProvider() == SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
			continue
		}
		cp := d.CloneVT()
		cp.Slot = strings.TrimSpace(cp.Slot)
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b *PreservedProviderDraft) int {
		return cmp.Or(
			cmp.Compare(a.GetSlot(), b.GetSlot()),
			cmp.Compare(a.GetSelection().GetProvider(), b.GetSelection().GetProvider()),
		)
	})
	return out
}

// ActiveConfigDigest returns the canonical serialization of all active
// SystemSourcesConfig build inputs (board adapter, target constraints,
// base_root selection, and kernel selection), excluding inactive drafts.
func (c *SystemSourcesConfig) ActiveConfigDigest() string {
	var b strings.Builder
	writeActiveSystemSourcesDigest(&b, c)
	return b.String()
}

// writeActiveSystemSourcesDigest appends active system_sources build fields to b.
func writeActiveSystemSourcesDigest(b *strings.Builder, cfg *SystemSourcesConfig) {
	// Skip when system_sources is absent to keep legacy workspace digests unchanged.
	if cfg == nil {
		return
	}
	b.WriteString("sys_board_adapter=" + cfg.GetBoardAdapterProvider().String() + "\n")
	b.WriteString("sys_arch=" + strings.TrimSpace(cfg.GetTargetArch()) + "\n")
	b.WriteString("sys_abi=" + strings.TrimSpace(cfg.GetTargetAbi()) + "\n")
	b.WriteString("sys_boot=" + strings.TrimSpace(cfg.GetBootProtocol()) + "\n")
	b.WriteString("sys_s4fs=" + strconv.FormatBool(cfg.GetRequireS4Fs()) + "\n")
	for _, drv := range slices.Sorted(slices.Values(cfg.GetRequiredDrivers())) {
		b.WriteString("sys_drv=" + strings.TrimSpace(drv) + "\n")
	}
	for _, fw := range slices.Sorted(slices.Values(cfg.GetRequiredFirmware())) {
		b.WriteString("sys_fw=" + strings.TrimSpace(fw) + "\n")
	}

	// Include active base_root and kernel provider selections.
	writeSelectionDigest(b, "base_root", cfg.GetBaseRoot())
	writeSelectionDigest(b, "kernel", cfg.GetKernel())
}

// writeSystemSourcesDigest appends canonical system_sources fields to b for
// deterministic SkiffOSWorkspace.CanonicalDigest computation.
func writeSystemSourcesDigest(b *strings.Builder, cfg *SystemSourcesConfig) {
	// Include active build inputs plus sorted preserved drafts.
	if cfg == nil {
		return
	}
	writeActiveSystemSourcesDigest(b, cfg)
	for _, d := range sortedPreservedDrafts(cfg.GetPreservedDrafts()) {
		writeSelectionDigest(b, "draft_"+d.GetSlot()+"_"+d.GetSelection().GetProvider().String(), d.GetSelection())
	}
}

// writeSelectionDigest appends canonical ProviderSourceSelection fields to b.
func writeSelectionDigest(b *strings.Builder, label string, sel *ProviderSourceSelection) {
	// Skip empty selections and serialize provider plus pinned inputs.
	if sel == nil {
		return
	}
	b.WriteString(label + ".provider=" + sel.GetProvider().String() + "\n")
	writePinnedInputDigest(b, label+".snapshot", sel.GetSnapshotInput())
	writePinnedInputDigest(b, label+".keyring", sel.GetKeyringInput())

	// Serialize distribution suite, profile, and index metadata fields.
	b.WriteString(label + ".suite=" + strings.TrimSpace(sel.GetSuite()) + "\n")
	b.WriteString(label + ".component=" + strings.TrimSpace(sel.GetComponent()) + "\n")
	b.WriteString(label + ".rev=" + strings.TrimSpace(sel.GetSnapshotRevision()) + "\n")
	b.WriteString(label + ".profile=" + strings.TrimSpace(sel.GetProfilePath()) + "\n")
	b.WriteString(label + ".chost=" + strings.TrimSpace(sel.GetChost()) + "\n")

	// Serialize index path, sandbox container pin, and kernel config mode metadata.
	b.WriteString(label + ".idx=" + strings.TrimSpace(sel.GetPackagesIndexPath()) + "\n")
	b.WriteString(label + ".container=" + strings.TrimSpace(sel.GetContainerImageDigest()) + "\n")
	b.WriteString(label + ".kmode=" + sel.GetKernelConfigMode().String() + "\n")
	b.WriteString(label + ".kprefix=" + strings.TrimSpace(sel.GetKernelPackagePrefix()) + "\n")

	// Serialize sorted package names and USE flags.
	for _, pkg := range slices.Sorted(slices.Values(sel.GetRequestedPackages())) {
		b.WriteString(label + ".pkg=" + strings.TrimSpace(pkg) + "\n")
	}
	for _, flag := range slices.Sorted(slices.Values(sel.GetUseFlags())) {
		b.WriteString(label + ".use=" + strings.TrimSpace(flag) + "\n")
	}
}

// writePinnedInputDigest appends canonical PinnedSpaceInput fields to b.
func writePinnedInputDigest(b *strings.Builder, label string, in *PinnedSpaceInput) {
	if in == nil {
		return
	}
	b.WriteString(label + "=" + in.GetObjectKey() + "@" + in.GetPin() + "|" + in.GetSubpath() + "|" + in.GetExpectedSha256() + "\n")
}

// formatProviderSummary returns a compact canonical string for three-way
// conflict comparison on a ProviderSourceSelection.
func formatProviderSummary(sel *ProviderSourceSelection) string {
	if sel == nil {
		return ""
	}
	var b strings.Builder
	writeSelectionDigest(&b, "sel", sel)
	return b.String()
}

// validateTargetProfileStrings verifies optional canonical arch, ABI, and boot
// protocol values when non-empty.
func validateTargetProfileStrings(arch, abi, boot string) error {
	// Validate canonical target architecture spellings.
	if a := strings.ToLower(strings.TrimSpace(arch)); a != "" {
		switch a {
		case "amd64", "x86_64", "x86-64", "x64", "arm64", "aarch64", "riscv64", "armhf", "armv7h", "armv7a", "armv7l", "arm":
		default:
			return errors.Errorf("workspace: unsupported target_arch %q", arch)
		}
	}

	// Validate canonical target userspace ABI spellings.
	if u := strings.ToLower(strings.TrimSpace(abi)); u != "" {
		switch u {
		case "glibc", "musl", "static":
		default:
			return errors.Errorf("workspace: unsupported target_abi %q", abi)
		}
	}

	// Validate canonical board boot protocol spellings.
	if bp := strings.ToLower(strings.TrimSpace(boot)); bp != "" {
		switch bp {
		case "bios_bzimage", "efi", "uboot", "rpi_firmware":
		default:
			return errors.Errorf("workspace: unsupported boot_protocol %q", boot)
		}
	}
	return nil
}

// isHexDigest64 reports whether s is a 64-character lowercase hex SHA-256 digest.
func isHexDigest64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
