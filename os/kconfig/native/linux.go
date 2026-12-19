package os_kconfig_native

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// linuxTools holds the cached native Linux scripts/kconfig/conf and
// kconfig_inspect binary paths compiled inside ScratchDir.
type linuxTools struct {
	// ConfBin is the path to the compiled Linux conf executable.
	ConfBin string
	// InspectBin is the path to the compiled Linux kconfig_inspect executable.
	InspectBin string
}

// catalogLinux loads the pinned Linux Kconfig catalog using native out-of-tree
// scripts/kconfig/conf and kconfig_inspect inside req.ScratchDir.
func catalogLinux(
	ctx context.Context,
	cc string,
	req *os_kconfig.EvaluateRequest,
) (*os_kconfig.DomainCatalog, error) {
	// Locate or extract the Linux kernel source tree and build or reuse Kconfig tools.
	linuxSrc, err := locateOrExtractLinuxSource(ctx, req)
	if err != nil {
		return nil, err
	}
	arch, _ := normalizeLinuxArch(req.Arch)
	tools, err := ensureLinuxTools(ctx, cc, linuxSrc, arch, req.ScratchDir)
	if err != nil {
		return nil, err
	}

	// Merge baseline fragments into ScratchDir/linux/baseline.fragment.
	workDir := filepath.Join(req.ScratchDir, "linux")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create linux scratch dir")
	}
	finalConfigDir, _ := deterministicSkiffWorkspacePaths(req)
	meta := buildSkiffSubstitutions(req, finalConfigDir)
	merged := mergeLayerFragmentsWithMeta(req.Domain, req.Layers, req.SourceRoot, meta)
	var baseFrags []string
	if strings.TrimSpace(merged.MergedText) != "" {
		baseFragPath := filepath.Join(workDir, "baseline.fragment")
		if err := os.WriteFile(baseFragPath, []byte(merged.MergedText), 0o644); err != nil {
			return nil, errors.Wrap(err, "write linux baseline fragment")
		}
		baseFrags = append(baseFrags, baseFragPath)
	}

	// Resolve clean ARCH defconfig plus baseline fragments and introspect the result.
	baseOutDir := filepath.Join(workDir, "baseline-out")
	baseCfgPath, _, err := resolveLinuxConfig(ctx, cc, linuxSrc, arch, baseOutDir, baseFrags)
	if err != nil {
		return nil, err
	}
	snap, err := inspectLinuxConfig(ctx, cc, tools, linuxSrc, arch, baseOutDir, baseCfgPath, req)
	if err != nil {
		return nil, err
	}

	// Attach merged layer provenance to every baseline catalog symbol.
	for name, sym := range snap.ByName {
		attachProvenance(sym.Entry, merged.Provenance[name])
	}
	return snap.Catalog, nil
}

// evaluateLinux resolves baseline, edited, and clean-room round-trip Linux
// kernel configurations natively inside req.ScratchDir.
func evaluateLinux(
	ctx context.Context,
	cc string,
	req *os_kconfig.EvaluateRequest,
) (*os_kconfig.DomainResolution, error) {
	// Locate or extract the Linux kernel source tree and build or reuse Kconfig tools.
	linuxSrc, err := locateOrExtractLinuxSource(ctx, req)
	if err != nil {
		return nil, err
	}
	arch, _ := normalizeLinuxArch(req.Arch)
	tools, err := ensureLinuxTools(ctx, cc, linuxSrc, arch, req.ScratchDir)
	if err != nil {
		return nil, err
	}

	// Merge baseline fragments into ScratchDir/linux/baseline.fragment.
	workDir := filepath.Join(req.ScratchDir, "linux")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create linux scratch dir")
	}
	finalConfigDir, _ := deterministicSkiffWorkspacePaths(req)
	meta := buildSkiffSubstitutions(req, finalConfigDir)
	merged := mergeLayerFragmentsWithMeta(req.Domain, req.Layers, req.SourceRoot, meta)
	var baseFrags []string
	if strings.TrimSpace(merged.MergedText) != "" {
		baseFragPath := filepath.Join(workDir, "baseline.fragment")
		if err := os.WriteFile(baseFragPath, []byte(merged.MergedText), 0o644); err != nil {
			return nil, errors.Wrap(err, "write linux baseline fragment")
		}
		baseFrags = append(baseFrags, baseFragPath)
	}

	// Resolve and introspect the clean baseline kernel .config.
	baseOutDir := filepath.Join(workDir, "baseline-out")
	baseCfgPath, baseCfgBytes, err := resolveLinuxConfig(ctx, cc, linuxSrc, arch, baseOutDir, baseFrags)
	if err != nil {
		return nil, err
	}
	baseSnap, err := inspectLinuxConfig(ctx, cc, tools, linuxSrc, arch, baseOutDir, baseCfgPath, req)
	if err != nil {
		return nil, err
	}

	// Apply existing override fragment and draft edits into override.fragment.
	explicitOverrides := applyEditsToOverrides(req.Domain, req.ExistingOverrideFragment, req.Edits)
	overrideText := formatOverrideFragment(explicitOverrides, baseSnap)
	editFrags := slices.Clone(baseFrags)
	if strings.TrimSpace(overrideText) != "" {
		overridePath := filepath.Join(workDir, "override.fragment")
		if err := os.WriteFile(overridePath, []byte(overrideText), 0o644); err != nil {
			return nil, errors.Wrap(err, "write linux override fragment")
		}
		editFrags = append(editFrags, overridePath)
	}

	// Resolve and introspect the edited Linux kernel .config.
	editOutDir := filepath.Join(workDir, "edited-out")
	editCfgPath, editCfgBytes, err := resolveLinuxConfig(ctx, cc, linuxSrc, arch, editOutDir, editFrags)
	if err != nil {
		return nil, err
	}
	editSnap, err := inspectLinuxConfig(ctx, cc, tools, linuxSrc, arch, editOutDir, editCfgPath, req)
	if err != nil {
		return nil, err
	}

	// Construct the minimal override fragment preserving explicit disables and omitting transitive selects.
	baseMap := parseDotConfig(req.Domain, string(baseCfgBytes))
	editMap := parseDotConfig(req.Domain, string(editCfgBytes))
	minimalFragment := buildMinimalFragment(explicitOverrides, baseMap, editMap, editSnap)

	// Run clean-room round-trip regeneration from clean arch defconfig plus baseline and minimal fragment alone.
	rtOutDir := filepath.Join(workDir, "roundtrip-out")
	if err := os.RemoveAll(rtOutDir); err != nil {
		return nil, errors.Wrap(err, "clean linux roundtrip dir")
	}
	rtFrags := slices.Clone(baseFrags)
	if strings.TrimSpace(minimalFragment) != "" {
		minimalPath := filepath.Join(workDir, "minimal.fragment")
		if err := os.WriteFile(minimalPath, []byte(minimalFragment), 0o644); err != nil {
			return nil, errors.Wrap(err, "write linux minimal fragment")
		}
		rtFrags = append(rtFrags, minimalPath)
	}
	_, rtCfgBytes, err := resolveLinuxConfig(ctx, cc, linuxSrc, arch, rtOutDir, rtFrags)
	if err != nil {
		return nil, err
	}

	// Assemble the authoritative DomainResolution with digests, deltas, and diagnostics.
	return buildResolution(&resolutionInputs{
		Req:               req,
		BaselineConfig:    baseCfgBytes,
		EditedConfig:      editCfgBytes,
		RoundtripConfig:   rtCfgBytes,
		BaselineSnap:      baseSnap,
		EditedSnap:        editSnap,
		Provenance:        merged.Provenance,
		ExplicitOverrides: explicitOverrides,
		MinimalFragment:   minimalFragment,
	}), nil
}

// locateOrExtractLinuxSource returns a verified read-only Linux source
// directory matching the exact pinned kernel version in req.SourcePin.Revision.
// It refuses empty version pins, missing archives, and mismatched LinuxSourceDir
// trees with no substring or sorted fallback.
func locateOrExtractLinuxSource(
	ctx context.Context,
	req *os_kconfig.EvaluateRequest,
) (string, error) {
	// Require an explicit resolved Linux kernel version derived from Buildroot settings.
	wantedRev := ""
	if req.SourcePin != nil {
		wantedRev = strings.TrimSpace(req.SourcePin.GetRevision())
	}
	if wantedRev == "" {
		return "", errors.Wrap(
			os_kconfig.ErrMissingSource,
			"pinned linux kernel version is required (derive from resolved Buildroot BR2_LINUX_KERNEL_VERSION)",
		)
	}

	// Use an explicit read-only LinuxSourceDir only when its Makefile matches wantedRev.
	if dir := strings.TrimSpace(req.LinuxSourceDir); dir != "" {
		if !hasLinuxKconfigTree(dir) {
			return "", errors.Wrapf(os_kconfig.ErrMissingSource, "invalid linux source dir %s", dir)
		}
		actual := readLinuxMakefileVersion(dir)
		if !actual.Matches(wantedRev) {
			return "", errors.Wrapf(
				os_kconfig.ErrMissingSource,
				"linux source dir %s has kernel version %q, want pinned version %q",
				dir,
				actual.String(),
				wantedRev,
			)
		}
		return dir, nil
	}

	// Search configured tarball directories for an exact linux-<wantedRev>.tar.{xz,gz} archive.
	tarballPath, err := findLinuxTarball(req, wantedRev)
	if err != nil {
		return "", err
	}

	// Extract the matched tarball into ScratchDir/linux-src once and verify its Makefile version.
	extractRoot := filepath.Join(req.ScratchDir, "linux-src")
	if err := os.MkdirAll(extractRoot, 0o755); err != nil {
		return "", errors.Wrap(err, "create linux-src scratch dir")
	}
	stem := stripTarballSuffix(filepath.Base(tarballPath))
	extractedDir := filepath.Join(extractRoot, stem)
	if hasLinuxKconfigTree(extractedDir) {
		actual := readLinuxMakefileVersion(extractedDir)
		if !actual.Matches(wantedRev) {
			return "", errors.Wrapf(
				os_kconfig.ErrMissingSource,
				"cached extracted linux tree %s has version %q, want pinned version %q",
				extractedDir,
				actual.String(),
				wantedRev,
			)
		}
		return extractedDir, nil
	}
	if _, err := runNativeCommand(ctx, extractRoot, os.Environ(), "tar", "-xf", tarballPath, "-C", extractRoot); err != nil {
		return "", errors.Wrap(err, "extract linux tarball")
	}
	if hasLinuxKconfigTree(extractedDir) {
		actual := readLinuxMakefileVersion(extractedDir)
		if !actual.Matches(wantedRev) {
			return "", errors.Wrapf(
				os_kconfig.ErrMissingSource,
				"extracted tarball %s has kernel version %q, want pinned version %q",
				tarballPath,
				actual.String(),
				wantedRev,
			)
		}
		return extractedDir, nil
	}

	// Check extractRoot subdirectories only if their Makefile version matches wantedRev.
	entries, err := os.ReadDir(extractRoot)
	if err != nil {
		return "", errors.Wrap(err, "read extracted linux-src dir")
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(extractRoot, entry.Name())
		if hasLinuxKconfigTree(candidate) && readLinuxMakefileVersion(candidate).Matches(wantedRev) {
			return candidate, nil
		}
	}
	return "", errors.Wrapf(
		os_kconfig.ErrMissingSource,
		"extracted tarball %s lacked linux Kconfig matching pinned version %q",
		tarballPath,
		wantedRev,
	)
}

// hasLinuxKconfigTree reports whether dir contains Linux's Kconfig and scripts/kconfig.
func hasLinuxKconfigTree(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "Kconfig")); err != nil {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "scripts", "kconfig"))
	return err == nil && info.IsDir()
}

// findLinuxTarball locates an exact linux-<wantedRev>.tar.{xz,gz} archive across
// req.LinuxTarballDir and SourceRoot/buildroot/dl/linux, refusing absent archives
// with no substring matching or sorted fallback.
func findLinuxTarball(req *os_kconfig.EvaluateRequest, wantedRev string) (string, error) {
	// Require a non-empty pinned Linux version before searching disk.
	wantedRev = strings.TrimSpace(wantedRev)
	if wantedRev == "" {
		return "", errors.Wrap(os_kconfig.ErrMissingSource, "pinned linux kernel version is empty")
	}
	exactNames := []string{
		"linux-" + wantedRev + ".tar.xz",
		"linux-" + wantedRev + ".tar.gz",
	}

	// Build the ordered list of read-only tarball search directories.
	searchDirs := make([]string, 0, 3)
	if dir := strings.TrimSpace(req.LinuxTarballDir); dir != "" {
		searchDirs = append(searchDirs, dir)
	}
	if root := strings.TrimSpace(req.SourceRoot); root != "" {
		searchDirs = append(searchDirs,
			filepath.Join(root, "buildroot", "dl", "linux"),
			filepath.Join(root, "dl", "linux"),
		)
	}

	// Probe exact expected filenames in search order without substring or sorted fallbacks.
	for _, dir := range searchDirs {
		for _, exact := range exactNames {
			full := filepath.Join(dir, exact)
			info, err := os.Stat(full)
			if err == nil && !info.IsDir() {
				return full, nil
			}
		}
	}
	return "", errors.Wrapf(
		os_kconfig.ErrMissingSource,
		"exact linux archive %v not found in %v",
		exactNames,
		searchDirs,
	)
}

// stripTarballSuffix strips .tar.xz or .tar.gz from a tarball filename.
func stripTarballSuffix(name string) string {
	name = strings.TrimSuffix(name, ".tar.xz")
	return strings.TrimSuffix(name, ".tar.gz")
}

// DeriveLinuxVersionFromConfig returns the resolved Linux kernel version
// specified by Buildroot .config assignments (for example, "7.3.9"), or empty
// string if Buildroot does not specify a concrete Linux kernel version.
func DeriveLinuxVersionFromConfig(dotConfig map[string]string) string {
	// Prefer Buildroot's resolved BR2_LINUX_KERNEL_VERSION unless it is the "custom" placeholder.
	if v := strings.TrimSpace(dotConfig["BR2_LINUX_KERNEL_VERSION"]); v != "" && v != "custom" {
		return v
	}
	if dotConfig["BR2_LINUX_KERNEL_CUSTOM_VERSION"] == "y" {
		if v := strings.TrimSpace(dotConfig["BR2_LINUX_KERNEL_CUSTOM_VERSION_VALUE"]); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(dotConfig["BR2_LINUX_KERNEL_SOURCE_VERSION"]); v != "" {
		return v
	}
	return ""
}

// DeriveLinuxVersionFromSymbols extracts the resolved Linux kernel version from
// Buildroot SymbolEntry records (such as DomainCatalog.Symbols or ChangedSymbols).
func DeriveLinuxVersionFromSymbols(entries []*os_kconfig.SymbolEntry) string {
	vals := make(map[string]string, 4)
	for _, entry := range entries {
		switch entry.GetName() {
		case "BR2_LINUX_KERNEL_VERSION",
			"BR2_LINUX_KERNEL_CUSTOM_VERSION",
			"BR2_LINUX_KERNEL_CUSTOM_VERSION_VALUE",
			"BR2_LINUX_KERNEL_SOURCE_VERSION":
			vals[entry.GetName()] = entry.GetEffectiveValue()
		}
	}
	return DeriveLinuxVersionFromConfig(vals)
}

// normalizeLinuxArch normalizes a target architecture into Linux ARCH and SRCARCH values.
func normalizeLinuxArch(raw string) (string, string) {
	arch := strings.TrimSpace(raw)
	if arch == "" {
		arch = "x86_64"
	}
	switch arch {
	case "x86_64", "i386", "x86":
		return arch, "x86"
	case "aarch64", "arm64":
		return "arm64", "arm64"
	case "riscv64", "riscv32", "riscv":
		return "riscv", "riscv"
	default:
		return arch, arch
	}
}

// ensureLinuxTools builds Linux scripts/kconfig/conf and kconfig_inspect
// out-of-tree inside ScratchDir/tools/linux-kconfig using O=<scratch-out>.
func ensureLinuxTools(
	ctx context.Context,
	cc string,
	linuxSrc string,
	arch string,
	scratchDir string,
) (*linuxTools, error) {
	// Reuse cached binaries when both conf and kconfig_inspect already exist.
	toolDir := filepath.Join(scratchDir, "tools", "linux-kconfig")
	confBin := filepath.Join(toolDir, "conf")
	inspectBin := filepath.Join(toolDir, "kconfig_inspect")
	if isExecutableFile(confBin) && isExecutableFile(inspectBin) {
		return &linuxTools{
			ConfBin:    confBin,
			InspectBin: inspectBin,
		}, nil
	}

	// Build scripts/kconfig/conf strictly out-of-tree via O=<buildDir>.
	buildDir := filepath.Join(toolDir, "build")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create linux kconfig build dir")
	}
	makeArgs := []string{
		"-C", linuxSrc,
		"O=" + buildDir,
		"ARCH=" + arch,
		"HOSTCC=" + cc,
		"defconfig",
	}
	if _, err := runNativeCommand(ctx, buildDir, os.Environ(), "make", makeArgs...); err != nil {
		return nil, errors.Wrap(os_kconfig.ErrNativeToolUnavailable, err.Error())
	}

	// Compile and link kconfig_inspect.c against Linux's out-of-tree kconfig objects.
	if err := buildLinuxInspectBinary(ctx, cc, linuxSrc, buildDir, inspectBin); err != nil {
		return nil, err
	}
	if err := copyExecutableFile(filepath.Join(buildDir, "scripts", "kconfig", "conf"), confBin); err != nil {
		return nil, errors.Wrap(err, "install cached linux conf")
	}

	return &linuxTools{
		ConfBin:    confBin,
		InspectBin: inspectBin,
	}, nil
}

// buildLinuxInspectBinary compiles kconfig_inspect.c against Linux's out-of-tree
// scripts/kconfig objects and writes the linked binary to inspectBin.
func buildLinuxInspectBinary(
	ctx context.Context,
	cc string,
	linuxSrc string,
	buildDir string,
	inspectBin string,
) error {
	// Write embedded kconfig_inspect.c into the scratch build directory.
	srcKconfigDir := filepath.Join(linuxSrc, "scripts", "kconfig")
	objKconfigDir := filepath.Join(buildDir, "scripts", "kconfig")
	inspectSrc := filepath.Join(objKconfigDir, "kconfig_inspect.c")
	inspectObj := filepath.Join(objKconfigDir, "kconfig_inspect.o")
	if err := os.WriteFile(inspectSrc, kconfigInspectSource, 0o644); err != nil {
		return errors.Wrap(err, "write linux kconfig_inspect.c")
	}

	// Compile kconfig_inspect.o with Linux header compatibility flags.
	compileArgs := []string{
		"-O2",
		"-DLINUX_KCONFIG",
		"-I" + srcKconfigDir,
		"-I" + filepath.Join(linuxSrc, "scripts", "include"),
		"-I" + objKconfigDir,
	}
	compileArgs = append(compileArgs, detectKconfigCFlags([]string{srcKconfigDir, objKconfigDir})...)
	compileArgs = append(compileArgs, "-c", inspectSrc, "-o", inspectObj)
	if _, err := runNativeCommand(ctx, objKconfigDir, os.Environ(), cc, compileArgs...); err != nil {
		return errors.Wrap(os_kconfig.ErrNativeToolUnavailable, err.Error())
	}

	// Link kconfig_inspect against all Linux scripts/kconfig objects except main entrypoints.
	objs, err := collectKconfigObjects(objKconfigDir)
	if err != nil {
		return err
	}
	linkArgs := append([]string{"-o", inspectBin, inspectObj}, objs...)
	if _, err := runNativeCommand(ctx, objKconfigDir, os.Environ(), cc, linkArgs...); err != nil {
		return errors.Wrap(os_kconfig.ErrNativeToolUnavailable, err.Error())
	}
	return nil
}

// resolveLinuxConfig runs clean ARCH=<arch> defconfig, merges any ordered
// fragments via merge_config.sh, and finalizes with olddefconfig inside outDir.
func resolveLinuxConfig(
	ctx context.Context,
	cc string,
	linuxSrc string,
	arch string,
	outDir string,
	fragmentPaths []string,
) (string, []byte, error) {
	// Recreate outDir and generate the clean architecture defconfig.
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", nil, errors.Wrap(err, "create linux out dir")
	}
	defconfigArgs := []string{
		"-C", linuxSrc,
		"O=" + outDir,
		"ARCH=" + arch,
		"HOSTCC=" + cc,
		"defconfig",
	}
	if _, err := runNativeCommand(ctx, outDir, os.Environ(), "make", defconfigArgs...); err != nil {
		return "", nil, errors.Wrap(err, "run linux defconfig")
	}

	// Merge fragments using Linux's merge_config.sh and settle with olddefconfig.
	outCfg := filepath.Join(outDir, ".config")
	if len(fragmentPaths) > 0 {
		mergeScript := filepath.Join(linuxSrc, "scripts", "kconfig", "merge_config.sh")
		if info, err := os.Stat(mergeScript); err == nil && !info.IsDir() {
			mergeArgs := append([]string{mergeScript, "-m", "-O", outDir, outCfg}, fragmentPaths...)
			mergeEnv := linuxKconfigEnv(cc, linuxSrc, arch, outDir, outCfg)
			if _, err := runNativeCommand(ctx, linuxSrc, mergeEnv, "sh", mergeArgs...); err != nil {
				return "", nil, errors.Wrap(err, "run linux merge_config.sh")
			}
		} else {
			if err := appendFragmentsToConfig(outCfg, fragmentPaths); err != nil {
				return "", nil, err
			}
		}
		olddefArgs := []string{
			"-C", linuxSrc,
			"O=" + outDir,
			"ARCH=" + arch,
			"HOSTCC=" + cc,
			"olddefconfig",
		}
		if _, err := runNativeCommand(ctx, outDir, os.Environ(), "make", olddefArgs...); err != nil {
			return "", nil, errors.Wrap(err, "run linux olddefconfig")
		}
	}

	// Read the resolved .config bytes for digesting and parsing.
	cfgBytes, err := os.ReadFile(outCfg)
	if err != nil {
		return "", nil, errors.Wrap(err, "read resolved linux .config")
	}
	return outCfg, cfgBytes, nil
}

// appendFragmentsToConfig appends fragment files to configPath when a minimal
// kernel fixture lacks scripts/kconfig/merge_config.sh.
func appendFragmentsToConfig(configPath string, fragmentPaths []string) error {
	// Read existing base config and concatenate each fragment.
	base, err := os.ReadFile(configPath)
	if err != nil {
		return errors.Wrap(err, "read base linux .config")
	}
	var sb strings.Builder
	sb.Write(base)
	for _, frag := range fragmentPaths {
		data, readErr := os.ReadFile(frag)
		if readErr != nil {
			return errors.Wrap(readErr, "read linux fragment")
		}
		appendLayerText(&sb, string(data))
	}
	return os.WriteFile(configPath, []byte(sb.String()), 0o644)
}

// inspectLinuxConfig executes Linux kconfig_inspect on configPath and parses
// the resulting Linux Kconfig catalog snapshot.
func inspectLinuxConfig(
	ctx context.Context,
	cc string,
	tools *linuxTools,
	linuxSrc string,
	arch string,
	outDir string,
	configPath string,
	req *os_kconfig.EvaluateRequest,
) (*inspectedSnapshot, error) {
	// Run kconfig_inspect against linuxSrc/Kconfig with out-of-tree environment variables.
	env := linuxKconfigEnv(cc, linuxSrc, arch, outDir, configPath)
	out, err := runNativeCommand(ctx, linuxSrc, env, tools.InspectBin, "Kconfig", configPath)
	if err != nil {
		return nil, errors.Wrap(err, "run linux kconfig_inspect")
	}
	return parseInspectJSON(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, req.SourcePin, out)
}

// linuxKconfigEnv constructs the environment for Linux merge_config.sh and
// kconfig_inspect so all generated outputs remain inside outDir.
func linuxKconfigEnv(
	cc string,
	linuxSrc string,
	arch string,
	outDir string,
	configPath string,
) []string {
	// Filter ambient Kconfig variables before injecting isolated Linux paths.
	normArch, srcArch := normalizeLinuxArch(arch)
	env := make([]string, 0, len(os.Environ())+12)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "KCONFIG_") || strings.HasPrefix(kv, "CONFIG_=") {
			continue
		}
		env = append(env, kv)
	}

	// Populate Linux Kconfig variables pointing at read-only srctree and scratch outDir.
	env = append(env,
		"ARCH="+normArch,
		"SRCARCH="+srcArch,
		"srctree="+linuxSrc,
		"objtree="+outDir,
		"KCONFIG_CONFIG="+configPath,
		"KCONFIG_NOTIMESTAMP=1",
		"KCONFIG_AUTOCONFIG="+filepath.Join(outDir, "include", "config", "auto.conf"),
		"KCONFIG_AUTOHEADER="+filepath.Join(outDir, "include", "generated", "autoconf.h"),
		"KERNELVERSION="+cmp.Or(readLinuxVersion(linuxSrc), "0.0.0"),
		"CC="+cc,
		"HOSTCC="+cc,
		"LD=ld",
	)
	return env
}

// linuxMakefileVersion holds the parsed version fields from a Linux Makefile.
type linuxMakefileVersion struct {
	// Major is VERSION.
	Major string
	// Minor is PATCHLEVEL.
	Minor string
	// Patch is SUBLEVEL.
	Patch string
	// Extra is EXTRAVERSION.
	Extra string
}

// String returns the canonical Linux KERNELVERSION string (empty if unparsed).
func (v linuxMakefileVersion) String() string {
	if v.Major == "" || v.Minor == "" {
		return ""
	}
	if v.Patch == "" {
		return v.Major + "." + v.Minor + v.Extra
	}
	return v.Major + "." + v.Minor + "." + v.Patch + v.Extra
}

// Matches reports whether this Linux Makefile version exactly matches wantedRev.
// For a ".0" release (SUBLEVEL = 0), both "X.Y" and "X.Y.0" (with identical
// EXTRAVERSION) match; all other versions require exact equality.
func (v linuxMakefileVersion) Matches(wantedRev string) bool {
	// Require a non-empty target version and valid Makefile major/minor numbers.
	wanted := strings.TrimSpace(wantedRev)
	if wanted == "" || v.Major == "" || v.Minor == "" {
		return false
	}
	if wanted == v.String() {
		return true
	}
	if v.Patch == "0" && wanted == v.Major+"."+v.Minor+v.Extra {
		return true
	}
	return false
}

// readLinuxMakefileVersion parses VERSION, PATCHLEVEL, SUBLEVEL, and
// EXTRAVERSION from linuxSrc/Makefile.
func readLinuxMakefileVersion(linuxSrc string) linuxMakefileVersion {
	// Read the top of linuxSrc/Makefile where kernel version variables are declared.
	raw, err := os.ReadFile(filepath.Join(linuxSrc, "Makefile"))
	if err != nil {
		return linuxMakefileVersion{}
	}
	var ver linuxMakefileVersion
	var sawExtra bool
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(trimmed, "VERSION ="); ok {
			ver.Major = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(trimmed, "PATCHLEVEL ="); ok {
			ver.Minor = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(trimmed, "SUBLEVEL ="); ok {
			ver.Patch = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(trimmed, "EXTRAVERSION ="); ok {
			ver.Extra = strings.TrimSpace(v)
			sawExtra = true
		}
		if ver.Major != "" && ver.Minor != "" && ver.Patch != "" && sawExtra {
			break
		}
	}
	return ver
}

// readLinuxVersion extracts KERNELVERSION from linuxSrc/Makefile when available.
func readLinuxVersion(linuxSrc string) string {
	return readLinuxMakefileVersion(linuxSrc).String()
}
