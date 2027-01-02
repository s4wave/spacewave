// Package os_kconfig_native implements the pinned native Buildroot and Linux
// Kconfig evaluation engine and embedded C Kconfig introspector.
package os_kconfig_native

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// kconfigInspectSource holds the embedded C source for kconfig_inspect.c.
//
//go:embed kconfig_inspect.c
var kconfigInspectSource []byte

// readOnlySnapshot records top-level directory entry metadata used to detect
// accidental writes to read-only source trees.
type readOnlySnapshot struct {
	// Root is the absolute path of the guarded read-only directory.
	Root string
	// Digest is the SHA-256 digest of top-level entries, sizes, and mtimes.
	Digest string
}

// configAssignment holds one parsed Kconfig line from a .config or fragment file.
type configAssignment struct {
	// Name is the canonical prefixed symbol name.
	Name string
	// Value is the parsed Kconfig value ("y", "m", "n", or literal).
	Value string
	// ExplicitDisable reports whether the line used "# NAME is not set".
	ExplicitDisable bool
	// LineNumber is the 1-based line number within the source text.
	LineNumber uint32
}

// layerMergeResult holds the merged fragment text and per-symbol provenance
// produced by combining ordered SkiffOS layers.
type layerMergeResult struct {
	// MergedText is the concatenated fragment content after placeholder substitution.
	MergedText string
	// EffectiveValues maps canonical symbol names to their final merged value.
	EffectiveValues map[string]string
	// Provenance maps canonical symbol names to their ordered assignment history.
	Provenance map[string][]*os_kconfig.AssignmentRecord
}

// resolutionInputs bundles baseline, edited, and round-trip evaluation artifacts
// for DomainResolution assembly.
type resolutionInputs struct {
	// Req is the caller's EvaluateRequest.
	Req *os_kconfig.EvaluateRequest
	// BaselineConfig is the raw resolved baseline .config bytes.
	BaselineConfig []byte
	// EditedConfig is the raw resolved edited .config bytes.
	EditedConfig []byte
	// RoundtripConfig is the raw clean-room round-trip .config bytes.
	RoundtripConfig []byte
	// BaselineSnap is the parsed kconfig_inspect snapshot for the baseline config.
	BaselineSnap *inspectedSnapshot
	// EditedSnap is the parsed kconfig_inspect snapshot for the edited config.
	EditedSnap *inspectedSnapshot
	// Provenance maps canonical symbol names to layer assignment records.
	Provenance map[string][]*os_kconfig.AssignmentRecord
	// ExplicitOverrides maps canonical symbol names to explicit user override values.
	ExplicitOverrides map[string]string
	// MinimalFragment is the minimal override fragment text.
	MinimalFragment string
	// EffectivePin optionally overrides Req.SourcePin (for example, linux vs linux-preview).
	EffectivePin *os_kconfig.SourcePin
	// BuildrootFixupSources maps Linux symbol names forced by late Buildroot fixups to their source rule.
	BuildrootFixupSources map[string]string
	// ExtraDiagnostics holds domain-level diagnostics such as preview-mode parity warnings.
	ExtraDiagnostics []*os_kconfig.Diagnostic
}

// NativeEngine implements os_kconfig.Engine by compiling and running pinned
// Buildroot and Linux Kconfig tools inside an isolated scratch directory.
type NativeEngine struct {
	// ccOverride optionally overrides the C compiler binary name for tests.
	ccOverride string
}

// NewNativeEngine constructs a NativeEngine that executes native Buildroot and
// Linux Kconfig tools strictly inside each request's ScratchDir.
func NewNativeEngine() *NativeEngine {
	return &NativeEngine{}
}

// Catalog returns the full Kconfig menu hierarchy and saved symbol catalog
// for the pinned source tree named in req.
func (e *NativeEngine) Catalog(
	ctx context.Context,
	req *os_kconfig.EvaluateRequest,
) (*os_kconfig.DomainCatalog, error) {
	// Validate request bounds and snapshot read-only source trees before execution.
	snapshots, err := validateAndSnapshotRequest(req)
	if err != nil {
		return nil, err
	}

	// Dispatch catalog loading to the domain-specific native Kconfig runner.
	var catalog *os_kconfig.DomainCatalog
	switch req.Domain {
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
		_, err = evaluateBuildroot(ctx, e.compiler(), req, &catalog)
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX:
		_, err = evaluateLinux(ctx, e.compiler(), req, &catalog)
	default:
		return nil, errors.Wrapf(os_kconfig.ErrInvalidDomain, "unsupported domain %s", req.Domain.String())
	}
	if err != nil {
		return nil, err
	}

	// Verify that no read-only source tree was modified during catalog loading.
	if err := verifyReadOnlySnapshots(snapshots); err != nil {
		return nil, err
	}
	return catalog, nil
}

// Evaluate resolves baseline and edited configurations, provenance, blocking
// prerequisites, minimal override fragments, and clean round-trip verification.
func (e *NativeEngine) Evaluate(
	ctx context.Context,
	req *os_kconfig.EvaluateRequest,
) (*os_kconfig.DomainResolution, error) {
	// Validate request bounds and snapshot read-only source trees before execution.
	snapshots, err := validateAndSnapshotRequest(req)
	if err != nil {
		return nil, err
	}

	// Dispatch evaluation to the domain-specific native Kconfig runner.
	var resolution *os_kconfig.DomainResolution
	switch req.Domain {
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
		resolution, err = evaluateBuildroot(ctx, e.compiler(), req, nil)
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX:
		resolution, err = evaluateLinux(ctx, e.compiler(), req, nil)
	default:
		return nil, errors.Wrapf(os_kconfig.ErrInvalidDomain, "unsupported domain %s", req.Domain.String())
	}
	if err != nil {
		return nil, err
	}

	// Verify that no read-only source tree was modified during evaluation.
	if err := verifyReadOnlySnapshots(snapshots); err != nil {
		return nil, err
	}
	return resolution, nil
}

// compiler returns the C compiler executable name for building kconfig_inspect.
func (e *NativeEngine) compiler() string {
	if e != nil && strings.TrimSpace(e.ccOverride) != "" {
		return strings.TrimSpace(e.ccOverride)
	}
	if cc := strings.TrimSpace(os.Getenv("CC")); cc != "" {
		return cc
	}
	return "cc"
}

// validateAndSnapshotRequest validates ScratchDir isolation against read-only
// inputs and returns snapshots of all existing read-only source roots.
func validateAndSnapshotRequest(req *os_kconfig.EvaluateRequest) ([]readOnlySnapshot, error) {
	// Require a non-nil request with an explicit writable scratch directory.
	if req == nil {
		return nil, errors.New("kconfig: evaluate request cannot be nil")
	}
	if strings.TrimSpace(req.ScratchDir) == "" {
		return nil, errors.New("kconfig: scratch directory is required")
	}
	if err := os_kconfig.ValidateEdits(req.Domain, req.Edits); err != nil {
		return nil, err
	}

	// Ensure ScratchDir does not overlap any read-only source or tarball directory.
	readOnlyDirs := collectReadOnlyDirs(req)
	if err := validateReadOnlyPaths(req.ScratchDir, readOnlyDirs); err != nil {
		return nil, err
	}

	// Create ScratchDir and snapshot all existing read-only directories.
	if err := os.MkdirAll(req.ScratchDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create scratch dir")
	}
	snapshots := make([]readOnlySnapshot, 0, len(readOnlyDirs))
	for _, dir := range readOnlyDirs {
		snap, err := snapshotReadOnlyTree(dir)
		if err != nil {
			return nil, err
		}
		if snap.Root != "" {
			snapshots = append(snapshots, snap)
		}
	}
	return snapshots, nil
}

// collectReadOnlyDirs gathers all non-empty read-only directory paths from req.
func collectReadOnlyDirs(req *os_kconfig.EvaluateRequest) []string {
	// Collect primary source, Linux, tarball, and BR2_EXTERNAL paths.
	dirs := make([]string, 0, 3+len(req.BuildrootExternalDirs))
	for _, candidate := range []string{req.SourceRoot, req.LinuxSourceDir, req.LinuxTarballDir} {
		if strings.TrimSpace(candidate) != "" {
			dirs = append(dirs, candidate)
		}
	}
	for _, ext := range req.BuildrootExternalDirs {
		if strings.TrimSpace(ext) != "" {
			dirs = append(dirs, ext)
		}
	}
	if strings.TrimSpace(req.BuildrootHostDir) != "" {
		dirs = append(dirs, req.BuildrootHostDir)
	}
	return dirs
}

// validateReadOnlyPaths rejects any ScratchDir that resides inside or contains
// a read-only source directory.
func validateReadOnlyPaths(scratchDir string, readOnlyDirs []string) error {
	// Resolve ScratchDir to an absolute cleaned path.
	absScratch, err := filepath.Abs(scratchDir)
	if err != nil {
		return errors.Wrap(err, "resolve scratch dir")
	}
	absScratch = filepath.Clean(absScratch)

	// Reject any path overlap between ScratchDir and each read-only root.
	for _, ro := range readOnlyDirs {
		absRO, err := filepath.Abs(ro)
		if err != nil {
			return errors.Wrap(err, "resolve read-only dir")
		}
		absRO = filepath.Clean(absRO)
		if pathWithinOrEqual(absScratch, absRO) || pathWithinOrEqual(absRO, absScratch) {
			return errors.Wrapf(
				os_kconfig.ErrReadOnlySourceModified,
				"scratch dir %s overlaps read-only dir %s",
				absScratch,
				absRO,
			)
		}
	}
	return nil
}

// pathWithinOrEqual reports whether target equals base or lies beneath base.
func pathWithinOrEqual(target string, base string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	return clean == "." || (clean != ".." && !strings.HasPrefix(clean, "../"))
}

// snapshotReadOnlyTree digests the top-level directory listing and metadata of dir.
func snapshotReadOnlyTree(dir string) (readOnlySnapshot, error) {
	// Skip non-existent paths so callers can report ErrMissingSource cleanly.
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return readOnlySnapshot{}, errors.Wrap(err, "resolve read-only dir")
	}
	info, err := os.Stat(absDir)
	if os.IsNotExist(err) {
		return readOnlySnapshot{}, nil
	}
	if err != nil {
		return readOnlySnapshot{}, errors.Wrap(err, "stat read-only dir")
	}
	if !info.IsDir() {
		return readOnlySnapshot{}, nil
	}

	// Hash the sorted top-level directory entries and their file metadata.
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return readOnlySnapshot{}, errors.Wrap(err, "read read-only dir")
	}
	var sb strings.Builder
	for _, entry := range entries {
		if entry.Name() == ".git" {
			continue
		}
		entryInfo, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		sb.WriteString(entry.Name())
		sb.WriteByte('|')
		sb.WriteString(strconv.FormatInt(entryInfo.Size(), 10))
		sb.WriteByte('|')
		sb.WriteString(strconv.FormatInt(entryInfo.ModTime().UnixNano(), 10))
		sb.WriteByte('\n')
	}
	return readOnlySnapshot{
		Root:   absDir,
		Digest: os_kconfig.DigestString(sb.String()),
	}, nil
}

// verifyReadOnlySnapshots re-snapshots each guarded read-only tree and returns
// ErrReadOnlySourceModified if any digest changed.
func verifyReadOnlySnapshots(snapshots []readOnlySnapshot) error {
	// Compare each post-run snapshot digest against its pre-run baseline.
	for _, before := range snapshots {
		after, err := snapshotReadOnlyTree(before.Root)
		if err != nil {
			return err
		}
		if after.Digest != before.Digest {
			return errors.Wrapf(
				os_kconfig.ErrReadOnlySourceModified,
				"read-only directory changed during evaluation: %s",
				before.Root,
			)
		}
	}
	return nil
}

// skiffSubstitutions carries the resolved SkiffOS build_configs.sh template
// values used to substitute REPLACEME_* tokens without emitting literal
// placeholder paths.
type skiffSubstitutions struct {
	// WorkspaceName is the SKIFF_WORKSPACE namespace.
	WorkspaceName string
	// FinalConfigDir is the stable scratch final-config directory for this solve.
	FinalConfigDir string
	// BrPatches is the space-joined buildroot_patches directory list.
	BrPatches string
	// KernelPatches is the space-joined kernel_patches directory list.
	KernelPatches string
	// UbootPatches is the space-joined uboot_patches directory list.
	UbootPatches string
	// RootfsOverlay is the space-joined root_overlay directory list.
	RootfsOverlay string
	// SkiffVersion is the SkiffOS git describe version (or short commit).
	SkiffVersion string
	// SkiffVersionCommit is the short SkiffOS git commit hash.
	SkiffVersionCommit string
}

// buildSkiffSubstitutions builds SkiffOS REPLACEME_* template values from req
// and finalConfigDir, reading git version metadata read-only when omitted.
func buildSkiffSubstitutions(req *os_kconfig.EvaluateRequest, finalConfigDir string) skiffSubstitutions {
	// Resolve SkiffOS version strings from req or read-only git metadata.
	skiffVer := strings.TrimSpace(req.SkiffVersion)
	skiffCommit := strings.TrimSpace(req.SkiffVersionCommit)
	if skiffVer == "" || skiffCommit == "" {
		gitVer, gitCommit := readSkiffGitVersion(req.SourceRoot)
		if skiffVer == "" {
			skiffVer = gitVer
		}
		if skiffCommit == "" {
			skiffCommit = gitCommit
		}
	}
	return skiffSubstitutions{
		WorkspaceName:      cmp.Or(strings.TrimSpace(req.WorkspaceName), "default"),
		FinalConfigDir:     finalConfigDir,
		BrPatches:          strings.Join(req.BuildrootPatchesDirs, " "),
		KernelPatches:      strings.Join(req.KernelPatchesDirs, " "),
		UbootPatches:       strings.Join(req.UbootPatchesDirs, " "),
		RootfsOverlay:      strings.Join(req.RootOverlayDirs, " "),
		SkiffVersion:       skiffVer,
		SkiffVersionCommit: skiffCommit,
	}
}

// readSkiffGitVersion mirrors SkiffOS scripts/skiff_version.sh strictly read-only.
func readSkiffGitVersion(sourceRoot string) (string, string) {
	// Require an existing source root directory before invoking read-only git queries.
	root := strings.TrimSpace(sourceRoot)
	if root == "" {
		return "unknown", "unknown"
	}

	// Read the short HEAD commit hash read-only.
	headOut, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--short", "HEAD").Output()
	if err != nil {
		return "unknown", "unknown"
	}
	commit := strings.TrimSpace(string(headOut))
	if commit == "" {
		return "unknown", "unknown"
	}

	// Describe the current tag when available, falling back to the short commit hash.
	descOut, descErr := exec.Command("git", "-C", root, "describe", "--tags", "HEAD").Output()
	if descErr == nil {
		if ver := strings.TrimSpace(string(descOut)); ver != "" {
			return ver, commit
		}
	}
	return commit, commit
}

// substitutePlaceholders replaces SKIFF_CONFIG_ROOT and SkiffOS REPLACEME_*
// tokens in fragment content without modifying any source files on disk.
func substitutePlaceholders(
	content string,
	configRoot string,
	workspaceName string,
) string {
	return substitutePlaceholdersWithMeta(content, configRoot, skiffSubstitutions{
		WorkspaceName:      cmp.Or(strings.TrimSpace(workspaceName), "default"),
		SkiffVersion:       "unknown",
		SkiffVersionCommit: "unknown",
	})
}

// substitutePlaceholdersWithMeta substitutes SKIFF_CONFIG_ROOT and all SkiffOS
// scripts/build_configs.sh REPLACEME_* tokens using real resolved paths and versions.
func substitutePlaceholdersWithMeta(
	content string,
	configRoot string,
	meta skiffSubstitutions,
) string {
	// Normalize placeholder replacement values with deterministic fallbacks.
	rootVal := strings.TrimSpace(configRoot)
	wsVal := cmp.Or(strings.TrimSpace(meta.WorkspaceName), "default")
	finalDir := strings.TrimSpace(meta.FinalConfigDir)
	busyboxFrag := ""
	kernelFrag := ""
	ubootFrag := ""
	if finalDir != "" {
		busyboxFrag = filepath.Join(finalDir, "busybox", "config")
		kernelFrag = filepath.Join(finalDir, "kernel", "config")
		ubootFrag = filepath.Join(finalDir, "uboot", "config")
	}

	// Substitute SkiffOS root and build_configs.sh REPLACEME_* tokens in exact priority order
	// (longer prefixes like REPLACEME_SKIFF_VERSION_COMMIT precede REPLACEME_SKIFF_VERSION).
	replacer := strings.NewReplacer(
		"$SKIFF_CONFIG_ROOT", rootVal,
		"${SKIFF_CONFIG_ROOT}", rootVal,
		"SKIFF_CONFIG_ROOT", rootVal,
		"REPLACEME_BR_PATCHES", meta.BrPatches,
		"REPLACEME_BUSYBOX_FRAGMENTS", busyboxFrag,
		"REPLACEME_KERNEL_FRAGMENTS", kernelFrag,
		"REPLACEME_KERNEL_PATCHES", meta.KernelPatches,
		"REPLACEME_UBOOT_FRAGMENTS", ubootFrag,
		"REPLACEME_UBOOT_PATCHES", meta.UbootPatches,
		"REPLACEME_ROOTFS_OVERLAY", meta.RootfsOverlay,
		"REPLACEME_FINAL_CONFIG_DIR", finalDir,
		"REPLACEME_SKIFF_VERSION_COMMIT", cmp.Or(meta.SkiffVersionCommit, "unknown"),
		"REPLACEME_SKIFF_VERSION", cmp.Or(meta.SkiffVersion, "unknown"),
		"REPLACEME_WORKSPACE", wsVal,
		"REPLACEME_HOSTNAME", wsVal,
		"REPLACEME_CONFIG_ROOT", rootVal,
	)
	out := replacer.Replace(content)
	if !strings.Contains(out, "REPLACEME_") {
		return out
	}

	// Replace any remaining custom REPLACEME_<KEY> tokens with safe literal placeholders.
	var sb strings.Builder
	sb.Grow(len(out))
	for i := 0; i < len(out); {
		if strings.HasPrefix(out[i:], "REPLACEME_") {
			end := i + len("REPLACEME_")
			for end < len(out) && isIdentChar(out[end]) {
				end++
			}
			sb.WriteString("placeholder")
			i = end
			continue
		}
		sb.WriteByte(out[i])
		i++
	}
	return sb.String()
}

// isIdentChar reports whether b is an ASCII identifier character.
func isIdentChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
}

// parseDotConfig parses Kconfig .config or fragment text into a map of
// canonical symbol names to their final values.
func parseDotConfig(domain os_kconfig.KconfigDomain, text string) map[string]string {
	// Parse all assignment lines and retain the last value for each symbol.
	assignments := parseFragmentLines(domain, text)
	values := make(map[string]string, len(assignments))
	for _, rec := range assignments {
		values[rec.Name] = rec.Value
	}
	return values
}

// parseFragmentLines parses Kconfig assignments and "# NAME is not set" lines.
func parseFragmentLines(domain os_kconfig.KconfigDomain, text string) []configAssignment {
	// Scan lines sequentially while preserving 1-based line numbers.
	lines := strings.Split(text, "\n")
	out := make([]configAssignment, 0, len(lines))
	prefix := os_kconfig.DomainPrefix(domain)
	for idx, raw := range lines {
		rec, ok := parseSingleFragmentLine(domain, prefix, raw, uint32(idx+1))
		if ok {
			out = append(out, rec)
		}
	}
	return out
}

// parseSingleFragmentLine parses one trimmed Kconfig line into a configAssignment.
func parseSingleFragmentLine(
	domain os_kconfig.KconfigDomain,
	prefix string,
	raw string,
	lineNum uint32,
) (configAssignment, bool) {
	// Skip blank lines and handle explicit "# NAME is not set" disables.
	line := strings.TrimSpace(raw)
	if line == "" {
		return configAssignment{}, false
	}
	if strings.HasPrefix(line, "# ") && strings.HasSuffix(line, " is not set") {
		name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "# "), " is not set"))
		if name != "" && (prefix == "" || strings.HasPrefix(name, prefix)) {
			return configAssignment{
				Name:            os_kconfig.CanonicalSymbolName(domain, name),
				Value:           "n",
				ExplicitDisable: true,
				LineNumber:      lineNum,
			}, true
		}
		return configAssignment{}, false
	}

	// Skip ordinary comments and malformed lines without an assignment operator.
	if strings.HasPrefix(line, "#") {
		return configAssignment{}, false
	}
	eq := strings.IndexByte(line, '=')
	if eq <= 0 {
		return configAssignment{}, false
	}

	// Extract and unquote the assigned value.
	name := strings.TrimSpace(line[:eq])
	val := strings.TrimSpace(line[eq+1:])
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		if unquoted, err := strconv.Unquote(val); err == nil {
			val = unquoted
		} else {
			val = val[1 : len(val)-1]
		}
	}
	return configAssignment{
		Name:       os_kconfig.CanonicalSymbolName(domain, name),
		Value:      val,
		LineNumber: lineNum,
	}, true
}

// mergeLayerFragmentsWithMeta merges ordered SkiffOS fragment layers using
// resolved SkiffOS build_configs.sh substitution values and records provenance.
func mergeLayerFragmentsWithMeta(
	domain os_kconfig.KconfigDomain,
	layers []*os_kconfig.FragmentLayer,
	sourceRoot string,
	meta skiffSubstitutions,
) *layerMergeResult {
	// Initialize merged text builder and provenance tracking structures.
	var sb strings.Builder
	effective := make(map[string]string)
	provenance := make(map[string][]*os_kconfig.AssignmentRecord)

	// Walk each layer and fragment file in deterministic SkiffOS merge order.
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		configRoot := cmp.Or(strings.TrimSpace(layer.Dir), strings.TrimSpace(sourceRoot))
		for _, file := range layer.Files {
			substituted := substitutePlaceholdersWithMeta(file.Content, configRoot, meta)
			appendLayerText(&sb, substituted)
			recordLayerAssignments(domain, layer, file.RelPath, substituted, effective, provenance)
		}
	}

	return &layerMergeResult{
		MergedText:      sb.String(),
		EffectiveValues: effective,
		Provenance:      provenance,
	}
}

// appendLayerText appends text to sb ensuring newline termination between fragments.
func appendLayerText(sb *strings.Builder, text string) {
	if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteString(text)
	if !strings.HasSuffix(text, "\n") {
		sb.WriteByte('\n')
	}
}

// recordLayerAssignments updates effective values and shadowing provenance for one file.
func recordLayerAssignments(
	domain os_kconfig.KconfigDomain,
	layer *os_kconfig.FragmentLayer,
	relPath string,
	substituted string,
	effective map[string]string,
	provenance map[string][]*os_kconfig.AssignmentRecord,
) {
	// Record each parsed line and mark earlier assignments from prior layers as shadowed.
	for _, rec := range parseFragmentLines(domain, substituted) {
		prev := provenance[rec.Name]
		for _, prior := range prev {
			if !prior.Shadowed {
				prior.Shadowed = true
				prior.ShadowedByLayer = layer.Name
			}
		}
		provenance[rec.Name] = append(prev, &os_kconfig.AssignmentRecord{
			LayerName:       layer.Name,
			FilePath:        relPath,
			LineNumber:      rec.LineNumber,
			Origin:          layer.Origin,
			Value:           rec.Value,
			ExplicitDisable: rec.ExplicitDisable,
		})
		effective[rec.Name] = rec.Value
	}
}

// applyEditsToOverrides parses ExistingOverrideFragment and folds req.Edits
// into a canonical map of explicit user overrides.
func applyEditsToOverrides(
	domain os_kconfig.KconfigDomain,
	existingFragment string,
	edits []*os_kconfig.KconfigEdit,
) map[string]string {
	return applyEditsToOverridesWithChoices(domain, existingFragment, edits, nil)
}

// applyEditsToOverridesWithChoices folds ExistingOverrideFragment and req.Edits
// into explicit overrides, dropping stale saved choice-group sibling pins when
// an explicit new edit selects or resets a member of that choice group.
func applyEditsToOverridesWithChoices(
	domain os_kconfig.KconfigDomain,
	existingFragment string,
	edits []*os_kconfig.KconfigEdit,
	baseSnap *inspectedSnapshot,
) map[string]string {
	// Seed explicit overrides from any previously saved workspace override fragment.
	overrides := parseDotConfig(domain, existingFragment)

	// A generated Buildroot .config records environment outputs alongside
	// the user's settings. Recompute those paths from the current sandbox
	// before applying fresh edits, which must still be checked for conflicts.
	if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT &&
		strings.HasPrefix(existingFragment, "#\n# Automatically generated file; DO NOT EDIT.\n# Buildroot ") {
		delete(overrides, "BR2_DEFCONFIG")
		for name := range strings.FieldsSeq(overrides["BR2_EXTERNAL_NAMES"]) {
			delete(overrides, "BR2_EXTERNAL_"+name+"_PATH")
			delete(overrides, "BR2_EXTERNAL_"+name+"_VERSION")
		}
		delete(overrides, "BR2_EXTERNAL_NAMES")
	}

	// Fold each edit for this domain and record symbols explicitly touched in edits.
	newEdits := make(map[string]string)
	resetSelectedChoice := make(map[string]struct{})
	for _, edit := range edits {
		if edit == nil {
			continue
		}
		if edit.GetDomain() != os_kconfig.KconfigDomain_KCONFIG_DOMAIN_UNKNOWN && edit.GetDomain() != domain {
			continue
		}
		name := os_kconfig.CanonicalSymbolName(domain, edit.GetSymbolName())
		if name == "" {
			continue
		}
		if edit.GetReset_() {
			if overrides[name] == "y" {
				resetSelectedChoice[name] = struct{}{}
			}
			delete(overrides, name)
			delete(newEdits, name)
			continue
		}
		delete(resetSelectedChoice, name)
		overrides[name] = edit.GetValue()
		newEdits[name] = edit.GetValue()
	}

	// Drop stale saved choice-group siblings superseded by explicit new choice edits.
	reconcileChoiceOverrides(overrides, newEdits, resetSelectedChoice, baseSnap)
	return overrides
}

// indexChoiceGroups maps each non-empty ChoiceGroupId in snap to its sorted
// canonical member symbol names.
func indexChoiceGroups(snap *inspectedSnapshot) map[string][]string {
	// Collect and sort all choice members per choice group ID.
	if snap == nil {
		return nil
	}
	groups := make(map[string][]string)
	for name, sym := range snap.ByName {
		groupID := sym.Entry.GetChoiceGroupId()
		if groupID == "" {
			continue
		}
		groups[groupID] = append(groups[groupID], name)
	}
	for groupID := range groups {
		slices.Sort(groups[groupID])
	}
	return groups
}

// symbolChoiceGroup returns the ChoiceGroupId for name in snap, or empty string.
func symbolChoiceGroup(snap *inspectedSnapshot, name string) string {
	if snap == nil {
		return ""
	}
	sym := snap.ByName[name]
	if sym == nil {
		return ""
	}
	return sym.Entry.GetChoiceGroupId()
}

// reconcileChoiceOverrides clears stale saved sibling pins in a choice group
// whenever newEdits explicitly selects a member ("y") or resets a previously
// selected member without setting another sibling.
func reconcileChoiceOverrides(
	overrides map[string]string,
	newEdits map[string]string,
	resetSelectedChoice map[string]struct{},
	baseSnap *inspectedSnapshot,
) {
	// Return early when no choice metadata or explicit edits need reconciliation.
	if baseSnap == nil || (len(newEdits) == 0 && len(resetSelectedChoice) == 0) {
		return
	}
	groups := indexChoiceGroups(baseSnap)
	if len(groups) == 0 {
		return
	}

	// Clear saved sibling pins for any choice group with an explicit new "y" selection.
	selectedGroups := make(map[string]struct{})
	for name, val := range newEdits {
		if val != "y" {
			continue
		}
		groupID := symbolChoiceGroup(baseSnap, name)
		if groupID == "" {
			continue
		}
		selectedGroups[groupID] = struct{}{}
	}
	for groupID := range selectedGroups {
		for _, member := range groups[groupID] {
			if _, edited := newEdits[member]; edited {
				continue
			}
			delete(overrides, member)
		}
	}

	// Clear saved sibling "n" pins when a previously-selected choice member is reset.
	for name := range resetSelectedChoice {
		groupID := symbolChoiceGroup(baseSnap, name)
		if groupID == "" {
			continue
		}
		if _, hasNew := selectedGroups[groupID]; hasNew {
			continue
		}
		for _, member := range groups[groupID] {
			if _, edited := newEdits[member]; edited {
				continue
			}
			if overrides[member] == "n" {
				delete(overrides, member)
			}
		}
	}
}

// buildMinimalFragment constructs the minimal deterministic override fragment
// containing only explicit user overrides whose effective value differs from
// baseline, preserving explicit disables and omitting transitive selects.
func buildMinimalFragment(
	explicitOverrides map[string]string,
	baselineValues map[string]string,
	editedValues map[string]string,
	editedSnap *inspectedSnapshot,
) string {
	// Collect explicit overrides whose resolved effective value differs from baseline,
	// plus any displaced baseline choice sibling needed for deterministic round-trip.
	emitValues := make(map[string]string, len(explicitOverrides))
	groups := indexChoiceGroups(editedSnap)
	for name := range explicitOverrides {
		effVal := effectiveConfigValue(editedValues, editedSnap, name)
		baseVal := effectiveConfigValue(baselineValues, nil, name)
		if effVal == baseVal {
			continue
		}
		emitValues[name] = effVal
		if effVal != "y" {
			continue
		}
		groupID := symbolChoiceGroup(editedSnap, name)
		if groupID == "" {
			continue
		}
		for _, sib := range groups[groupID] {
			if sib == name {
				continue
			}
			if effectiveConfigValue(baselineValues, nil, sib) == "y" &&
				effectiveConfigValue(editedValues, editedSnap, sib) == "n" {
				if _, exists := emitValues[sib]; !exists {
					emitValues[sib] = "n"
				}
			}
		}
	}

	// Format all emitted lines in deterministic sorted symbol order.
	names := slices.Sorted(maps.Keys(emitValues))
	var sb strings.Builder
	for _, name := range names {
		symType := os_kconfig.SymbolType_SYMBOL_TYPE_UNKNOWN
		if editedSnap != nil {
			if sym, ok := editedSnap.ByName[name]; ok {
				symType = sym.Entry.GetType()
			}
		}
		sb.WriteString(formatConfigLine(name, emitValues[name], symType))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// formatOverrideFragment formats all explicit overrides for native Kconfig input,
// adding explicit disables for displaced baseline choice siblings so native
// Kconfig switches choices deterministically regardless of declaration order.
func formatOverrideFragment(
	explicitOverrides map[string]string,
	baselineSnap *inspectedSnapshot,
) string {
	// Clone overrides and explicitly disable displaced baseline siblings for
	// non-conflicting choice selections.
	render := maps.Clone(explicitOverrides)
	if groups := indexChoiceGroups(baselineSnap); len(groups) > 0 {
		selectedByGroup := make(map[string][]string)
		for name, val := range explicitOverrides {
			if val != "y" {
				continue
			}
			if groupID := symbolChoiceGroup(baselineSnap, name); groupID != "" {
				selectedByGroup[groupID] = append(selectedByGroup[groupID], name)
			}
		}
		for groupID, selected := range selectedByGroup {
			if len(selected) != 1 {
				continue
			}
			chosen := selected[0]
			for _, sib := range groups[groupID] {
				if sib == chosen {
					continue
				}
				if _, pinned := render[sib]; pinned {
					continue
				}
				if sym := baselineSnap.ByName[sib]; sym != nil && sym.Entry.GetEffectiveValue() == "y" {
					render[sib] = "n"
				}
			}
		}
	}

	// Emit every override line sorted by canonical symbol name.
	names := slices.Sorted(maps.Keys(render))
	var sb strings.Builder
	for _, name := range names {
		symType := os_kconfig.SymbolType_SYMBOL_TYPE_UNKNOWN
		if baselineSnap != nil {
			if sym, ok := baselineSnap.ByName[name]; ok {
				symType = sym.Entry.GetType()
			}
		}
		sb.WriteString(formatConfigLine(name, render[name], symType))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// formatConfigLine formats one canonical Kconfig assignment or explicit disable line.
func formatConfigLine(name string, value string, symType os_kconfig.SymbolType) string {
	// Emit Kconfig's explicit disable comment form for boolean/tristate "n" values.
	if value == "n" || (value == "" && (symType == os_kconfig.SymbolType_SYMBOL_TYPE_BOOL || symType == os_kconfig.SymbolType_SYMBOL_TYPE_TRISTATE)) {
		return "# " + name + " is not set"
	}

	// Quote string values and emit bare values for tristates, ints, and hexes.
	if symType == os_kconfig.SymbolType_SYMBOL_TYPE_STRING {
		return name + "=" + strconv.Quote(value)
	}
	if symType == os_kconfig.SymbolType_SYMBOL_TYPE_UNKNOWN && value != "y" && value != "m" && !isNumericConfigValue(value) {
		return name + "=" + strconv.Quote(value)
	}
	return name + "=" + value
}

// isNumericConfigValue reports whether value is a decimal or hexadecimal Kconfig literal.
func isNumericConfigValue(value string) bool {
	if value == "" {
		return false
	}
	_, err := strconv.ParseInt(value, 0, 64)
	return err == nil
}

// effectiveConfigValue returns a symbol's effective value from parsed .config
// values or inspected metadata, normalizing absent boolean/tristate symbols to "n".
func effectiveConfigValue(
	dotConfig map[string]string,
	snap *inspectedSnapshot,
	name string,
) string {
	if val, ok := dotConfig[name]; ok {
		return val
	}
	if snap != nil {
		if sym, ok := snap.ByName[name]; ok && sym.Entry.GetEffectiveValue() != "" {
			return sym.Entry.GetEffectiveValue()
		}
	}
	return "n"
}

// buildResolution constructs a DomainResolution from baseline, edited, and
// clean-room round-trip native Kconfig outputs.
func buildResolution(in *resolutionInputs) *os_kconfig.DomainResolution {
	// Compute authoritative SHA-256 digests and round-trip verification status.
	baseDigest := os_kconfig.DigestBytes(in.BaselineConfig)
	effDigest := os_kconfig.DigestBytes(in.EditedConfig)
	rtDigest := os_kconfig.DigestBytes(in.RoundtripConfig)
	rtVerified := effDigest != "" && effDigest == rtDigest

	// Record a blocking error if clean-room round-trip regeneration diverged.
	diags := make([]*os_kconfig.Diagnostic, 0)
	if !rtVerified {
		diags = append(diags, &os_kconfig.Diagnostic{
			Severity: os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
			Code:     os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_ROUNDTRIP_DIGEST_MISMATCH,
			Domain:   in.Req.Domain,
			Message:  "clean-room round-trip .config digest diverged from effective .config",
		})
	}

	// Collect changed symbols, symbol deltas, and per-symbol solver diagnostics.
	changed, deltas, symDiags := computeSymbolChangesAndDiagnostics(in)
	diags = append(diags, symDiags...)
	diags = append(diags, in.ExtraDiagnostics...)
	sortDiagnostics(diags)

	// Determine whether any error diagnostic blocks saving.
	hasConflicts := false
	for _, d := range diags {
		if d.GetSeverity() == os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR {
			hasConflicts = true
			break
		}
	}

	// Assemble the final DomainResolution using the effective SourcePin.
	pin := in.Req.SourcePin
	if in.EffectivePin != nil {
		pin = in.EffectivePin
	}
	return &os_kconfig.DomainResolution{
		Domain:                in.Req.Domain,
		SourcePin:             cloneSourcePin(pin),
		DraftRevision:         in.Req.DraftRevision,
		BaselineConfigDigest:  baseDigest,
		EffectiveConfigDigest: effDigest,
		RoundtripConfigDigest: rtDigest,
		RoundtripVerified:     rtVerified,
		MinimalFragment:       in.MinimalFragment,
		MinimalFragmentDigest: os_kconfig.DigestString(in.MinimalFragment),
		FragmentTargetPath:    in.Req.FragmentTargetPath,
		ChangedSymbols:        changed,
		SymbolDeltas:          deltas,
		Diagnostics:           diags,
		HasConflicts:          hasConflicts,
		ResolvedAt:            timestamppb.New(time.Now().UTC()),
	}
}

// computeSymbolChangesAndDiagnostics diffs baseline and edited snapshots and
// emits deterministic diagnostics for unknown, blocked, dropped, and transitive symbols.
func computeSymbolChangesAndDiagnostics(
	in *resolutionInputs,
) ([]*os_kconfig.SymbolEntry, []*os_kconfig.SymbolEntry, []*os_kconfig.Diagnostic) {
	// Gather every known symbol name across baseline, edited, and explicit overrides.
	allNames := collectAllSymbolNames(in)

	// Evaluate each symbol in sorted order for changes, deltas, and diagnostics.
	changed := make([]*os_kconfig.SymbolEntry, 0)
	deltas := make([]*os_kconfig.SymbolEntry, 0)
	diags := detectChoiceConflicts(in)
	for _, name := range slices.Sorted(maps.Keys(allNames)) {
		baseSym, editSym := lookupSnapshotPair(in.BaselineSnap, in.EditedSnap, name)
		reqVal, hasOverride := in.ExplicitOverrides[name]
		if editSym == nil {
			if hasOverride {
				diags = append(diags, &os_kconfig.Diagnostic{
					Severity:   os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
					Code:       os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_SYMBOL,
					Domain:     in.Req.Domain,
					SymbolName: name,
					Message:    "symbol is absent from the pinned Kconfig catalog: " + name,
				})
			}
			continue
		}

		// Reconcile effective provenance, transitive status, and override mismatches.
		entry := editSym.Entry
		symDiag := reconcileSymbolEntry(in, baseSym, editSym, reqVal, hasOverride)
		if symDiag != nil {
			diags = append(diags, symDiag)
		}
		if classifySymbolVisibility(entry, hasOverride) != symbolChangeNone {
			changed = append(changed, entry)
		}
		if symbolDeltaChanged(baseSym, editSym) {
			deltas = append(deltas, entry)
		}
	}
	return changed, deltas, diags
}

// detectChoiceConflicts emits a blocking DIAGNOSTIC_CODE_CHOICE_CONFLICT when
// explicit overrides request "y" for more than one member of the same choice group.
func detectChoiceConflicts(in *resolutionInputs) []*os_kconfig.Diagnostic {
	// Group explicitly enabled choice members by their ChoiceGroupId.
	selectedByGroup := make(map[string][]string)
	for name, val := range in.ExplicitOverrides {
		if val != "y" {
			continue
		}
		groupID := symbolChoiceGroup(in.EditedSnap, name)
		if groupID == "" {
			groupID = symbolChoiceGroup(in.BaselineSnap, name)
		}
		if groupID == "" {
			continue
		}
		selectedByGroup[groupID] = append(selectedByGroup[groupID], name)
	}

	// Emit one blocking choice-conflict error per conflicting choice group.
	var diags []*os_kconfig.Diagnostic
	for _, groupID := range slices.Sorted(maps.Keys(selectedByGroup)) {
		selected := selectedByGroup[groupID]
		if len(selected) <= 1 {
			continue
		}
		slices.Sort(selected)
		diags = append(diags, &os_kconfig.Diagnostic{
			Severity:   os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
			Code:       os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_CHOICE_CONFLICT,
			Domain:     in.Req.Domain,
			SymbolName: selected[0],
			Message: "choice group " + groupID + " cannot enable multiple symbols: " +
				strings.Join(selected, ", "),
		})
	}
	return diags
}

// collectAllSymbolNames returns the union of symbol names across snapshots and overrides.
func collectAllSymbolNames(in *resolutionInputs) map[string]struct{} {
	// Collect baseline, edited, and override symbol keys into one set.
	allNames := make(map[string]struct{})
	if in.BaselineSnap != nil {
		for name := range in.BaselineSnap.ByName {
			allNames[name] = struct{}{}
		}
	}
	if in.EditedSnap != nil {
		for name := range in.EditedSnap.ByName {
			allNames[name] = struct{}{}
		}
	}
	for name := range in.ExplicitOverrides {
		allNames[name] = struct{}{}
	}
	return allNames
}

// lookupSnapshotPair returns the baseline and edited inspectedSymbol records for name.
func lookupSnapshotPair(
	baseSnap *inspectedSnapshot,
	editSnap *inspectedSnapshot,
	name string,
) (*inspectedSymbol, *inspectedSymbol) {
	// Look up name in each non-nil snapshot.
	var baseSym, editSym *inspectedSymbol
	if baseSnap != nil {
		baseSym = baseSnap.ByName[name]
	}
	if editSnap != nil {
		editSym = editSnap.ByName[name]
	}
	return baseSym, editSym
}

// reconcileSymbolEntry updates entry's baseline, origin, provenance, and blocking
// fields and returns any diagnostic emitted for this symbol.
func reconcileSymbolEntry(
	in *resolutionInputs,
	baseSym *inspectedSymbol,
	editSym *inspectedSymbol,
	reqVal string,
	hasOverride bool,
) *os_kconfig.Diagnostic {
	// Populate baseline comparison and layer assignment provenance.
	entry := editSym.Entry
	baseVal := ""
	if baseSym != nil {
		baseVal = baseSym.Entry.GetEffectiveValue()
	}
	entry.BaselineValue = baseVal
	entry.ChangedFromBaseline = entry.GetEffectiveValue() != baseVal
	attachProvenance(entry, in.Provenance[entry.GetName()])

	// Classify direct workspace overrides versus forced selections and transitive Kconfig changes.
	if hasOverride {
		entry.RequestedValue = reqVal
		entry.EffectiveOrigin = os_kconfig.ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE
		entry.EffectiveSourceLayer = cmp.Or(in.Req.WorkspaceName, "workspace")
		if entry.GetEffectiveValue() != reqVal {
			entry.Blocked = true
			if fixupSrc := in.BuildrootFixupSources[entry.GetName()]; fixupSrc != "" {
				entry.EffectiveOrigin = os_kconfig.ValueOrigin_VALUE_ORIGIN_BASE_POST
				entry.EffectiveSourceLayer = fixupSrc
				entry.BlockingExpr = "forced by " + fixupSrc
				return &os_kconfig.Diagnostic{
					Severity:     os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
					Code:         os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_BLOCKED_BY_DEPENDENCY,
					Domain:       in.Req.Domain,
					SymbolName:   entry.GetName(),
					LayerName:    fixupSrc,
					BlockingExpr: entry.BlockingExpr,
					Message: "requested value " + reqVal + " for " + entry.GetName() +
						" was overridden to " + entry.GetEffectiveValue() +
						" by late Buildroot fixup (" + fixupSrc + ")",
				}
			}
			if len(entry.GetSelectedBy()) > 0 {
				entry.EffectiveOrigin = os_kconfig.ValueOrigin_VALUE_ORIGIN_SELECTED
				entry.EffectiveSourceLayer = "selected by " + strings.Join(entry.GetSelectedBy(), ", ")
				entry.BlockingExpr = cmp.Or(editSym.RevDepExpr, entry.EffectiveSourceLayer)
			} else if entry.BlockingExpr == "" {
				entry.BlockingExpr = entry.GetDependsExpr()
			}
			return classifyOverrideMismatch(in.Req.Domain, entry, reqVal)
		}
		return nil
	}

	// Surface when native Kconfig forced a value via select despite a layer fragment request.
	if forcedDiag := detectForcedLayerAssignment(in.Req.Domain, editSym); forcedDiag != nil {
		return forcedDiag
	}

	// Mark non-overridden changes as transitive and emit an informational diagnostic.
	if entry.ChangedFromBaseline {
		entry.TransitiveChange = true
		if len(entry.GetSelectedBy()) > 0 {
			entry.EffectiveOrigin = os_kconfig.ValueOrigin_VALUE_ORIGIN_SELECTED
		} else if editSym.ImpliedExpr != "" {
			entry.EffectiveOrigin = os_kconfig.ValueOrigin_VALUE_ORIGIN_IMPLIED
		}
		return &os_kconfig.Diagnostic{
			Severity:   os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_INFO,
			Code:       os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_TRANSITIVE_CHANGE,
			Domain:     in.Req.Domain,
			SymbolName: entry.GetName(),
			Message:    "symbol changed transitively via Kconfig dependencies: " + entry.GetName(),
		}
	}
	return nil
}

// attachProvenance applies layer assignment provenance, shadowing status, and
// native Kconfig forced-select overrides to entry.
func attachProvenance(entry *os_kconfig.SymbolEntry, records []*os_kconfig.AssignmentRecord) {
	// Skip when no layer fragments assigned this symbol.
	if len(records) == 0 {
		return
	}

	// Clone provenance records so per-symbol annotations do not mutate shared maps.
	cloned := make([]*os_kconfig.AssignmentRecord, len(records))
	for i, rec := range records {
		cloned[i] = rec.CloneVT()
	}
	entry.Assignments = cloned
	last := cloned[len(cloned)-1]
	entry.EffectiveOrigin = last.GetOrigin()
	entry.EffectiveSourceLayer = last.GetLayerName()
	for _, rec := range cloned {
		if rec.GetShadowed() {
			entry.Shadowed = true
			break
		}
	}

	// Preserve native Kconfig's effective value and surface the forcing select rule
	// when a layer requested a value that an active Kconfig select overrode.
	if last.GetValue() != entry.GetEffectiveValue() && len(entry.GetSelectedBy()) > 0 {
		forcedBy := "selected by " + strings.Join(entry.GetSelectedBy(), ", ")
		last.Shadowed = true
		last.ShadowedByLayer = forcedBy
		entry.EffectiveOrigin = os_kconfig.ValueOrigin_VALUE_ORIGIN_SELECTED
		entry.EffectiveSourceLayer = forcedBy
		entry.Shadowed = true
		entry.Blocked = true
		if entry.BlockingExpr == "" {
			entry.BlockingExpr = forcedBy
		}
	}
}

// detectForcedLayerAssignment emits a deterministic warning when a layer
// fragment requested a value (for example, # CONFIG_WIRELESS is not set) that
// native Kconfig forced to a different value via select (for example, WLAN).
func detectForcedLayerAssignment(
	domain os_kconfig.KconfigDomain,
	editSym *inspectedSymbol,
) *os_kconfig.Diagnostic {
	// Only emit when a layer assignment disagrees with native Kconfig's active select.
	entry := editSym.Entry
	records := entry.GetAssignments()
	if len(records) == 0 || len(entry.GetSelectedBy()) == 0 {
		return nil
	}
	last := records[len(records)-1]
	if last.GetValue() == entry.GetEffectiveValue() {
		return nil
	}

	// Record the exact Kconfig rev_dep expression and return an explanatory diagnostic.
	forcingExpr := cmp.Or(editSym.RevDepExpr, "selected by "+strings.Join(entry.GetSelectedBy(), ", "))
	entry.BlockingExpr = forcingExpr
	return &os_kconfig.Diagnostic{
		Severity:     os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_WARNING,
		Code:         os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_DROPPED_OPTION,
		Domain:       domain,
		SymbolName:   entry.GetName(),
		LayerName:    last.GetLayerName(),
		BlockingExpr: forcingExpr,
		Message: "layer " + last.GetLayerName() + " requested " + entry.GetName() + "=" + last.GetValue() +
			", but native Kconfig forced " + entry.GetEffectiveValue() + " via select (" + forcingExpr + ")",
	}
}

// classifyOverrideMismatch builds the diagnostic explaining why an explicit
// override did not take its requested value in native Kconfig.
func classifyOverrideMismatch(
	domain os_kconfig.KconfigDomain,
	entry *os_kconfig.SymbolEntry,
	requested string,
) *os_kconfig.Diagnostic {
	// Report blocked dependency when visibility or dependencies restrict the symbol.
	if !entry.GetVisible() || !entry.GetChangeable() || entry.GetDependsExpr() != "" {
		return &os_kconfig.Diagnostic{
			Severity:   os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
			Code:       os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_BLOCKED_BY_DEPENDENCY,
			Domain:     domain,
			SymbolName: entry.GetName(),
			Message: "requested value " + requested + " for " + entry.GetName() +
				" is blocked by Kconfig dependencies (effective: " + entry.GetEffectiveValue() + ")",
			BlockingExpr:  cmp.Or(entry.GetBlockingExpr(), entry.GetDependsExpr()),
			Prerequisites: entry.GetPrerequisites(),
		}
	}

	// Report invalid value when allowed tristate/bool values exclude requested.
	if len(entry.GetAllowedValues()) > 0 && !slices.Contains(entry.GetAllowedValues(), requested) {
		return &os_kconfig.Diagnostic{
			Severity:   os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
			Code:       os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_INVALID_VALUE,
			Domain:     domain,
			SymbolName: entry.GetName(),
			Message:    "requested value " + requested + " is not allowed for " + entry.GetName(),
		}
	}

	// Fall back to dropped option when native Kconfig normalized the value away.
	return &os_kconfig.Diagnostic{
		Severity:   os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_WARNING,
		Code:       os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_DROPPED_OPTION,
		Domain:     domain,
		SymbolName: entry.GetName(),
		Message:    "native Kconfig resolved " + entry.GetName() + " to " + entry.GetEffectiveValue() + " instead of " + requested,
	}
}

// symbolChangeKind classifies why a symbol appears in ChangedSymbols.
type symbolChangeKind int

const (
	// symbolChangeNone indicates an unchanged, unedited, unblocked, unshadowed symbol.
	symbolChangeNone symbolChangeKind = iota
	// symbolChangeDirect indicates an explicitly overridden symbol.
	symbolChangeDirect
	// symbolChangeEffective indicates a symbol whose effective value differs from baseline.
	symbolChangeEffective
	// symbolChangeShadowed indicates a symbol with shadowed layer provenance.
	symbolChangeShadowed
)

// classifySymbolVisibility classifies whether entry belongs in ChangedSymbols.
func classifySymbolVisibility(entry *os_kconfig.SymbolEntry, hasOverride bool) symbolChangeKind {
	switch {
	case hasOverride:
		return symbolChangeDirect
	case entry.GetChangedFromBaseline():
		return symbolChangeEffective
	case entry.GetShadowed():
		return symbolChangeShadowed
	default:
		return symbolChangeNone
	}
}

// symbolDeltaChanged reports whether visibility, allowed values, or effective
// value changed between baseline and edited snapshots.
func symbolDeltaChanged(baseSym *inspectedSymbol, editSym *inspectedSymbol) bool {
	// Treat presence or absence changes between snapshots as a delta.
	if baseSym == nil || editSym == nil {
		return baseSym != editSym
	}

	// Compare effective value, visibility, changeability, blocking, and allowed values.
	b := baseSym.Entry
	e := editSym.Entry
	return b.GetEffectiveValue() != e.GetEffectiveValue() ||
		b.GetVisible() != e.GetVisible() ||
		b.GetChangeable() != e.GetChangeable() ||
		b.GetBlocked() != e.GetBlocked() ||
		!slices.Equal(b.GetAllowedValues(), e.GetAllowedValues())
}

// sortDiagnostics orders diagnostics deterministically by descending severity,
// then symbol name, then diagnostic code.
func sortDiagnostics(diags []*os_kconfig.Diagnostic) {
	slices.SortFunc(diags, func(a, b *os_kconfig.Diagnostic) int {
		if c := cmp.Compare(b.GetSeverity(), a.GetSeverity()); c != 0 {
			return c
		}
		if c := cmp.Compare(a.GetSymbolName(), b.GetSymbolName()); c != 0 {
			return c
		}
		return cmp.Compare(a.GetCode(), b.GetCode())
	})
}

// nativeCommandDrainTimeout bounds how long runNativeCommand reads output after
// the tool exits or ctx ends, because a child of make or sh can outlive it and
// hold its pipes open.
const nativeCommandDrainTimeout = 2 * time.Second

// runNativeCommand runs an external tool in dir with env and returns stdout.
// It returns within nativeCommandDrainTimeout of the tool's exit or ctx's end.
func runNativeCommand(
	ctx context.Context,
	dir string,
	env []string,
	name string,
	args ...string,
) ([]byte, error) {
	// Configure the subprocess with separate stdout and stderr buffers.
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = nativeCommandDrainTimeout

	// Execute the command and wrap any failure with stderr context.
	if err := cmd.Run(); err != nil {
		errText := strings.TrimSpace(stderr.String())
		if errText != "" {
			return nil, errors.Wrapf(err, "%s: %s (run %s)", name, strings.Join(strings.Fields(errText), " "), strings.Join(args, " "))
		}
		return nil, errors.Wrapf(err, "run %s %s", name, strings.Join(args, " "))
	}
	return stdout.Bytes(), nil
}

// detectKconfigCFlags inspects kconfig headers in headerDirs and returns
// compatibility preprocessor flags for kconfig_inspect.c.
func detectKconfigCFlags(headerDirs []string) []string {
	// Scan kconfig headers for API version signatures across Buildroot and Linux versions.
	var flags []string
	var haveChangeable, haveChoiceValue, haveImply, haveOneArgForAll, haveInternalH, haveMenuFilename, haveExprList bool
	for _, dir := range headerDirs {
		if _, err := os.Stat(filepath.Join(dir, "internal.h")); err == nil {
			haveInternalH = true
		}
		for _, header := range []string{"lkc.h", "lkc_proto.h", "expr.h", "internal.h"} {
			raw, err := os.ReadFile(filepath.Join(dir, header))
			if err != nil {
				continue
			}
			text := string(raw)
			if strings.Contains(text, "sym_is_changeable") {
				haveChangeable = true
			}
			if strings.Contains(text, "sym_is_choice_value") {
				haveChoiceValue = true
			}
			if strings.Contains(text, "P_IMPLY") {
				haveImply = true
			}
			if strings.Contains(text, "#define for_all_symbols(sym)") {
				haveOneArgForAll = true
			}
			if strings.Contains(text, "const char *filename;") {
				haveMenuFilename = true
			}
			if strings.Contains(text, "E_LIST") {
				haveExprList = true
			}
		}
	}

	// Emit corresponding preprocessor defines for detected header capabilities.
	if haveChangeable {
		flags = append(flags, "-DHAVE_SYM_IS_CHANGEABLE")
	}
	if haveChoiceValue {
		flags = append(flags, "-DHAVE_SYM_IS_CHOICE_VALUE")
	}
	if haveImply {
		flags = append(flags, "-DHAVE_KCONFIG_IMPLY")
	}
	if haveOneArgForAll {
		flags = append(flags, "-DKCONFIG_FOR_ALL_SYMBOLS_1ARG")
	}
	if haveInternalH {
		flags = append(flags, "-DHAVE_KCONFIG_INTERNAL_H")
	}
	if haveMenuFilename {
		flags = append(flags, "-DHAVE_MENU_FILENAME")
	}
	if haveExprList {
		flags = append(flags, "-DHAVE_EXPR_E_LIST")
	}
	return flags
}

// collectKconfigObjects returns all compiled .o files in dir excluding standalone
// UI/CLI entrypoints that define main().
func collectKconfigObjects(dir string) ([]string, error) {
	// Read object files from the isolated build directory.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, errors.Wrap(err, "read kconfig object dir")
	}

	// Keep shared Kconfig library objects and skip entrypoints with main().
	excluded := map[string]struct{}{
		"conf.o":            {},
		"mconf.o":           {},
		"nconf.o":           {},
		"qconf.o":           {},
		"gconf.o":           {},
		"kconfig_inspect.o": {},
	}
	objs := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".o") {
			continue
		}
		if _, skip := excluded[name]; skip {
			continue
		}
		objs = append(objs, filepath.Join(dir, name))
	}
	slices.Sort(objs)
	return objs, nil
}

// isExecutableFile reports whether path exists as a regular executable file.
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

// savedCatalog keeps the effective menus and values from native Kconfig and
// compares them with the untouched board defaults for reset and provenance.
func savedCatalog(in *resolutionInputs) *os_kconfig.DomainCatalog {
	// Reconcile indirect effects as well as directly saved assignments.
	for name, sym := range in.EditedSnap.ByName {
		value, explicit := in.ExplicitOverrides[name]
		reconcileSymbolEntry(in, in.BaselineSnap.ByName[name], sym, value, explicit)
	}
	return in.EditedSnap.Catalog
}

// _ is a type assertion
var _ os_kconfig.Engine = (*NativeEngine)(nil)
