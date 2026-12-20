package os_kconfig_native

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pkg/errors"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// buildrootKernelFixupKind classifies one Buildroot KCONFIG_*_OPT kernel fixup.
type buildrootKernelFixupKind uint8

const (
	// fixupEnable mirrors Buildroot KCONFIG_ENABLE_OPT: sets =y unless already =m or =y.
	fixupEnable buildrootKernelFixupKind = iota + 1
	// fixupDisable mirrors Buildroot KCONFIG_DISABLE_OPT: forces "# OPT is not set".
	fixupDisable
	// fixupSet mirrors Buildroot KCONFIG_SET_OPT: forces "OPT=VALUE".
	fixupSet
)

// buildrootKernelFixup holds one parsed Buildroot linux.mk or package kernel
// config fixup together with its originating Buildroot source path.
type buildrootKernelFixup struct {
	// Kind selects enable, disable, or set semantics.
	Kind buildrootKernelFixupKind
	// Symbol is the canonical CONFIG_* Linux symbol name.
	Symbol string
	// Value is "y" for enable, "n" for disable, or the literal value for set.
	Value string
	// Source identifies the Buildroot rule (for example, "buildroot/linux/linux.mk"
	// or "buildroot/package/systemd").
	Source string
}

// buildrootKernelPlan holds Buildroot-derived Linux target architecture,
// expected cross-compiler triple, host-pahole requirement, and ordered late
// LINUX_KCONFIG_FIXUP_CMDS operations with per-package provenance.
type buildrootKernelPlan struct {
	// KernelArch is Buildroot's KERNEL_ARCH (for example, "x86_64").
	KernelArch string
	// GnuTargetName is Buildroot's GNU_TARGET_NAME (for example, "x86_64-buildroot-linux-gnu").
	GnuTargetName string
	// NeedsHostPahole reports whether BR2_LINUX_KERNEL_NEEDS_HOST_PAHOLE=y.
	NeedsHostPahole bool
	// Fixups lists every late Buildroot kernel fixup in execution order.
	Fixups []buildrootKernelFixup
}

// pinnedLinuxToolchain describes either a validated pinned Buildroot cross-toolchain
// (Preview == false, final board parity) or an explicit host-compiler preview
// (Preview == true, never final board parity).
type pinnedLinuxToolchain struct {
	// Preview is true when no pinned Buildroot host/ sysroot is configured.
	Preview bool
	// GnuTargetName is the Buildroot GNU_TARGET_NAME target triple when known.
	GnuTargetName string
	// HostBinDir is the validated read-only <BuildrootHostDir>/bin directory in final mode.
	HostBinDir string
	// CrossCompile is the validated <HostBinDir>/<GNU_TARGET_NAME>- prefix in final mode.
	CrossCompile string
	// CC is the target compiler executable (cross gcc in final mode, hostCC in preview).
	CC string
	// LD is the target linker executable (cross ld in final mode, "ld" in preview).
	LD string
	// AS is the target assembler executable (cross as in final mode, "as" in preview).
	AS string
	// Pahole is the validated <HostBinDir>/pahole path in final mode when needed.
	Pahole string
	// NeedsPahole records whether Buildroot requires host-pahole (BR2_LINUX_KERNEL_NEEDS_HOST_PAHOLE=y).
	NeedsPahole bool
	// CCVersionText holds the first line of "<CC> --version" exported as CC_VERSION_TEXT to Kconfig.
	CCVersionText string
	// PaholeVersionNum holds Linux's 3-digit PAHOLE_VERSION (for example, "131" for v1.31, or "0").
	PaholeVersionNum string
	// PinDigest is a deterministic SHA-256 fingerprint of mode, toolchain versions, and fixups.
	PinDigest string
	// PreviewReason explains why final board parity was not achieved in preview mode.
	PreviewReason string
}

var (
	// fixupEnableRe matches Buildroot KCONFIG_ENABLE_OPT expansion in printvars.
	fixupEnableRe = regexp.MustCompile(`if ! grep -q '\^(CONFIG_[A-Za-z0-9_]+)=\[my\]'.*echo '(CONFIG_[A-Za-z0-9_]+)=y'`)
	// fixupDisableRe matches Buildroot KCONFIG_DISABLE_OPT expansion in printvars.
	fixupDisableRe = regexp.MustCompile(`echo '# (CONFIG_[A-Za-z0-9_]+) is not set'`)
	// fixupSetRe matches Buildroot KCONFIG_SET_OPT expansion in printvars.
	fixupSetRe = regexp.MustCompile(`echo '(CONFIG_[A-Za-z0-9_]+)=([^']*)'`)
	// printvarsKeyRe matches top-level KEY=... lines emitted by Buildroot make printvars.
	printvarsKeyRe = regexp.MustCompile(`^([A-Z0-9_]+)=(.*)$`)
	// gnuTargetNameRe strictly validates Buildroot GNU_TARGET_NAME triples.
	gnuTargetNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// resolveBuildrootKernelPlan inspects the pinned read-only Buildroot tree and
// resolved Buildroot .config inside an isolated scratch directory to extract
// Buildroot's native linux.mk and package LINUX_KCONFIG_FIXUP_CMDS without
// executing any package shell recipes.
func resolveBuildrootKernelPlan(
	ctx context.Context,
	cc string,
	req *os_kconfig.EvaluateRequest,
) (*buildrootKernelPlan, error) {
	// Skip Buildroot fixup extraction when SourceRoot does not contain a Buildroot tree.
	brDir, err := locateBuildrootDir(req.SourceRoot, req.ToolBuildrootDir)
	if err != nil {
		if strings.TrimSpace(req.BuildrootHostDir) != "" {
			return nil, errors.Wrap(os_kconfig.ErrMissingSource, "buildroot_host_dir requires a Buildroot tree under source_root")
		}
		return nil, nil
	}

	// Obtain resolved Buildroot .config bytes from req, prior scratch run, or baseline resolve.
	brCfgBytes, err := loadOrResolveBuildrootConfigForLinux(ctx, cc, brDir, req)
	if err != nil {
		return nil, err
	}
	if len(brCfgBytes) == 0 {
		return nil, nil
	}
	brCfg := parseDotConfig(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, string(brCfgBytes))

	// Materialize an isolated scratch output directory for read-only make printvars.
	planOutDir := filepath.Join(req.ScratchDir, "linux", "br-fixups")
	validExtDirs := filterValidBuildrootExternalDirs(req.BuildrootExternalDirs)
	if err := prepareBuildrootOutDir(ctx, brDir, planOutDir, validExtDirs); err != nil {
		return nil, err
	}

	// Resolve Forge input paths only inside the private make query.
	queryConfig := kernelPlanConfig(brCfgBytes, req.SourceRoot)
	if err := os.WriteFile(filepath.Join(planOutDir, ".config"), queryConfig, 0o644); err != nil {
		return nil, errors.Wrap(err, "write scratch buildroot .config for kernel fixups")
	}

	// Query Buildroot's Makefile read-only for KERNEL_ARCH, GNU_TARGET_NAME,
	// PACKAGES, LINUX_KCONFIG_FIXUP_CMDS, and per-package *_LINUX_CONFIG_FIXUPS.
	args := []string{
		"-s",
		"-C", brDir,
		"O=" + planOutDir,
		// Buildroot creates DL_DIR even for printvars. Keep it off the read-only tool tree.
		"BR2_DL_DIR=" + filepath.Join(planOutDir, "dl"),
		"BR2_EXTERNAL=" + strings.Join(validExtDirs, ":"),
		"printvars",
		"VARS=KERNEL_ARCH GNU_TARGET_NAME PACKAGES LINUX_KCONFIG_FIXUP_CMDS PACKAGES_LINUX_CONFIG_FIXUPS %_LINUX_CONFIG_FIXUPS",
	}
	out, err := runNativeCommand(ctx, brDir, os.Environ(), "make", args...)
	if err != nil {
		return nil, errors.Wrap(err, "query buildroot linux.mk fixups via printvars")
	}
	vars := parsePrintvarsOutput(string(out))
	return parseBuildrootKernelPlanFromPrintvars(vars, brCfg), nil
}

// kernelPlanConfig maps Forge's SkiffOS mount to the same read-only input
// in the evaluator. Keep the original configuration and its digest intact.
func kernelPlanConfig(config []byte, sourceRoot string) []byte {
	// Only sandbox mount paths are stable and safe to embed in Make syntax.
	if sourceRoot != "/tmp/kconfig/src" {
		return config
	}
	lines := strings.Split(string(config), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "BR2_GLOBAL_PATCH_DIR=") {
			lines[i] = strings.ReplaceAll(line, "/tmp/in/skiffos/", sourceRoot+"/")
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

// loadOrResolveBuildrootConfigForLinux obtains resolved Buildroot .config bytes
// from req.BuildrootConfig, an existing Buildroot run in req.ScratchDir, or by
// resolving req.BuildrootLayers cleanly inside req.ScratchDir.
func loadOrResolveBuildrootConfigForLinux(
	ctx context.Context,
	cc string,
	brDir string,
	req *os_kconfig.EvaluateRequest,
) ([]byte, error) {
	// Prefer explicit pre-resolved Buildroot .config bytes when provided.
	if len(req.BuildrootConfig) > 0 {
		return req.BuildrootConfig, nil
	}

	// Reuse edited or baseline Buildroot .config produced earlier in the same ScratchDir.
	for _, candidate := range []string{
		filepath.Join(req.ScratchDir, "buildroot", "edited-out", ".config"),
		filepath.Join(req.ScratchDir, "buildroot", "baseline-out", ".config"),
	} {
		if data, err := os.ReadFile(candidate); err == nil && len(data) > 0 {
			return data, nil
		}
	}

	// Resolve Buildroot baseline when BuildrootLayers were supplied for standalone Linux queries.
	if len(req.BuildrootLayers) == 0 {
		return nil, nil
	}
	tools, err := ensureBuildrootTools(ctx, cc, brDir, req.ScratchDir)
	if err != nil {
		return nil, err
	}
	brReq := &os_kconfig.EvaluateRequest{
		Domain:                os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot:            req.SourceRoot,
		ScratchDir:            req.ScratchDir,
		WorkspaceName:         req.WorkspaceName,
		Layers:                req.BuildrootLayers,
		BuildrootExternalDirs: req.BuildrootExternalDirs,
		BuildrootPatchesDirs:  req.BuildrootPatchesDirs,
		KernelPatchesDirs:     req.KernelPatchesDirs,
		UbootPatchesDirs:      req.UbootPatchesDirs,
		RootOverlayDirs:       req.RootOverlayDirs,
		TargetOptimization:    req.TargetOptimization,
		SkiffVersion:          req.SkiffVersion,
		SkiffVersionCommit:    req.SkiffVersionCommit,
	}

	// Materialize baseline.defconfig and resolve Buildroot .config inside req.ScratchDir.
	workDir := filepath.Join(req.ScratchDir, "buildroot")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create buildroot scratch dir for linux fixups")
	}
	_, baseText := buildBuildrootBaselineText(brReq)
	baseDefconfig := filepath.Join(workDir, "baseline.defconfig")
	if err := os.WriteFile(baseDefconfig, []byte(baseText), 0o644); err != nil {
		return nil, errors.Wrap(err, "write buildroot baseline defconfig for linux fixups")
	}
	hostEnv := probeBuildrootHostEnv(ctx, cc, brDir)
	_, cfgBytes, err := resolveBuildrootDefconfig(
		ctx,
		tools,
		brDir,
		filepath.Join(workDir, "baseline-out"),
		baseDefconfig,
		req.BuildrootExternalDirs,
		hostEnv,
	)
	return cfgBytes, err
}

// parsePrintvarsOutput parses multi-line KEY=VALUE output from Buildroot's
// "make -s printvars" target into a map keyed by Make variable name.
func parsePrintvarsOutput(raw string) map[string]string {
	// Split lines whenever column 0 begins with an uppercase Make variable assignment.
	vars := make(map[string]string)
	currentKey := ""
	var currentVal strings.Builder
	flush := func() {
		if currentKey != "" {
			vars[currentKey] = currentVal.String()
		}
	}
	for line := range strings.Lines(raw) {
		trimmedRight := strings.TrimRight(line, "\r\n")
		if m := printvarsKeyRe.FindStringSubmatch(trimmedRight); len(m) == 3 {
			flush()
			currentKey = m[1]
			currentVal.Reset()
			currentVal.WriteString(m[2])
			continue
		}
		if currentKey != "" {
			currentVal.WriteByte('\n')
			currentVal.WriteString(trimmedRight)
		}
	}
	flush()
	return vars
}

// parseBuildrootKernelPlanFromPrintvars constructs a buildrootKernelPlan with
// exact per-package provenance from parsed Buildroot printvars output.
func parseBuildrootKernelPlanFromPrintvars(
	vars map[string]string,
	brCfg map[string]string,
) *buildrootKernelPlan {
	// Parse total LINUX_KCONFIG_FIXUP_CMDS and package-level PACKAGES_LINUX_CONFIG_FIXUPS.
	allFixups := parseKconfigFixupOps(vars["LINUX_KCONFIG_FIXUP_CMDS"], "buildroot/linux/linux.mk")
	pkgFixups := parseKconfigFixupOps(vars["PACKAGES_LINUX_CONFIG_FIXUPS"], "buildroot/packages")

	// Build exact per-package fixup provenance from enabled PACKAGES.
	var attributedPkg []buildrootKernelFixup
	for pkg := range strings.FieldsSeq(vars["PACKAGES"]) {
		varName := strings.ToUpper(strings.ReplaceAll(pkg, "-", "_")) + "_LINUX_CONFIG_FIXUPS"
		if raw := vars[varName]; strings.TrimSpace(raw) != "" {
			attributedPkg = append(attributedPkg, parseKconfigFixupOps(raw, "buildroot/package/"+pkg)...)
		}
	}

	// Attribute core linux.mk fixups and package fixups in exact execution order.
	finalFixups := attributeKernelFixups(allFixups, pkgFixups, attributedPkg)
	return &buildrootKernelPlan{
		KernelArch:      strings.TrimSpace(vars["KERNEL_ARCH"]),
		GnuTargetName:   strings.TrimSpace(vars["GNU_TARGET_NAME"]),
		NeedsHostPahole: brCfg["BR2_LINUX_KERNEL_NEEDS_HOST_PAHOLE"] == "y",
		Fixups:          finalFixups,
	}
}

// attributeKernelFixups merges core linux.mk fixups with package-attributed
// fixups while preserving Buildroot's exact execution order.
func attributeKernelFixups(
	allFixups []buildrootKernelFixup,
	pkgFixups []buildrootKernelFixup,
	attributedPkg []buildrootKernelFixup,
) []buildrootKernelFixup {
	// When the tail of allFixups matches pkgFixups, split core vs package fixups cleanly.
	coreCount := len(allFixups)
	if len(pkgFixups) > 0 && len(allFixups) >= len(pkgFixups) {
		offset := len(allFixups) - len(pkgFixups)
		tailMatches := true
		for i := range pkgFixups {
			a, b := allFixups[offset+i], pkgFixups[i]
			if a.Kind != b.Kind || a.Symbol != b.Symbol || a.Value != b.Value {
				tailMatches = false
				break
			}
		}
		if tailMatches {
			coreCount = offset
		}
	}

	// Copy core linux.mk fixups, then match each package fixup to its originating package.
	out := make([]buildrootKernelFixup, 0, len(allFixups))
	out = append(out, allFixups[:coreCount]...)
	usedAttr := make([]bool, len(attributedPkg))
	for _, pf := range allFixups[coreCount:] {
		src := "buildroot/packages"
		for j, af := range attributedPkg {
			if usedAttr[j] {
				continue
			}
			if af.Kind == pf.Kind && af.Symbol == pf.Symbol && af.Value == pf.Value {
				src = af.Source
				usedAttr[j] = true
				break
			}
		}
		pf.Source = src
		out = append(out, pf)
	}
	return out
}

// parseKconfigFixupOps parses Buildroot KCONFIG_ENABLE_OPT, KCONFIG_DISABLE_OPT,
// and KCONFIG_SET_OPT expansions from printvars text without executing shell code.
func parseKconfigFixupOps(body string, source string) []buildrootKernelFixup {
	// Match each KCONFIG_*_OPT shell snippet emitted by package/pkg-utils.mk.
	var ops []buildrootKernelFixup
	for line := range strings.Lines(body) {
		if m := fixupEnableRe.FindStringSubmatch(line); len(m) == 3 {
			ops = append(ops, buildrootKernelFixup{
				Kind:   fixupEnable,
				Symbol: m[1],
				Value:  "y",
				Source: source,
			})
			continue
		}
		if m := fixupDisableRe.FindStringSubmatch(line); len(m) == 2 {
			ops = append(ops, buildrootKernelFixup{
				Kind:   fixupDisable,
				Symbol: m[1],
				Value:  "n",
				Source: source,
			})
			continue
		}
		if m := fixupSetRe.FindStringSubmatch(line); len(m) == 3 {
			ops = append(ops, buildrootKernelFixup{
				Kind:   fixupSet,
				Symbol: m[1],
				Value:  m[2],
				Source: source,
			})
		}
	}
	return ops
}

// applyBuildrootKernelFixups applies ordered Buildroot KCONFIG_*_OPT fixups to
// configPath using exact package/pkg-utils.mk semantics.
func applyBuildrootKernelFixups(configPath string, fixups []buildrootKernelFixup) error {
	// Skip rewriting when no fixups were extracted.
	if len(fixups) == 0 {
		return nil
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return errors.Wrap(err, "read linux .config before buildroot fixups")
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")

	// Apply each fixup in exact Buildroot execution order.
	for _, fx := range fixups {
		switch fx.Kind {
		case fixupEnable:
			if hasConfigEnabledOrModule(lines, fx.Symbol) {
				continue
			}
			lines = stripConfigLines(lines, fx.Symbol)
			lines = append(lines, fx.Symbol+"=y")
		case fixupDisable:
			lines = stripConfigLines(lines, fx.Symbol)
			lines = append(lines, "# "+fx.Symbol+" is not set")
		case fixupSet:
			lines = stripConfigLines(lines, fx.Symbol)
			lines = append(lines, fx.Symbol+"="+fx.Value)
		}
	}

	// Write the updated .config through a directory-scoped os.Root handle.
	cfgRoot, err := os.OpenRoot(filepath.Dir(configPath))
	if err != nil {
		return errors.Wrap(err, "open linux .config directory")
	}
	defer cfgRoot.Close()
	return cfgRoot.WriteFile(filepath.Base(configPath), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

// hasConfigEnabledOrModule reports whether lines already assign sym=y or sym=m.
func hasConfigEnabledOrModule(lines []string, sym string) bool {
	prefixY := sym + "=y"
	prefixM := sym + "=m"
	for _, line := range lines {
		if line == prefixY || line == prefixM {
			return true
		}
	}
	return false
}

// stripConfigLines removes any existing assignment or "# sym is not set" line for sym.
func stripConfigLines(lines []string, sym string) []string {
	// Filter out existing assignment or explicit disable lines for sym in place.
	assignPrefix := sym + "="
	disableLine := "# " + sym + " is not set"
	out := lines[:0]
	for _, line := range lines {
		if line == disableLine || strings.HasPrefix(line, assignPrefix) {
			continue
		}
		out = append(out, line)
	}
	return out
}

// resolvePinnedLinuxToolchain validates a trusted worker-local Buildroot host/
// directory for final Linux board parity, or returns an explicit preview-mode
// descriptor when hostDir is empty. When hostDir is non-empty, any missing or
// mismatched cross-toolchain binary fails closed with ErrMissingSource.
func resolvePinnedLinuxToolchain(
	ctx context.Context,
	hostCC string,
	hostDir string,
	plan *buildrootKernelPlan,
) (*pinnedLinuxToolchain, error) {
	// Collect expected target triple and host-pahole requirement from Buildroot.
	gnuTarget := ""
	needsPahole := false
	if plan != nil {
		gnuTarget = strings.TrimSpace(plan.GnuTargetName)
		needsPahole = plan.NeedsHostPahole
	}

	// Enter explicit preview mode when no pinned Buildroot host/ sysroot is configured.
	trimmedHostDir := strings.TrimSpace(hostDir)
	if trimmedHostDir == "" {
		reason := "preview mode (not final board parity): pinned Buildroot cross-toolchain"
		if gnuTarget != "" {
			reason += " (" + gnuTarget + ")"
		}
		if needsPahole {
			reason += " and host-pahole"
		}
		reason += " unavailable; toolchain-probed options (CONFIG_CC_VERSION_TEXT, " +
			"CONFIG_GCC_VERSION, CONFIG_AS_VERSION, CONFIG_LD_VERSION, " +
			"CONFIG_PAHOLE_VERSION, CONFIG_DEBUG_INFO_BTF*) reflect host compiler"
		hostCCVer := probeToolVersionLine(ctx, hostCC, "--version")
		digest := computeToolchainPinDigest("preview", gnuTarget, hostCCVer, "", "", plan)
		return &pinnedLinuxToolchain{
			Preview:          true,
			GnuTargetName:    gnuTarget,
			CC:               hostCC,
			LD:               "ld",
			AS:               "as",
			NeedsPahole:      needsPahole,
			CCVersionText:    hostCCVer,
			PaholeVersionNum: "0",
			PinDigest:        digest,
			PreviewReason:    reason,
		}, nil
	}

	// Validate hostDir is an absolute existing directory and gnuTarget is strictly safe.
	if !filepath.IsAbs(trimmedHostDir) {
		return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "buildroot_host_dir must be an absolute path: %q", trimmedHostDir)
	}
	absHostDir, err := filepath.EvalSymlinks(trimmedHostDir)
	if err != nil {
		return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "resolve buildroot_host_dir %q: %v", trimmedHostDir, err)
	}
	hostInfo, err := os.Stat(absHostDir)
	if err != nil || !hostInfo.IsDir() {
		return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "buildroot_host_dir %q is not a directory", trimmedHostDir)
	}
	if gnuTarget == "" || !gnuTargetNameRe.MatchString(gnuTarget) {
		return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "invalid or missing Buildroot GNU_TARGET_NAME %q for final Linux parity", gnuTarget)
	}

	// Validate cross-gcc, cross-ld, and cross-as reside inside absHostDir.
	binDir := filepath.Join(absHostDir, "bin")
	crossPrefix := filepath.Join(binDir, gnuTarget+"-")
	crossCC, err := verifyConfinedExecutable(absHostDir, crossPrefix+"gcc")
	if err != nil {
		return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "pinned cross-compiler missing: %v", err)
	}
	crossLD, err := verifyConfinedExecutable(absHostDir, crossPrefix+"ld")
	if err != nil {
		return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "pinned cross-linker missing: %v", err)
	}
	crossAS, err := verifyConfinedExecutable(absHostDir, crossPrefix+"as")
	if err != nil {
		return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "pinned cross-assembler missing: %v", err)
	}

	// Validate pinned host-pahole when BR2_LINUX_KERNEL_NEEDS_HOST_PAHOLE=y.
	paholePath := ""
	paholeVer := ""
	if needsPahole {
		paholePath, err = verifyConfinedExecutable(absHostDir, filepath.Join(binDir, "pahole"))
		if err != nil {
			return nil, errors.Wrapf(os_kconfig.ErrMissingSource, "BR2_LINUX_KERNEL_NEEDS_HOST_PAHOLE=y but pinned host-pahole missing: %v", err)
		}
		paholeVer = probeToolVersionLine(ctx, paholePath, "--version")
	}

	// Compute deterministic pin digest over the validated cross-toolchain and fixups.
	ccVer := probeToolVersionLine(ctx, crossCC, "--version")
	ldVer := probeToolVersionLine(ctx, crossLD, "--version")
	digest := computeToolchainPinDigest("final", gnuTarget, ccVer, ldVer, paholeVer, plan)
	return &pinnedLinuxToolchain{
		Preview:          false,
		GnuTargetName:    gnuTarget,
		HostBinDir:       binDir,
		CrossCompile:     crossPrefix,
		CC:               crossCC,
		LD:               crossLD,
		AS:               crossAS,
		Pahole:           paholePath,
		NeedsPahole:      needsPahole,
		CCVersionText:    ccVer,
		PaholeVersionNum: parsePaholeVersionNumber(paholeVer),
		PinDigest:        digest,
	}, nil
}

// paholeVersionRe matches Linux scripts/pahole-version.sh's "vMAJOR.MINOR" pattern.
var paholeVersionRe = regexp.MustCompile(`v([0-9]+)\.([0-9]+)`)

// parsePaholeVersionNumber converts "v1.31" to Linux's 3-digit PAHOLE_VERSION
// string "131" (matching scripts/pahole-version.sh), returning "0" if absent.
func parsePaholeVersionNumber(versionLine string) string {
	if m := paholeVersionRe.FindStringSubmatch(versionLine); len(m) == 3 {
		return m[1] + m[2]
	}
	return "0"
}

// verifyConfinedExecutable verifies that execPath is an executable file whose
// resolved symlink target stays strictly beneath rootDir (preventing host-path escape).
func verifyConfinedExecutable(rootDir string, execPath string) (string, error) {
	// Stat and resolve symlinks to verify the real binary stays inside rootDir.
	if !isExecutableFile(execPath) {
		return "", errors.Errorf("executable %q not found", execPath)
	}
	resolved, err := filepath.EvalSymlinks(execPath)
	if err != nil {
		return "", errors.Wrapf(err, "resolve executable %q", execPath)
	}
	if !pathWithinOrEqual(resolved, rootDir) {
		return "", errors.Errorf("executable %q resolves to %q outside pinned host root %q", execPath, resolved, rootDir)
	}
	return execPath, nil
}

// probeToolVersionLine runs a pinned binary with versionFlag and returns its first output line.
func probeToolVersionLine(ctx context.Context, bin string, versionFlag string) string {
	// Run the validated binary with LC_ALL=C and return its trimmed first line.
	cmd := exec.CommandContext(ctx, bin, versionFlag)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(first)
}

// computeToolchainPinDigest digests parity mode, toolchain versions, and Buildroot fixups.
func computeToolchainPinDigest(
	mode string,
	gnuTarget string,
	ccVer string,
	ldVer string,
	paholeVer string,
	plan *buildrootKernelPlan,
) string {
	// Encode mode, compiler/linker/pahole versions, and ordered fixup descriptors.
	var sb strings.Builder
	sb.WriteString("mode=" + mode + "\n")
	sb.WriteString("target=" + gnuTarget + "\n")
	sb.WriteString("cc=" + ccVer + "\n")
	sb.WriteString("ld=" + ldVer + "\n")
	sb.WriteString("pahole=" + paholeVer + "\n")
	if plan != nil {
		for _, fx := range plan.Fixups {
			sb.WriteString(fx.Source + "|" + fx.Symbol + "=" + fx.Value + "\n")
		}
	}
	return os_kconfig.DigestString(sb.String())
}

// appendFixupProvenance appends Buildroot linux.mk and package fixup records to
// the Linux symbol provenance map, marking superseded earlier assignments shadowed.
func appendFixupProvenance(
	provenance map[string][]*os_kconfig.AssignmentRecord,
	fixups []buildrootKernelFixup,
) {
	// Record each fixup after SkiffOS layer fragments using VALUE_ORIGIN_BASE_POST.
	for _, fx := range fixups {
		prev := provenance[fx.Symbol]
		if fx.Kind == fixupEnable && len(prev) > 0 {
			lastVal := prev[len(prev)-1].GetValue()
			if lastVal == "m" || lastVal == "y" {
				// Buildroot KCONFIG_ENABLE_OPT preserves existing =m or =y assignments.
				continue
			}
		}
		for _, prior := range prev {
			if !prior.Shadowed && prior.Value != fx.Value {
				prior.Shadowed = true
				prior.ShadowedByLayer = fx.Source
			}
		}
		provenance[fx.Symbol] = append(prev, &os_kconfig.AssignmentRecord{
			LayerName:       fx.Source,
			FilePath:        fx.Source,
			Origin:          os_kconfig.ValueOrigin_VALUE_ORIGIN_BASE_POST,
			Value:           fx.Value,
			ExplicitDisable: fx.Kind == fixupDisable,
		})
	}
}

// buildPreviewDiagnostic creates a non-blocking warning diagnostic clearly
// distinguishing Linux preview mode from final board parity.
func buildPreviewDiagnostic(tc *pinnedLinuxToolchain) *os_kconfig.Diagnostic {
	if tc == nil || !tc.Preview {
		return nil
	}
	blocking := "CROSS_COMPILE=" + cmp.Or(tc.GnuTargetName, "target") + "-"
	if tc.NeedsPahole {
		blocking += ", PAHOLE=host-pahole"
	}
	return &os_kconfig.Diagnostic{
		Severity:     os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_WARNING,
		Code:         os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_DROPPED_OPTION,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		LayerName:    "buildroot/linux/linux.mk",
		BlockingExpr: blocking,
		Message:      tc.PreviewReason,
	}
}

// effectiveLinuxSourcePin returns the Linux SourcePin tagged with "linux" in
// final board parity mode or "linux-preview" when cross tools are unavailable.
func effectiveLinuxSourcePin(base *os_kconfig.SourcePin, tc *pinnedLinuxToolchain) *os_kconfig.SourcePin {
	// Clone base pin and stamp final vs preview source_id and toolchain digest.
	pin := cloneSourcePin(base)
	if pin == nil {
		pin = &os_kconfig.SourcePin{}
	}
	if tc != nil && tc.Preview {
		pin.SourceId = "linux-preview"
	} else {
		pin.SourceId = "linux"
	}
	if tc != nil && tc.PinDigest != "" {
		pin.TreeDigest = tc.PinDigest
	}
	return pin
}
