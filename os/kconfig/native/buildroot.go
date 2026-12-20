package os_kconfig_native

import (
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// buildrootHostEnv holds host toolchain and Buildroot version variables probed
// once from the host compiler and read-only Buildroot Makefile so Kconfig sees
// the same HOSTARCH, HOST_GCC_VERSION, and BR2_VERSION_FULL as make defconfig.
type buildrootHostEnv struct {
	// HostArch is Buildroot's normalized HOSTARCH (for example, "x86_64").
	HostArch string
	// HostGCCVersion is Buildroot's HOST_GCC_VERSION clamped to HOSTCC_MAX_VERSION.
	HostGCCVersion string
	// VersionFull is Buildroot's BR2_VERSION_FULL from setlocalversion or Makefile.
	VersionFull string
}

// buildrootTools holds the cached native Buildroot conf and kconfig_inspect
// binary paths compiled inside ScratchDir.
type buildrootTools struct {
	// ConfBin is the path to the compiled Buildroot conf executable.
	ConfBin string
	// InspectBin is the path to the compiled Buildroot kconfig_inspect executable.
	InspectBin string
}

// catalogBuildroot loads the pinned Buildroot Kconfig catalog using native
// Buildroot conf and kconfig_inspect inside req.ScratchDir.
func catalogBuildroot(
	ctx context.Context,
	cc string,
	req *os_kconfig.EvaluateRequest,
) (*os_kconfig.DomainCatalog, error) {
	// Locate the read-only Buildroot tree and compile or reuse native Kconfig tools.
	brDir, err := locateBuildrootDir(req.SourceRoot, req.ToolBuildrootDir)
	if err != nil {
		return nil, err
	}
	tools, err := ensureBuildrootTools(ctx, cc, brDir, req.ScratchDir)
	if err != nil {
		return nil, err
	}

	// Merge baseline fragments and resolve the clean baseline .config in ScratchDir.
	workDir := filepath.Join(req.ScratchDir, "buildroot")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create buildroot scratch dir")
	}
	hostEnv := probeBuildrootHostEnv(ctx, cc, brDir)
	merged, baseText := buildBuildrootBaselineText(req)
	baseDefconfig := filepath.Join(workDir, "baseline.defconfig")
	if err := os.WriteFile(baseDefconfig, []byte(baseText), 0o644); err != nil {
		return nil, errors.Wrap(err, "write buildroot baseline defconfig")
	}

	// Resolve and introspect the baseline configuration.
	baseOutDir := filepath.Join(workDir, "baseline-out")
	baseCfgPath, _, err := resolveBuildrootDefconfig(ctx, tools, brDir, baseOutDir, baseDefconfig, req.BuildrootExternalDirs, hostEnv)
	if err != nil {
		return nil, err
	}
	snap, err := inspectBuildrootConfig(ctx, tools, brDir, baseOutDir, baseCfgPath, req, hostEnv)
	if err != nil {
		return nil, err
	}

	// Attach merged layer provenance to every baseline catalog symbol.
	for name, sym := range snap.ByName {
		attachProvenance(sym.Entry, merged.Provenance[name])
	}
	return snap.Catalog, nil
}

// evaluateBuildroot resolves baseline, edited, and clean-room round-trip
// Buildroot configurations natively inside req.ScratchDir.
func evaluateBuildroot(
	ctx context.Context,
	cc string,
	req *os_kconfig.EvaluateRequest,
) (*os_kconfig.DomainResolution, error) {
	// Locate the read-only Buildroot tree and compile or reuse native Kconfig tools.
	brDir, err := locateBuildrootDir(req.SourceRoot, req.ToolBuildrootDir)
	if err != nil {
		return nil, err
	}
	tools, err := ensureBuildrootTools(ctx, cc, brDir, req.ScratchDir)
	if err != nil {
		return nil, err
	}

	// Merge baseline fragments into ScratchDir/buildroot/baseline.defconfig.
	workDir := filepath.Join(req.ScratchDir, "buildroot")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create buildroot scratch dir")
	}
	hostEnv := probeBuildrootHostEnv(ctx, cc, brDir)
	merged, baseText := buildBuildrootBaselineText(req)
	baseDefconfig := filepath.Join(workDir, "baseline.defconfig")
	if err := os.WriteFile(baseDefconfig, []byte(baseText), 0o644); err != nil {
		return nil, errors.Wrap(err, "write buildroot baseline defconfig")
	}

	// Resolve and introspect the clean baseline .config.
	baseOutDir := filepath.Join(workDir, "baseline-out")
	baseCfgPath, baseCfgBytes, err := resolveBuildrootDefconfig(ctx, tools, brDir, baseOutDir, baseDefconfig, req.BuildrootExternalDirs, hostEnv)
	if err != nil {
		return nil, err
	}
	baseSnap, err := inspectBuildrootConfig(ctx, tools, brDir, baseOutDir, baseCfgPath, req, hostEnv)
	if err != nil {
		return nil, err
	}

	// Apply existing override fragment and draft edits into edited.defconfig.
	explicitOverrides := applyEditsToOverrides(req.Domain, req.ExistingOverrideFragment, req.Edits)
	overrideText := formatOverrideFragment(explicitOverrides, baseSnap)
	editDefconfig := filepath.Join(workDir, "edited.defconfig")
	if err := os.WriteFile(editDefconfig, []byte(baseText+"\n"+overrideText), 0o644); err != nil {
		return nil, errors.Wrap(err, "write buildroot edited defconfig")
	}

	// Resolve and introspect the edited Buildroot .config.
	editOutDir := filepath.Join(workDir, "edited-out")
	editCfgPath, editCfgBytes, err := resolveBuildrootDefconfig(ctx, tools, brDir, editOutDir, editDefconfig, req.BuildrootExternalDirs, hostEnv)
	if err != nil {
		return nil, err
	}
	editSnap, err := inspectBuildrootConfig(ctx, tools, brDir, editOutDir, editCfgPath, req, hostEnv)
	if err != nil {
		return nil, err
	}

	// Construct the minimal override fragment omitting incidental defaults and transitive selects.
	baseMap := parseDotConfig(req.Domain, string(baseCfgBytes))
	editMap := parseDotConfig(req.Domain, string(editCfgBytes))
	minimalFragment := buildMinimalFragment(explicitOverrides, baseMap, editMap, editSnap)

	// Run clean-room round-trip regeneration from clean baseline plus minimal fragment alone.
	rtOutDir := filepath.Join(workDir, "roundtrip-out")
	if err := os.RemoveAll(rtOutDir); err != nil {
		return nil, errors.Wrap(err, "clean buildroot roundtrip dir")
	}
	rtDefconfig := filepath.Join(workDir, "roundtrip.defconfig")
	if err := os.WriteFile(rtDefconfig, []byte(baseText+"\n"+minimalFragment), 0o644); err != nil {
		return nil, errors.Wrap(err, "write buildroot roundtrip defconfig")
	}
	_, rtCfgBytes, err := resolveBuildrootDefconfig(ctx, tools, brDir, rtOutDir, rtDefconfig, req.BuildrootExternalDirs, hostEnv)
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

// deterministicSkiffWorkspacePaths returns deterministic SkiffOS final-config
// and ccache string paths for req independent of ScratchDir. These paths are
// written only as Kconfig string values into outDir/.config (never created or
// written inside SourceRoot), keeping .config SHA-256 digests invariant across
// separate private MkdirTemp roots.
func deterministicSkiffWorkspacePaths(req *os_kconfig.EvaluateRequest) (string, string) {
	// Resolve workspace name and absolute SourceRoot when present.
	wsName := strings.TrimSpace(req.WorkspaceName)
	if wsName == "" {
		wsName = "default"
	}
	baseRoot := strings.TrimSpace(req.SourceRoot)
	if baseRoot != "" {
		if abs, err := filepath.Abs(baseRoot); err == nil {
			baseRoot = abs
		}
	}
	return filepath.Join(baseRoot, "workspaces", ".config_"+wsName),
		filepath.Join(baseRoot, "workspaces", ".ccache", wsName)
}

// buildBuildrootBaselineText merges Buildroot layer fragments with SkiffOS
// REPLACEME_* substitutions and appends deterministic workspace ccache and
// cflags settings matching SkiffOS scripts/build_configs.sh.
func buildBuildrootBaselineText(req *os_kconfig.EvaluateRequest) (*layerMergeResult, string) {
	// Derive deterministic SkiffOS workspace config/ccache string paths independent of ScratchDir.
	finalConfigDir, ccacheDir := deterministicSkiffWorkspacePaths(req)
	meta := buildSkiffSubstitutions(req, finalConfigDir)
	merged := mergeLayerFragmentsWithMeta(req.Domain, req.Layers, req.SourceRoot, meta)

	// Append deterministic BR2_CCACHE_DIR and SkiffOS cflags BR2_TARGET_OPTIMIZATION.
	var sb strings.Builder
	sb.WriteString(merged.MergedText)
	if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteString("BR2_CCACHE_DIR=")
	sb.WriteString(strconv.Quote(ccacheDir))
	sb.WriteByte('\n')
	if req.TargetOptimization != "" {
		sb.WriteString("BR2_TARGET_OPTIMIZATION=")
		sb.WriteString(strconv.Quote(req.TargetOptimization))
		sb.WriteByte('\n')
	}
	return merged, sb.String()
}

// locateBuildrootDir locates a read-only Buildroot root containing Config.in
// and support/kconfig/Makefile under sourceRoot.
func locateBuildrootDir(sourceRoot, toolDir string) (string, error) {
	// Require a non-empty source root path.
	if strings.TrimSpace(sourceRoot) == "" {
		return "", errors.Wrap(os_kconfig.ErrMissingSource, "source root is empty")
	}

	// Check <SourceRoot>/buildroot first, then <SourceRoot> directly.
	candidates := []string{
		filepath.Join(sourceRoot, "buildroot"),
		sourceRoot,
	}

	// Only detached layers may use the tool root. Never mask a broken checkout.
	if toolDir != "" {
		_, nestedErr := os.Lstat(candidates[0])
		_, directErr := os.Lstat(filepath.Join(sourceRoot, "Config.in"))
		if os.IsNotExist(nestedErr) && os.IsNotExist(directErr) {
			candidates = append(candidates, toolDir)
		}
	}
	for _, dir := range candidates {
		makefile := filepath.Join(dir, "support", "kconfig", "Makefile")
		configIn := filepath.Join(dir, "Config.in")
		if _, err := os.Stat(makefile); err != nil {
			continue
		}
		if _, err := os.Stat(configIn); err != nil {
			continue
		}
		return dir, nil
	}
	return "", errors.Wrapf(os_kconfig.ErrMissingSource, "buildroot tree not found under %s", sourceRoot)
}

// ensureBuildrootTools compiles Buildroot conf and kconfig_inspect inside
// ScratchDir/tools/buildroot-kconfig, reusing cached binaries when present.
func ensureBuildrootTools(
	ctx context.Context,
	cc string,
	brDir string,
	scratchDir string,
) (*buildrootTools, error) {
	// Reuse cached binaries when both conf and kconfig_inspect already exist.
	toolDir := filepath.Join(scratchDir, "tools", "buildroot-kconfig")
	confBin := filepath.Join(toolDir, "conf")
	inspectBin := filepath.Join(toolDir, "kconfig_inspect")
	if isExecutableFile(confBin) && isExecutableFile(inspectBin) {
		return &buildrootTools{
			ConfBin:    confBin,
			InspectBin: inspectBin,
		}, nil
	}

	// Copy support/kconfig into an isolated scratch build directory so brDir stays untouched.
	srcDir := filepath.Join(toolDir, "src")
	if err := os.RemoveAll(srcDir); err != nil {
		return nil, errors.Wrap(err, "clean buildroot kconfig scratch dir")
	}
	if err := copyDirReadOnly(filepath.Join(brDir, "support", "kconfig"), srcDir); err != nil {
		return nil, errors.Wrap(err, "copy buildroot support/kconfig")
	}

	// Build Buildroot's conf tool and shared kconfig object files inside srcDir.
	makeEnv := append(os.Environ(), "HOSTCC="+cc, "CC="+cc)
	if _, err := runNativeCommand(ctx, srcDir, makeEnv, "make", "-f", "Makefile.br", "HOSTCC="+cc, "CC="+cc, "conf"); err != nil {
		return nil, errors.Wrap(os_kconfig.ErrNativeToolUnavailable, err.Error())
	}

	// Compile and link the embedded kconfig_inspect.c against Buildroot's kconfig objects.
	if err := buildBuildrootInspectBinary(ctx, cc, srcDir, inspectBin); err != nil {
		return nil, err
	}
	if err := copyExecutableFile(filepath.Join(srcDir, "conf"), confBin); err != nil {
		return nil, errors.Wrap(err, "install cached buildroot conf")
	}

	return &buildrootTools{
		ConfBin:    confBin,
		InspectBin: inspectBin,
	}, nil
}

// buildBuildrootInspectBinary compiles kconfig_inspect.c against Buildroot's
// scratch-built kconfig objects and writes the linked binary to inspectBin.
func buildBuildrootInspectBinary(
	ctx context.Context,
	cc string,
	srcDir string,
	inspectBin string,
) error {
	// Write embedded kconfig_inspect.c into the scratch build directory.
	inspectSrc := filepath.Join(srcDir, "kconfig_inspect.c")
	inspectObj := filepath.Join(srcDir, "kconfig_inspect.o")
	if err := os.WriteFile(inspectSrc, kconfigInspectSource, 0o644); err != nil {
		return errors.Wrap(err, "write kconfig_inspect.c")
	}

	// Compile kconfig_inspect.o with Buildroot header compatibility flags.
	compileArgs := []string{"-O2", "-DBUILDROOT_KCONFIG", `-DCONFIG_=""`, "-I" + srcDir}
	compileArgs = append(compileArgs, detectKconfigCFlags([]string{srcDir})...)
	compileArgs = append(compileArgs, "-c", inspectSrc, "-o", inspectObj)
	if _, err := runNativeCommand(ctx, srcDir, os.Environ(), cc, compileArgs...); err != nil {
		return errors.Wrap(os_kconfig.ErrNativeToolUnavailable, err.Error())
	}

	// Link kconfig_inspect against all Buildroot kconfig objects except main entrypoints.
	objs, err := collectKconfigObjects(srcDir)
	if err != nil {
		return err
	}
	linkArgs := append([]string{"-o", inspectBin, inspectObj}, objs...)
	if _, err := runNativeCommand(ctx, srcDir, os.Environ(), cc, linkArgs...); err != nil {
		return errors.Wrap(os_kconfig.ErrNativeToolUnavailable, err.Error())
	}
	return nil
}

// resolveBuildrootDefconfig resolves defconfigPath against brDir/Config.in into
// outDir/.config using the cached Buildroot conf tool.
func resolveBuildrootDefconfig(
	ctx context.Context,
	tools *buildrootTools,
	brDir string,
	outDir string,
	defconfigPath string,
	externalDirs []string,
	hostEnv buildrootHostEnv,
) (string, []byte, error) {
	// Prepare the isolated output directory and BR2_EXTERNAL generated includes.
	validExtDirs := filterValidBuildrootExternalDirs(externalDirs)
	if err := prepareBuildrootOutDir(ctx, brDir, outDir, validExtDirs); err != nil {
		return "", nil, err
	}

	// Run Buildroot's native conf --defconfig to materialize outDir/.config.
	outCfg := filepath.Join(outDir, ".config")
	env := buildrootKconfigEnv(brDir, outDir, outCfg, defconfigPath, validExtDirs, hostEnv)
	if _, err := runNativeCommand(ctx, brDir, env, tools.ConfBin, "--defconfig="+defconfigPath, "Config.in"); err != nil {
		return "", nil, errors.Wrap(err, "resolve buildroot defconfig")
	}

	// Read the resolved .config bytes for digesting and parsing.
	cfgBytes, err := os.ReadFile(outCfg)
	if err != nil {
		return "", nil, errors.Wrap(err, "read resolved buildroot .config")
	}
	return outCfg, cfgBytes, nil
}

// inspectBuildrootConfig runs kconfig_inspect on configPath and parses the
// resulting Buildroot Kconfig catalog snapshot.
func inspectBuildrootConfig(
	ctx context.Context,
	tools *buildrootTools,
	brDir string,
	outDir string,
	configPath string,
	req *os_kconfig.EvaluateRequest,
	hostEnv buildrootHostEnv,
) (*inspectedSnapshot, error) {
	// Execute kconfig_inspect against Config.in and the resolved .config.
	validExtDirs := filterValidBuildrootExternalDirs(req.BuildrootExternalDirs)
	env := buildrootKconfigEnv(brDir, outDir, configPath, "", validExtDirs, hostEnv)
	out, err := runNativeCommand(ctx, brDir, env, tools.InspectBin, "Config.in", configPath)
	if err != nil {
		return nil, errors.Wrap(err, "run buildroot kconfig_inspect")
	}
	return parseInspectJSON(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, req.SourcePin, out)
}

// filterValidBuildrootExternalDirs returns external directories that satisfy
// Buildroot's br2-external contract (external.mk, external.desc, and Config.in).
func filterValidBuildrootExternalDirs(dirs []string) []string {
	var valid []string
	for _, dir := range dirs {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			continue
		}
		if hasFile(filepath.Join(trimmed, "external.mk")) &&
			hasFile(filepath.Join(trimmed, "external.desc")) &&
			hasFile(filepath.Join(trimmed, "Config.in")) {
			valid = append(valid, trimmed)
		}
	}
	return valid
}

// hasFile reports whether path exists as a non-directory file.
func hasFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// prepareBuildrootOutDir creates outDir and generates Buildroot's .br2-external.in
// files strictly inside outDir without modifying brDir.
func prepareBuildrootOutDir(
	ctx context.Context,
	brDir string,
	outDir string,
	externalDirs []string,
) error {
	// Ensure the isolated output directory exists.
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return errors.Wrap(err, "create buildroot out dir")
	}

	// Invoke Buildroot's br2-external helper when present to generate external includes.
	extScript := filepath.Join(brDir, "support", "scripts", "br2-external")
	if info, err := os.Stat(extScript); err == nil && !info.IsDir() {
		args := []string{extScript, "-d", outDir}
		for _, dir := range externalDirs {
			if strings.TrimSpace(dir) != "" {
				args = append(args, dir)
			}
		}
		if _, err := runNativeCommand(ctx, brDir, os.Environ(), "bash", args...); err != nil {
			return errors.Wrap(err, "generate buildroot br2-external includes")
		}
		khsScript := filepath.Join(brDir, "support", "scripts", "kernel-headers-series")
		if kinfo, kerr := os.Stat(khsScript); kerr == nil && !kinfo.IsDir() {
			khsArgs := []string{
				khsScript,
				filepath.Join(brDir, "toolchain", "Config.in"),
				filepath.Join(outDir, ".br2-kernel-source.mk"),
				filepath.Join(outDir, ".br2-kernel-headers-series.in"),
			}
			if _, krunErr := runNativeCommand(ctx, brDir, os.Environ(), "bash", khsArgs...); krunErr != nil {
				return errors.Wrap(krunErr, "generate buildroot kernel headers series")
			}
		}
		return nil
	}

	// Ensure empty fallback .br2-external.in files exist for minimal synthetic trees.
	fallbacks := []string{
		".br2-external.in",
		".br2-external.in.paths",
		".br2-external.in.menus",
		".br2-external.in.toolchains",
		".br2-external.in.kernel",
		".br2-external.in.linux",
		".br2-external.in.init",
		".br2-external.in.fs",
		".br2-external.in.boot",
		".br2-external.in.package",
	}
	for _, name := range fallbacks {
		p := filepath.Join(outDir, name)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			if writeErr := os.WriteFile(p, nil, 0o644); writeErr != nil {
				return errors.Wrap(writeErr, "write fallback br2-external file")
			}
		}
	}
	return nil
}

// buildrootKconfigEnv constructs the environment for Buildroot conf and
// kconfig_inspect so all generated files stay inside outDir and Kconfig sees
// the exact HOSTARCH, HOST_GCC_VERSION, BR2_VERSION_FULL, and BR2_EXTERNAL
// variables that Buildroot's Makefile exports.
func buildrootKconfigEnv(
	brDir string,
	outDir string,
	configPath string,
	defconfigPath string,
	externalDirs []string,
	hostEnv buildrootHostEnv,
) []string {
	// Filter any ambient Kconfig variables before appending isolated Buildroot paths.
	env := make([]string, 0, len(os.Environ())+24)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "BR2_") || strings.HasPrefix(kv, "KCONFIG_") ||
			strings.HasPrefix(kv, "CONFIG_=") || strings.HasPrefix(kv, "HOSTARCH=") ||
			strings.HasPrefix(kv, "HOST_GCC_VERSION=") {
			continue
		}
		env = append(env, kv)
	}

	// Populate isolated Buildroot Kconfig variables matching buildroot/Makefile.
	env = append(env,
		"CONFIG_=",
		"BR2_CONFIG="+configPath,
		"KCONFIG_CONFIG="+configPath,
		"KCONFIG_AUTOCONFIG="+filepath.Join(outDir, "auto.conf"),
		"KCONFIG_AUTOHEADER="+filepath.Join(outDir, "autoconf.h"),
		"KCONFIG_TRISTATE="+filepath.Join(outDir, "tristate.conf"),
		"srctree="+brDir,
		"TOPDIR="+brDir,
		"BASE_DIR="+outDir,
		"BUILD_DIR="+filepath.Join(outDir, "build"),
		"HOST_DIR="+filepath.Join(outDir, "host"),
		"TARGET_DIR="+filepath.Join(outDir, "target"),
		"STAGING_DIR="+filepath.Join(outDir, "staging"),
		"BINARIES_DIR="+filepath.Join(outDir, "images"),
		"HOSTARCH="+hostEnv.HostArch,
		"HOST_GCC_VERSION="+hostEnv.HostGCCVersion,
		"BR2_VERSION_FULL="+hostEnv.VersionFull,
		"SKIP_LEGACY=",
		"KCONFIG_NOTIMESTAMP=1",
		"BR2_DEFCONFIG=$(CONFIG_DIR)/defconfig",
		"BR2_EXTERNAL="+strings.Join(externalDirs, ":"),
	)

	// Export any BR2_EXTERNAL_<NAME>_* variables generated in outDir/.br2-external.mk.
	env = append(env, parseBr2ExternalExports(filepath.Join(outDir, ".br2-external.mk"))...)
	return env
}

// probeBuildrootHostEnv detects HOSTARCH, clamped HOST_GCC_VERSION, and
// BR2_VERSION_FULL from cc and the read-only Buildroot tree, matching
// buildroot/Makefile.
func probeBuildrootHostEnv(ctx context.Context, cc string, brDir string) buildrootHostEnv {
	return buildrootHostEnv{
		HostArch:       detectBuildrootHostArch(ctx, cc),
		HostGCCVersion: detectBuildrootHostGCCVersion(ctx, cc, brDir),
		VersionFull:    detectBuildrootVersionFull(ctx, brDir),
	}
}

// detectBuildrootHostArch determines HOSTARCH from "<cc> -v" Target tuple
// following buildroot/Makefile, with a runtime.GOARCH fallback.
func detectBuildrootHostArch(ctx context.Context, cc string) string {
	cmd := exec.CommandContext(ctx, cc, "-v")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	if out, err := cmd.CombinedOutput(); err == nil {
		if arch := parseHostArchFromCompilerVerbose(string(out)); arch != "" {
			return arch
		}
	}
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	case "386":
		return "x86"
	default:
		return runtime.GOARCH
	}
}

// parseHostArchFromCompilerVerbose parses the normalized Buildroot HOSTARCH
// from gcc/clang "-v" output, matching buildroot/Makefile:357-367.
func parseHostArchFromCompilerVerbose(verbose string) string {
	for line := range strings.Lines(verbose) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Target:")
		if !ok {
			continue
		}
		tuple := strings.TrimSpace(rest)
		arch, _, _ := strings.Cut(tuple, "-")
		return normalizeBuildrootHostArch(arch)
	}
	return ""
}

// normalizeBuildrootHostArch applies Buildroot's exact HOSTARCH sed rules.
func normalizeBuildrootHostArch(arch string) string {
	switch {
	case len(arch) == 4 && arch[0] == 'i' && strings.HasSuffix(arch, "86"):
		return "x86"
	case arch == "sun4u":
		return "sparc64"
	case strings.HasPrefix(arch, "arm") || arch == "sa110":
		return "arm"
	case arch == "ppc64":
		return "powerpc64"
	case arch == "ppc" || arch == "macppc":
		return "powerpc"
	case strings.HasPrefix(arch, "sh"):
		return "sh"
	default:
		return arch
	}
}

// detectBuildrootHostGCCVersion determines HOST_GCC_VERSION from "<cc> --version"
// clamped to HOSTCC_MAX_VERSION from brDir/Makefile, matching buildroot/Makefile:371-381.
func detectBuildrootHostGCCVersion(ctx context.Context, cc string, brDir string) string {
	// Probe host compiler version and clamp to Buildroot's HOSTCC_MAX_VERSION.
	maxVer := readBuildrootHostCCMaxVersion(brDir)
	cmd := exec.CommandContext(ctx, cc, "--version")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	if out, err := cmd.CombinedOutput(); err == nil {
		if ver := parseAndClampHostGCCVersion(string(out), maxVer); ver != "" {
			return ver
		}
	}
	return strconv.Itoa(maxVer)
}

// readBuildrootHostCCMaxVersion parses HOSTCC_MAX_VERSION from brDir/Makefile,
// defaulting to 15 when not declared.
func readBuildrootHostCCMaxVersion(brDir string) int {
	raw, err := os.ReadFile(filepath.Join(brDir, "Makefile"))
	if err != nil {
		return 15
	}
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "HOSTCC_MAX_VERSION"); ok {
			rest = strings.TrimSpace(rest)
			rest = strings.TrimLeft(rest, ":?=")
			if n, convErr := strconv.Atoi(strings.TrimSpace(rest)); convErr == nil && n > 0 {
				return n
			}
		}
	}
	return 15
}

// parseAndClampHostGCCVersion extracts major.minor.patch from compiler version
// output, clamps major to maxVer, and formats as Buildroot's HOST_GCC_VERSION
// ("4 <minor>" for GCC 4.x, or "<major>" for GCC >= 5).
func parseAndClampHostGCCVersion(versionOutput string, maxVer int) string {
	for line := range strings.Lines(versionOutput) {
		for field := range strings.FieldsSeq(line) {
			trimmed := strings.Trim(field, "(),;")
			parts := strings.Split(trimmed, ".")
			if len(parts) < 3 {
				continue
			}
			major, err1 := strconv.Atoi(parts[0])
			minor, err2 := strconv.Atoi(parts[1])
			_, err3 := strconv.Atoi(parts[2])
			if err1 != nil || err2 != nil || err3 != nil || major <= 0 {
				continue
			}
			if maxVer > 0 && major > maxVer {
				return strconv.Itoa(maxVer)
			}
			if major == 4 {
				return "4 " + strconv.Itoa(minor)
			}
			return strconv.Itoa(major)
		}
	}
	return ""
}

// detectBuildrootVersionFull computes BR2_VERSION_FULL matching buildroot/Makefile:95-122.
func detectBuildrootVersionFull(ctx context.Context, brDir string) string {
	// Run read-only support/scripts/setlocalversion when present.
	script := filepath.Join(brDir, "support", "scripts", "setlocalversion")
	if hasFile(script) {
		if out, err := runNativeCommand(ctx, brDir, os.Environ(), script); err == nil {
			if ver := strings.TrimSpace(string(out)); ver != "" {
				return ver
			}
		}
	}

	// Fall back to BR2_VERSION declared in brDir/Makefile.
	raw, err := os.ReadFile(filepath.Join(brDir, "Makefile"))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimPrefix(trimmed, "export ")
		if rest, ok := strings.CutPrefix(trimmed, "BR2_VERSION"); ok {
			rest = strings.TrimSpace(rest)
			if strings.HasPrefix(rest, ":=") || strings.HasPrefix(rest, "=") {
				rest = strings.TrimLeft(rest, ":=")
				if ver := strings.TrimSpace(rest); ver != "" {
					return ver
				}
			}
		}
	}
	return ""
}

// parseBr2ExternalExports parses "export BR2_EXTERNAL_* = <val>" lines from
// outDir/.br2-external.mk into KEY=VALUE environment entries.
func parseBr2ExternalExports(mkPath string) []string {
	// Read the generated .br2-external.mk file and extract exported BR2_EXTERNAL_* entries.
	raw, err := os.ReadFile(mkPath)
	if err != nil {
		return nil
	}
	var out []string
	for line := range strings.Lines(string(raw)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "export ")
		if !ok || !strings.HasPrefix(rest, "BR2_EXTERNAL_") {
			continue
		}
		k, v, hasEq := strings.Cut(rest, "=")
		if !hasEq {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key != "" && val != "" {
			out = append(out, key+"="+val)
		}
	}
	return out
}

// copyDirReadOnly recursively copies a read-only directory tree into dstDir.
func copyDirReadOnly(srcDir string, dstDir string) error {
	// Create the destination directory and read source entries without following symlinks.
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}

	// Copy each subdirectory, symlink, or regular file into dstDir.
	for _, entry := range entries {
		srcPath := filepath.Join(srcDir, entry.Name())
		dstPath := filepath.Join(dstDir, entry.Name())
		if entry.IsDir() {
			if err := copyDirReadOnly(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(srcPath)
			if err != nil {
				return err
			}
			if err := os.Symlink(linkTarget, dstPath); err != nil {
				return err
			}
			continue
		}
		if err := copyFileBytes(srcPath, dstPath, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// copyExecutableFile copies srcPath to dstPath with executable permissions.
func copyExecutableFile(srcPath string, dstPath string) error {
	return copyFileBytes(srcPath, dstPath, 0o755)
}

// copyFileBytes copies a single regular file from srcPath to dstPath with perm.
func copyFileBytes(srcPath string, dstPath string, perm fs.FileMode) error {
	// Open the read-only source file.
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	// Create parent directories and copy bytes into the destination file.
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
