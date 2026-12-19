package os_build

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// sandboxSkiffOSRoot is the fixed read-only mount target for staged SkiffOS
// configs, patches, fragments, and hooks inside Forge sandboxes.
const sandboxSkiffOSRoot = "/tmp/in/skiffos"

// sandboxBuildOutDir is the writable Buildroot O= output directory inside
// Forge sandboxes.
const sandboxBuildOutDir = "/tmp/work/out"

// sandboxCcacheDir is the private writable ccache directory inside Forge
// sandboxes so cold builds never read or write host ccache directories.
const sandboxCcacheDir = "/tmp/work/ccache"

// BoardPrepRequest configures detached, sandbox-internal board input staging
// from read-only SkiffOS sources, a clean Buildroot .config, and offline
// Buildroot downloads.
type BoardPrepRequest struct {
	// SkiffOSDir is the read-only SkiffOS source checkout containing
	// configs-base/, configs/, overrides/, and workspaces/.config_skiffos/.
	SkiffOSDir string
	// BuildrootConfigPath is the read-only clean Buildroot .config file.
	BuildrootConfigPath string
	// DownloadsDir is the read-only Buildroot downloads directory containing
	// <pkg_dl_dir>/<filename> tarballs.
	DownloadsDir string
	// ShowInfoPath optionally points to a clean Buildroot show-info.json whose
	// downloads entries filter which tarballs are copied and fail closed when
	// any required tarball is absent.
	ShowInfoPath string
	// OutputDir is the isolated scratch directory where cfg/, skiffos/, and
	// dl/ are written. Must be absolute, non-root, and disjoint from sources.
	OutputDir string
	// SourcePrefixToRewrite optionally overrides the host path prefix embedded
	// in BuildrootConfigPath and .config_skiffos scripts. When empty, it is
	// inferred from BR2_EXTERNAL_SKIFFOS_PATH or BR2_ROOTFS_POST_BUILD_SCRIPT.
	SourcePrefixToRewrite string
	// BoardLayers lists ordered SkiffOS layers under configs/ to stage (for
	// example, "intel/x64", "util/rootlogin", "virt/qemu"). When empty, layers
	// are inferred from workspaces/.config_skiffos/skiff_config or defaults.
	BoardLayers []string
	// ExtraBuildrootConfig lists optional KEY=value or "# KEY is not set"
	// overrides applied deterministically to the staged buildroot.config.
	ExtraBuildrootConfig []string
	// ExtraKernelFragment lists optional Linux Kconfig fragment lines appended
	// to workspaces/.config_skiffos/kernel/config.
	ExtraKernelFragment []string
	// CustomLinuxConfigPath optionally copies a full custom Linux .config to
	// cfg/linux.config. Leave empty when using SkiffOS's kernel fragment mode.
	CustomLinuxConfigPath string
}

// Validate rejects missing, relative, root, or overlapping paths before
// touching disk.
func (r *BoardPrepRequest) Validate() error {
	// Require non-nil request and non-empty source and destination paths.
	if r == nil {
		return errors.Wrap(ErrInvalidSpec, "board prep request is nil")
	}
	if strings.TrimSpace(r.SkiffOSDir) == "" {
		return errors.Wrap(ErrInvalidSpec, "skiffos source dir is required")
	}
	if strings.TrimSpace(r.BuildrootConfigPath) == "" {
		return errors.Wrap(ErrInvalidSpec, "buildroot config path is required")
	}
	if strings.TrimSpace(r.DownloadsDir) == "" {
		return errors.Wrap(ErrInvalidSpec, "downloads dir is required")
	}
	outClean := filepath.Clean(strings.TrimSpace(r.OutputDir))
	if outClean == "" || !filepath.IsAbs(outClean) || outClean == "/" {
		return errors.Wrapf(ErrInvalidSpec, "invalid board prep output dir %q", r.OutputDir)
	}

	// Reject output paths that overlap read-only source or download trees.
	for _, pair := range [][2]string{
		{"skiffos source", r.SkiffOSDir},
		{"downloads", r.DownloadsDir},
		{"buildroot config", r.BuildrootConfigPath},
	} {
		if pathsOverlap(outClean, pair[1]) {
			return errors.Wrapf(ErrInvalidSpec, "output dir %q overlaps %s %q", outClean, pair[0], pair[1])
		}
	}
	return nil
}

// PrepareBoardInputs copies and rewrites a clean SkiffOS board configuration,
// its layer overlays/patches/fragments/hooks, and its required offline
// downloads into isolated regular-file directories ready for UnixFS import.
// Read-only source directories are never modified.
func PrepareBoardInputs(req *BoardPrepRequest) (*BoardPrepResult, error) {
	// Validate request paths and prepare clean output subdirectories.
	if err := req.Validate(); err != nil {
		return nil, err
	}
	rawCfg, err := os.ReadFile(req.BuildrootConfigPath)
	if err != nil {
		return nil, errors.Wrapf(err, "read buildroot config %q", req.BuildrootConfigPath)
	}
	prefix := strings.TrimRight(strings.TrimSpace(req.SourcePrefixToRewrite), "/")
	if prefix == "" {
		prefix = inferSkiffOSHostPrefix(string(rawCfg))
	}
	if prefix == "" {
		prefix = filepath.Clean(req.SkiffOSDir)
	}

	// Recreate cfg/ and skiffos/ cleanly while reusing dl/ directory structure.
	outRoot := filepath.Clean(req.OutputDir)
	cfgDir := filepath.Join(outRoot, "cfg")
	skiffDst := filepath.Join(outRoot, "skiffos")
	dlDst := filepath.Join(outRoot, "dl")
	for _, dir := range []string{cfgDir, skiffDst} {
		if err := os.RemoveAll(dir); err != nil {
			return nil, errors.Wrapf(err, "reset staging dir %q", dir)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, errors.Wrapf(err, "create staging dir %q", dir)
		}
	}
	if err := os.MkdirAll(dlDst, 0o755); err != nil {
		return nil, errors.Wrapf(err, "create downloads staging dir %q", dlDst)
	}

	// Rewrite Buildroot .config to sandbox-internal paths and apply optional edits.
	rewrittenCfg, err := rewriteBuildrootConfig(string(rawCfg), prefix, req.ExtraBuildrootConfig)
	if err != nil {
		return nil, err
	}
	cfgBytes := []byte(rewrittenCfg)
	if err := os.WriteFile(filepath.Join(cfgDir, "buildroot.config"), cfgBytes, 0o644); err != nil {
		return nil, errors.Wrap(err, "write staged buildroot.config")
	}
	if customLinux := strings.TrimSpace(req.CustomLinuxConfigPath); customLinux != "" {
		rawLinux, err := os.ReadFile(customLinux)
		if err != nil {
			return nil, errors.Wrapf(err, "read custom linux config %q", customLinux)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "linux.config"), rawLinux, 0o644); err != nil { //nolint:gosec // cfgDir is validated staging output dir
			return nil, errors.Wrap(err, "write staged linux.config")
		}
	}

	// Stage clean SkiffOS base, board layers, overrides, and .config_skiffos
	// trees as regular files while capturing root_overlay symlinks for restoration.
	layers, err := resolveBoardLayers(req)
	if err != nil {
		return nil, err
	}
	symlinks, err := stageSkiffOSTree(req.SkiffOSDir, skiffDst, layers, prefix, req.ExtraKernelFragment)
	if err != nil {
		return nil, err
	}

	// Stage required offline downloads from read-only DownloadsDir into dl/.
	dlCount, dlBytes, err := stageBoardDownloads(req.DownloadsDir, req.ShowInfoPath, dlDst)
	if err != nil {
		return nil, err
	}

	// Compute deterministic SHA-256 digests for buildroot.config, skiffos/, and dl/.
	cfgSum := sha256.Sum256(cfgBytes)
	skiffDigest, err := computeDirRegularDigest(skiffDst)
	if err != nil {
		return nil, errors.Wrap(err, "digest staged skiffos tree")
	}
	dlDigest, err := computeDirRegularDigest(dlDst)
	if err != nil {
		return nil, errors.Wrap(err, "digest staged downloads tree")
	}
	return &BoardPrepResult{
		CfgDir:                cfgDir,
		SkiffOSDir:            skiffDst,
		DownloadsDir:          dlDst,
		BuildrootConfigDigest: hex.EncodeToString(cfgSum[:]),
		SkiffOSDigest:         skiffDigest,
		DownloadsDigest:       dlDigest,
		OverlaySymlinks:       symlinks,
		DownloadCount:         dlCount,
		DownloadBytes:         dlBytes,
	}, nil
}

// inferSkiffOSHostPrefix extracts the host checkout root from SkiffOS path
// keys inside a Buildroot .config file.
func inferSkiffOSHostPrefix(cfgText string) string {
	// Look for known SkiffOS path markers in order of specificity.
	markers := [][2]string{
		{"BR2_EXTERNAL_SKIFFOS_PATH=\"", "/configs-base/pre/buildroot_ext"},
		{"BR2_GLOBAL_PATCH_DIR=\"", "/configs-base/pre/buildroot_patches"},
		{"BR2_ROOTFS_POST_BUILD_SCRIPT=\"", "/workspaces/"},
	}
	for line := range strings.Lines(cfgText) {
		trimmed := strings.TrimSpace(line)
		for _, m := range markers {
			rest, ok := strings.CutPrefix(trimmed, m[0])
			if !ok {
				continue
			}
			val, _, ok := strings.Cut(rest, "\"")
			if !ok {
				continue
			}
			if root, _, found := strings.Cut(val, m[1]); found && strings.HasPrefix(root, "/") {
				return strings.TrimRight(root, "/")
			}
		}
	}
	return ""
}

// rewriteBuildrootConfig rewrites host paths in Buildroot .config to
// sandbox-internal paths, isolates BR2_CCACHE_DIR, merges optional overrides,
// and fails closed if any host /home/ path remains.
func rewriteBuildrootConfig(cfgText, hostPrefix string, extras []string) (string, error) {
	// Parse optional override directives keyed by Kconfig symbol name.
	overrideMap := make(map[string]string, len(extras))
	var overrideOrder []string
	for _, raw := range extras {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		sym, ok := parseKconfigSymbol(line)
		if !ok {
			return "", errors.Wrapf(ErrInvalidSpec, "invalid buildroot override line %q", raw)
		}
		if _, exists := overrideMap[sym]; !exists {
			overrideOrder = append(overrideOrder, sym)
		}
		overrideMap[sym] = line
	}

	// Rewrite each line, replacing host paths and applying matching overrides.
	applied := make(map[string]struct{}, len(overrideMap))
	var out strings.Builder
	out.Grow(len(cfgText) + 512)
	for rawLine := range strings.Lines(cfgText) {
		line := strings.TrimRight(rawLine, "\r\n")
		if hostPrefix != "" {
			line = strings.ReplaceAll(line, hostPrefix, sandboxSkiffOSRoot)
		}
		if strings.HasPrefix(line, "BR2_CCACHE_DIR=") {
			line = `BR2_CCACHE_DIR="` + sandboxCcacheDir + `"`
		}
		line = collapseSandboxDoubleSlashes(line)
		if sym, ok := parseKconfigSymbol(line); ok {
			if repl, hit := overrideMap[sym]; hit {
				line = repl
				applied[sym] = struct{}{}
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}

	// Append any new Buildroot overrides that were not already present.
	for _, sym := range overrideOrder {
		if _, done := applied[sym]; done {
			continue
		}
		out.WriteString(overrideMap[sym])
		out.WriteByte('\n')
	}

	// Fail closed if any host home path survived rewriting.
	result := out.String()
	if err := rejectHostHomePaths("buildroot.config", result, hostPrefix); err != nil {
		return "", err
	}
	return result, nil
}

// parseKconfigSymbol returns the symbol name for "SYM=val" or "# SYM is not set".
func parseKconfigSymbol(line string) (string, bool) {
	// Handle commented disabled symbols ("# SYM is not set").
	trimmed := strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(trimmed, "# "); ok {
		if sym, ok := strings.CutSuffix(rest, " is not set"); ok && sym != "" && !strings.ContainsAny(sym, " \t=") {
			return sym, true
		}
		return "", false
	}

	// Handle active "SYM=val" assignments.
	if strings.HasPrefix(trimmed, "#") {
		return "", false
	}
	sym, _, ok := strings.Cut(trimmed, "=")
	if !ok || sym == "" || strings.ContainsAny(sym, " \t") {
		return "", false
	}
	return sym, true
}

// collapseSandboxDoubleSlashes normalizes "//" inside rewritten /tmp/in/skiffos
// path strings without altering URL schemes such as "https://".
func collapseSandboxDoubleSlashes(line string) string {
	for strings.Contains(line, sandboxSkiffOSRoot+"/") {
		idx := strings.Index(line, sandboxSkiffOSRoot)
		if idx < 0 {
			break
		}
		next := strings.ReplaceAll(line[idx:], "//", "/")
		updated := line[:idx] + next
		if updated == line {
			break
		}
		line = updated
	}
	return line
}

// resolveBoardLayers determines which SkiffOS configs/<layer> trees to stage.
func resolveBoardLayers(req *BoardPrepRequest) ([]string, error) {
	// Use explicitly requested layers when provided.
	if len(req.BoardLayers) > 0 {
		out := make([]string, 0, len(req.BoardLayers))
		for _, l := range req.BoardLayers {
			clean := path.Clean(strings.Trim(strings.TrimSpace(l), "/"))
			if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
				return nil, errors.Wrapf(ErrInvalidSpec, "invalid board layer %q", l)
			}
			out = append(out, clean)
		}
		return out, nil
	}

	// Fall back to workspaces/.config_skiffos/skiff_config when present.
	skiffCfgPath := filepath.Join(req.SkiffOSDir, "workspaces", ".config_skiffos", "skiff_config")
	if raw, err := os.ReadFile(skiffCfgPath); err == nil {
		var layers []string
		for part := range strings.SplitSeq(strings.TrimSpace(string(raw)), ",") {
			clean := path.Clean(strings.Trim(strings.TrimSpace(part), "/"))
			if clean != "" && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../") {
				layers = append(layers, clean)
			}
		}
		if len(layers) > 0 {
			return layers, nil
		}
	}
	return []string{"intel/x64", "util/rootlogin", "virt/qemu"}, nil
}

// stageSkiffOSTree copies clean SkiffOS configs-base, board layers, overrides,
// and .config_skiffos regular files into dstDir, capturing root_overlay
// symlinks and rewriting sandbox hook scripts.
func stageSkiffOSTree(
	srcRoot string,
	dstRoot string,
	layers []string,
	hostPrefix string,
	extraKernelFragment []string,
) ([]OverlaySymlink, error) {
	// Copy configs-base/pre, each ordered board layer, overrides, and .config_skiffos.
	subtrees := make([]string, 0, len(layers)+3)
	subtrees = append(subtrees, filepath.Join("configs-base", "pre"))
	for _, layer := range layers {
		subtrees = append(subtrees, filepath.Join("configs", filepath.FromSlash(layer)))
	}
	subtrees = append(subtrees, "overrides", filepath.Join("workspaces", ".config_skiffos"))

	// Collect overlay symlinks in layer order (last writer wins on same target path).
	symlinkByPath := make(map[string]string)
	for _, sub := range subtrees {
		srcSub := filepath.Join(srcRoot, sub)
		if _, err := os.Stat(srcSub); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, errors.Wrapf(err, "stat skiffos subtree %q", sub)
		}
		dstSub := filepath.Join(dstRoot, sub)
		if err := copyRegularTreeCaptureOverlaySymlinks(srcSub, dstSub, symlinkByPath); err != nil {
			return nil, errors.Wrapf(err, "stage skiffos subtree %q", sub)
		}
	}

	// Sort captured overlay symlinks deterministically.
	sortedPaths := slices.Sorted(func(yield func(string) bool) {
		for k := range symlinkByPath {
			if !yield(k) {
				return
			}
		}
	})
	symlinks := make([]OverlaySymlink, 0, len(sortedPaths))
	for _, rel := range sortedPaths {
		symlinks = append(symlinks, OverlaySymlink{
			RelPath: rel,
			Target:  symlinkByPath[rel],
		})
	}

	// Rewrite .config_skiffos scripts and apply optional kernel config fragment edits.
	cfgSkiffDir := filepath.Join(dstRoot, "workspaces", ".config_skiffos")
	if err := rewriteSkiffOSHooks(cfgSkiffDir, hostPrefix, symlinks); err != nil {
		return nil, err
	}
	if len(extraKernelFragment) > 0 {
		kfragPath := filepath.Join(cfgSkiffDir, "kernel", "config")
		if err := appendKernelFragment(kfragPath, extraKernelFragment); err != nil {
			return nil, err
		}
	}
	return symlinks, nil
}

// copyRegularTreeCaptureOverlaySymlinks copies all directories and regular
// files from srcDir to dstDir while capturing symlinks inside any
// root_overlay/ subtree into symlinkByPath.
func copyRegularTreeCaptureOverlaySymlinks(
	srcDir string,
	dstDir string,
	symlinkByPath map[string]string,
) error {
	return filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		// Propagate traversal errors and derive the relative path inside srcDir.
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}

		// Record root_overlay symlinks without writing symlinks into UnixFS staging.
		if d.Type()&os.ModeSymlink != 0 {
			slashRel := filepath.ToSlash(rel)
			if overlayRel, ok := cutRootOverlayRel(slashRel); ok {
				linkTarget, err := os.Readlink(p)
				if err != nil {
					return err
				}
				symlinkByPath[overlayRel] = linkTarget
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFileBytes(p, target, info.Mode().Perm())
	})
}

// cutRootOverlayRel extracts the rootfs-relative path beneath a root_overlay/
// directory component.
func cutRootOverlayRel(slashRel string) (string, bool) {
	if rest, ok := strings.CutPrefix(slashRel, "root_overlay/"); ok && rest != "" {
		return rest, true
	}
	if _, rest, ok := strings.Cut(slashRel, "/root_overlay/"); ok && rest != "" {
		return rest, true
	}
	return "", false
}

// rewriteSkiffOSHooks rewrites bind_env.sh, pre_build.sh, and post_build.sh in
// cfgSkiffDir to use sandbox-internal paths, restores captured overlay
// symlinks in pre_build.sh, and removes terminal-dependent tput calls.
func rewriteSkiffOSHooks(cfgSkiffDir, hostPrefix string, symlinks []OverlaySymlink) error {
	// Rewrite bind_env.sh so SKIFF_BUILDROOT_DIR and SKIFF_WORKSPACE_DIR track O=.
	bindPath := filepath.Join(cfgSkiffDir, "bind_env.sh")
	if raw, err := os.ReadFile(bindPath); err == nil {
		rewritten := rewriteBindEnv(string(raw), hostPrefix)
		if err := rejectHostHomePaths("bind_env.sh", rewritten, hostPrefix); err != nil {
			return err
		}
		if err := os.WriteFile(bindPath, []byte(rewritten), 0o644); err != nil {
			return errors.Wrap(err, "write rewritten bind_env.sh")
		}
	} else if !os.IsNotExist(err) {
		return errors.Wrap(err, "read bind_env.sh")
	}

	// Rewrite pre_build.sh and inject deterministic overlay symlink restoration.
	prePath := filepath.Join(cfgSkiffDir, "pre_build.sh")
	if raw, err := os.ReadFile(prePath); err == nil {
		rewritten := rewriteHookScript(string(raw), hostPrefix, symlinks)
		if err := rejectHostHomePaths("pre_build.sh", rewritten, hostPrefix); err != nil {
			return err
		}
		if err := os.WriteFile(prePath, []byte(rewritten), 0o755); err != nil {
			return errors.Wrap(err, "write rewritten pre_build.sh")
		}
	} else if !os.IsNotExist(err) {
		return errors.Wrap(err, "read pre_build.sh")
	}

	// Rewrite post_build.sh to run inside the sandbox output directory.
	postPath := filepath.Join(cfgSkiffDir, "post_build.sh")
	if raw, err := os.ReadFile(postPath); err == nil {
		rewritten := rewriteHookScript(string(raw), hostPrefix, nil)
		if err := rejectHostHomePaths("post_build.sh", rewritten, hostPrefix); err != nil {
			return err
		}
		if err := os.WriteFile(postPath, []byte(rewritten), 0o755); err != nil {
			return errors.Wrap(err, "write rewritten post_build.sh")
		}
	} else if !os.IsNotExist(err) {
		return errors.Wrap(err, "read post_build.sh")
	}
	return nil
}

// rewriteBindEnv rewrites SkiffOS environment paths in bind_env.sh for inside
// the Bubblewrap sandbox.
func rewriteBindEnv(raw, hostPrefix string) string {
	var out strings.Builder
	out.Grow(len(raw) + 256)
	for rawLine := range strings.Lines(raw) {
		line := strings.TrimRight(rawLine, "\r\n")
		if hostPrefix != "" {
			line = strings.ReplaceAll(line, hostPrefix, sandboxSkiffOSRoot)
		}
		switch {
		case strings.HasPrefix(line, "export SKIFF_BUILDROOT_DIR="):
			line = `export SKIFF_BUILDROOT_DIR="${BASE_DIR:-` + sandboxBuildOutDir + `}"`
		case strings.HasPrefix(line, "export SKIFF_WORKSPACE_DIR="):
			line = `export SKIFF_WORKSPACE_DIR="${BASE_DIR:-` + sandboxBuildOutDir + `}"`
		}
		line = collapseSandboxDoubleSlashes(line)
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

// rewriteHookScript rewrites host paths, redirects cd into the sandbox output
// directory, strips terminal-only tput sequences, and optionally restores
// root_overlay symlinks onto TARGET_DIR before hooks execute.
func rewriteHookScript(raw, hostPrefix string, symlinks []OverlaySymlink) string {
	// Rewrite each hook line into sandbox-internal paths.
	var out strings.Builder
	out.Grow(len(raw) + len(symlinks)*96 + 256)
	injectedSymlinks := false
	for rawLine := range strings.Lines(raw) {
		line := strings.TrimRight(rawLine, "\r\n")
		if hostPrefix != "" {
			line = strings.ReplaceAll(line, hostPrefix, sandboxSkiffOSRoot)
		}
		line = strings.ReplaceAll(line, "$(tput smso)", "")
		line = strings.ReplaceAll(line, "$(tput sgr0)", "")
		line = collapseSandboxDoubleSlashes(line)
		if strings.HasPrefix(strings.TrimSpace(line), "cd "+sandboxSkiffOSRoot+"/workspaces/") {
			line = `cd "${BASE_DIR:-` + sandboxBuildOutDir + `}"`
		}
		out.WriteString(line)
		out.WriteByte('\n')

		// Restore overlay symlinks right after sourcing bind_env.sh and entering O=.
		if !injectedSymlinks && len(symlinks) > 0 && strings.HasPrefix(strings.TrimSpace(line), "cd ") {
			writeOverlaySymlinkBlock(&out, symlinks)
			injectedSymlinks = true
		}
	}
	if !injectedSymlinks && len(symlinks) > 0 {
		writeOverlaySymlinkBlock(&out, symlinks)
	}
	return out.String()
}

// writeOverlaySymlinkBlock emits POSIX shell commands that recreate every
// captured root_overlay symlink inside TARGET_DIR.
func writeOverlaySymlinkBlock(out *strings.Builder, symlinks []OverlaySymlink) {
	out.WriteString("# Restore SkiffOS root_overlay symlinks preserved across UnixFS checkout.\n")
	out.WriteString(`SW_TARGET_DIR="${TARGET_DIR:-${BASE_DIR:-` + sandboxBuildOutDir + `}/target}"` + "\n")
	for _, s := range symlinks {
		parent := path.Dir(s.RelPath)
		if parent != "." && parent != "" {
			out.WriteString("mkdir -p " + shellSingleQuote("${SW_TARGET_DIR}/"+parent, true) + "\n")
		}
		out.WriteString("ln -sfn " + shellSingleQuote(s.Target, false) + " " + shellSingleQuote("${SW_TARGET_DIR}/"+s.RelPath, true) + "\n")
	}
}

// shellSingleQuote quotes s for POSIX sh; when allowVar is true it wraps in
// double quotes with safe escaping so ${SW_TARGET_DIR} expands cleanly.
func shellSingleQuote(s string, allowVar bool) string {
	if allowVar {
		escaped := strings.ReplaceAll(s, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		return `"` + escaped + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// appendKernelFragment appends extra Linux Kconfig fragment lines to fragPath.
func appendKernelFragment(fragPath string, extra []string) error {
	// Read any existing fragment text so appended overrides preserve base options.
	if err := os.MkdirAll(filepath.Dir(fragPath), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	if existing, err := os.ReadFile(fragPath); err == nil {
		buf.Write(existing)
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			buf.WriteByte('\n')
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	buf.WriteString("# spacewave-board-override\n")
	for _, line := range extra {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		buf.WriteString(trimmed)
		buf.WriteByte('\n')
	}
	return os.WriteFile(fragPath, buf.Bytes(), 0o644)
}

// downloadSpec names one Buildroot download entry required for offline build.
type downloadSpec struct {
	// pkg is the Buildroot package requesting this archive.
	pkg string
	// dlDir is the Buildroot download subdirectory under BR2_DL_DIR.
	dlDir string
	// source is the archive filename.
	source string
}

// stageBoardDownloads copies required tarballs from read-only srcDL into dstDL.
// When showInfoPath is non-empty, only tarballs referenced by show-info.json
// are copied and any missing tarball fails closed.
func stageBoardDownloads(srcDL, showInfoPath, dstDL string) (int, int64, error) {
	// Parse required downloads when show-info.json is provided.
	if strings.TrimSpace(showInfoPath) == "" {
		return copyAllRegularDownloads(srcDL, dstDL)
	}
	specs, err := parseRequiredDownloads(showInfoPath)
	if err != nil {
		return 0, 0, err
	}

	// Build a fallback basename index once in case a tarball sits under a sibling subdir.
	byName := make(map[string]string)
	_ = filepath.WalkDir(srcDL, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if _, exists := byName[d.Name()]; !exists {
			byName[d.Name()] = p
		}
		return nil
	})

	// Copy each required tarball cleanly into dstDL/<dlDir>/<source>, failing on gaps.
	var missing []string
	var totalBytes int64
	copied := 0
	for _, spec := range specs {
		srcPath := filepath.Join(srcDL, spec.dlDir, spec.source)
		info, err := os.Stat(srcPath)
		if err != nil || !info.Mode().IsRegular() {
			fallback, ok := byName[spec.source]
			if !ok {
				missing = append(missing, spec.pkg+":"+spec.dlDir+"/"+spec.source)
				continue
			}
			srcPath = fallback
			info, err = os.Stat(srcPath)
			if err != nil || !info.Mode().IsRegular() {
				missing = append(missing, spec.pkg+":"+spec.dlDir+"/"+spec.source)
				continue
			}
		}
		dstPath := filepath.Join(dstDL, spec.dlDir, spec.source)
		if dstInfo, statErr := os.Stat(dstPath); statErr != nil || !dstInfo.Mode().IsRegular() || dstInfo.Size() != info.Size() {
			if err := copyFileBytes(srcPath, dstPath, 0o644); err != nil {
				return 0, 0, errors.Wrapf(err, "stage download %s/%s", spec.dlDir, spec.source)
			}
		}
		copied++
		totalBytes += info.Size()
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return 0, 0, errors.Wrapf(ErrOutputIncomplete, "missing %d offline downloads (first: %s)", len(missing), missing[0])
	}
	return copied, totalBytes, nil
}

// parseRequiredDownloads reads Buildroot make show-info JSON via fastjson and
// returns deterministic unique download entries.
func parseRequiredDownloads(showInfoPath string) ([]downloadSpec, error) {
	// Parse the top-level JSON object without encoding/json.
	raw, err := os.ReadFile(showInfoPath)
	if err != nil {
		return nil, errors.Wrapf(err, "read show-info %q", showInfoPath)
	}
	var parser fastjson.Parser
	val, err := parser.ParseBytes(raw)
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidShowInfo, "parse show-info %q: %v", showInfoPath, err)
	}
	obj, err := val.Object()
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidShowInfo, "show-info %q root is not a JSON object", showInfoPath)
	}

	// Collect unique (dlDir, source) entries across every package.
	seen := make(map[string]struct{})
	var specs []downloadSpec
	obj.Visit(func(key []byte, pkgVal *fastjson.Value) {
		pkgName := string(key)
		dlDir := string(pkgVal.GetStringBytes("dl_dir"))
		if dlDir == "" {
			dlDir = pkgName
		}
		for _, dl := range pkgVal.GetArray("downloads") {
			source := string(dl.GetStringBytes("source"))
			if source == "" {
				continue
			}
			dedupKey := dlDir + "/" + source
			if _, ok := seen[dedupKey]; ok {
				continue
			}
			seen[dedupKey] = struct{}{}
			specs = append(specs, downloadSpec{
				pkg:    pkgName,
				dlDir:  dlDir,
				source: source,
			})
		}
	})
	if len(specs) == 0 {
		return nil, errors.Wrapf(ErrInvalidShowInfo, "show-info %q declared zero downloads", showInfoPath)
	}
	slices.SortFunc(specs, func(a, b downloadSpec) int {
		if c := cmp.Compare(a.dlDir, b.dlDir); c != 0 {
			return c
		}
		return cmp.Compare(a.source, b.source)
	})
	return specs, nil
}

// copyAllRegularDownloads copies all regular download files from srcDL to dstDL
// when no show-info.json filter is provided.
func copyAllRegularDownloads(srcDL, dstDL string) (int, int64, error) {
	// Walk srcDL and copy each missing or changed regular tarball into dstDL.
	copied := 0
	var totalBytes int64
	err := filepath.WalkDir(srcDL, func(p string, d fs.DirEntry, walkErr error) error {
		// Propagate errors and recreate matching subdirectories.
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDL, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dstDL, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}

		// Copy regular tarballs when absent or size-mismatched and tally bytes.
		info, err := d.Info()
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dstDL, rel)
		if dstInfo, statErr := os.Stat(dstPath); statErr != nil || !dstInfo.Mode().IsRegular() || dstInfo.Size() != info.Size() {
			if err := copyFileBytes(p, dstPath, 0o644); err != nil {
				return err
			}
		}
		copied++
		totalBytes += info.Size()
		return nil
	})
	if err != nil {
		return 0, 0, err
	}

	// Reject empty download caches.
	if copied == 0 {
		return 0, 0, errors.Wrapf(ErrInvalidSpec, "downloads dir %q contained zero regular files", srcDL)
	}
	return copied, totalBytes, nil
}

// rejectHostHomePaths fails closed if text still contains a host /home/ path or
// unrewritten hostPrefix.
func rejectHostHomePaths(label, text, hostPrefix string) error {
	for line := range strings.Lines(text) {
		if strings.Contains(line, "/home/") {
			return errors.Wrapf(ErrInvalidSpec, "%s still contains host /home/ reference: %s", label, strings.TrimSpace(line))
		}
		if hostPrefix != "" && strings.Contains(line, hostPrefix) {
			return errors.Wrapf(ErrInvalidSpec, "%s still contains host prefix %q: %s", label, hostPrefix, strings.TrimSpace(line))
		}
	}
	return nil
}

// copyFileBytes streams src into dst with mode perm, creating parent directories.
func copyFileBytes(src, dst string, perm fs.FileMode) error {
	// Open source and create destination parent directories.
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	// Stream bytes into dst with perm and close cleanly.
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	buf := make([]byte, 256*1024)
	if _, err := io.CopyBuffer(out, in, buf); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// computeDirRegularDigest computes a deterministic SHA-256 hex digest across
// every regular file and directory under dir in sorted relative path order.
func computeDirRegularDigest(dir string) (string, error) {
	// Collect relative paths deterministically.
	var rels []string
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		// Skip root directory and record each slash-normalized relative path.
		if walkErr != nil {
			return walkErr
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	}); err != nil {
		return "", err
	}
	slices.Sort(rels)

	// Hash each entry's relative path, mode, size, and content bytes.
	h := sha256.New()
	buf := make([]byte, 256*1024)
	for _, rel := range rels {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			return "", err
		}
		_, _ = h.Write([]byte(rel + "\x00" + strconv.FormatUint(uint64(info.Mode()), 8) + "\x00"))
		if info.Mode().IsRegular() {
			_, _ = h.Write([]byte(strconv.FormatInt(info.Size(), 10) + "\x00"))
			f, err := os.Open(full)
			if err != nil {
				return "", err
			}
			_, copyErr := io.CopyBuffer(h, f, buf)
			_ = f.Close()
			if copyErr != nil {
				return "", copyErr
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// pathsOverlap reports whether a and b refer to the same path or one contains
// the other using normalized filepath.Rel checks.
func pathsOverlap(a, b string) bool {
	// Resolve both paths to clean absolute paths before checking containment.
	absA, errA := filepath.Abs(filepath.Clean(a))
	absB, errB := filepath.Abs(filepath.Clean(b))
	if errA != nil || errB != nil {
		return false
	}
	if absA == absB {
		return true
	}

	// Check containment in either direction via filepath.Rel.
	if rel, err := filepath.Rel(absA, absB); err == nil {
		clean := path.Clean(filepath.ToSlash(rel))
		if clean != ".." && !strings.HasPrefix(clean, "../") {
			return true
		}
	}
	if rel, err := filepath.Rel(absB, absA); err == nil {
		clean := path.Clean(filepath.ToSlash(rel))
		if clean != ".." && !strings.HasPrefix(clean, "../") {
			return true
		}
	}
	return false
}
