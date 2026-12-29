// Package backup_macos_toolchain captures and restores declarative language
// toolchain version manifests for Go, Rust, uv/Python, and Bun/Node.
package backup_macos_toolchain

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// Kind identifies a language toolchain captured in a Manifest.
type Kind string

const (
	// KindGo identifies the Go compiler and environment.
	KindGo Kind = "go"
	// KindRust identifies rustup toolchains, targets, and cargo binaries.
	KindRust Kind = "rust"
	// KindUV identifies uv Python tools and python3 version.
	KindUV Kind = "uv"
	// KindBun identifies Bun, Node, and global Bun packages.
	KindBun Kind = "bun"
)

// Toolchains captures and restores declarative language toolchain version manifests.
type Toolchains struct {
	// runner executes language toolchain CLI probes and installers.
	runner backup_macos.CommandRunner
}

// NewToolchains constructs a Toolchains adapter backed by runner.
func NewToolchains(runner backup_macos.CommandRunner) (*Toolchains, error) {
	if runner == nil {
		return nil, backup_macos.ErrNilRunner
	}
	return &Toolchains{runner: runner}, nil
}

// Capture probes Go, Rust, uv/Python, and Bun/Node toolchains on the host.
func (t *Toolchains) Capture(ctx context.Context) (*Manifest, error) {
	// Probe each language toolchain independently so one missing tool never blocks others.
	manifest := &Manifest{
		Records: make([]Record, 0, 4),
	}

	// Capture the Go toolchain version and selected go env settings.
	goRec, goWarns, err := t.captureGo(ctx)
	if err != nil {
		return nil, err
	}
	manifest.Records = append(manifest.Records, goRec)
	manifest.Warnings = append(manifest.Warnings, goWarns...)

	// Capture rustup toolchains, targets, and cargo-installed binaries.
	rustRec, rustWarns, err := t.captureRust(ctx)
	if err != nil {
		return nil, err
	}
	manifest.Records = append(manifest.Records, rustRec)
	manifest.Warnings = append(manifest.Warnings, rustWarns...)

	// Capture uv version, uv tools, and python3 version.
	uvRec, uvWarns, err := t.captureUV(ctx)
	if err != nil {
		return nil, err
	}
	manifest.Records = append(manifest.Records, uvRec)
	manifest.Warnings = append(manifest.Warnings, uvWarns...)

	// Capture Bun version, Node version, and global Bun packages.
	bunRec, bunWarns, err := t.captureBun(ctx)
	if err != nil {
		return nil, err
	}
	manifest.Records = append(manifest.Records, bunRec)
	manifest.Warnings = append(manifest.Warnings, bunWarns...)

	return manifest, nil
}

// Restore installs recorded toolchains and global tools while warning on missing binaries or item failures.
func (t *Toolchains) Restore(ctx context.Context, manifest *Manifest, opts RestoreOptions) (*RestoreResult, error) {
	// Return an empty result when the manifest is nil or has no records.
	result := &RestoreResult{
		DryRun: opts.DryRun,
	}
	if manifest == nil {
		return result, nil
	}

	// Process each toolchain record in manifest order.
	for _, rec := range manifest.Records {
		if !rec.Available {
			continue
		}
		switch rec.Kind {
		case KindGo:
			if err := t.restoreGo(ctx, rec, result); err != nil {
				return nil, err
			}
		case KindRust:
			if err := t.restoreRust(ctx, rec, opts, result); err != nil {
				return nil, err
			}
		case KindUV:
			if err := t.restoreUV(ctx, rec, opts, result); err != nil {
				return nil, err
			}
		case KindBun:
			if err := t.restoreBun(ctx, rec, opts, result); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

// captureGo probes go version and non-empty environment keys.
func (t *Toolchains) captureGo(ctx context.Context) (Record, []backup_macos.Warning, error) {
	// Skip Go capture with a warning when go is not on PATH.
	rec := Record{Kind: KindGo}
	if _, err := t.runner.LookPath("go"); err != nil {
		return rec, []backup_macos.Warning{{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "go",
			Detail: "go is not installed on PATH",
		}}, nil
	}

	// Read go version to confirm the executable works.
	var warnings []backup_macos.Warning
	verRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "go", Args: []string{"version"}})
	if ctx.Err() != nil {
		return rec, nil, ctx.Err()
	}
	if err != nil {
		warnings = append(warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "go",
			Detail: firstLineOrError(verRes.Stderr, err),
		})
		return rec, warnings, nil
	}
	rec.Available = true
	rec.Version = strings.TrimSpace(string(verRes.Stdout))

	// Capture key Go environment variables that describe toolchain settings.
	envKeys := []string{"CGO_ENABLED", "GOARCH", "GOOS", "GOPRIVATE", "GOVERSION"}
	envArgs := append([]string{"env"}, envKeys...)
	envRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "go", Args: envArgs})
	if ctx.Err() != nil {
		return rec, nil, ctx.Err()
	}
	if err != nil {
		warnings = append(warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "go env",
			Detail: firstLineOrError(envRes.Stderr, err),
		})
		return rec, warnings, nil
	}
	lines := splitNonEmptyLinesPreserveEmpty(string(envRes.Stdout), len(envKeys))
	for i, key := range envKeys {
		if i < len(lines) && lines[i] != "" {
			rec.Env = append(rec.Env, EnvSetting{Key: key, Value: lines[i]})
		}
	}
	return rec, warnings, nil
}

// captureRust probes rustup toolchains, installed targets, and cargo binaries.
func (t *Toolchains) captureRust(ctx context.Context) (Record, []backup_macos.Warning, error) {
	// Check whether rustup or cargo is present on PATH.
	rec := Record{Kind: KindRust}
	_, rustupErr := t.runner.LookPath("rustup")
	_, cargoErr := t.runner.LookPath("cargo")
	if rustupErr != nil && cargoErr != nil {
		return rec, []backup_macos.Warning{{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "rust",
			Detail: "neither rustup nor cargo is installed on PATH",
		}}, nil
	}

	// Capture rustup version, toolchains, and targets when rustup is available.
	var warnings []backup_macos.Warning
	if rustupErr == nil {
		rec.Available = true
		if verRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "rustup", Args: []string{"--version"}}); err == nil {
			rec.Version = firstNonEmptyLine(string(verRes.Stdout))
		} else if ctx.Err() != nil {
			return rec, nil, ctx.Err()
		}

		tcRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "rustup", Args: []string{"toolchain", "list"}})
		if ctx.Err() != nil {
			return rec, nil, ctx.Err()
		}
		if err != nil {
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeToolchainCommandFailed,
				Item:   "rustup toolchain list",
				Detail: firstLineOrError(tcRes.Stderr, err),
			})
		} else {
			rec.Toolchains = parseRustupList(string(tcRes.Stdout))
		}

		targetRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "rustup", Args: []string{"target", "list", "--installed"}})
		if ctx.Err() != nil {
			return rec, nil, ctx.Err()
		}
		if err != nil {
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeToolchainCommandFailed,
				Item:   "rustup target list",
				Detail: firstLineOrError(targetRes.Stderr, err),
			})
		} else {
			rec.Targets = parseRustupList(string(targetRes.Stdout))
		}
	}

	// Capture cargo-installed binaries when cargo is available.
	if cargoErr == nil {
		rec.Available = true
		cargoRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "cargo", Args: []string{"install", "--list"}})
		if ctx.Err() != nil {
			return rec, nil, ctx.Err()
		}
		if err != nil {
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeToolchainCommandFailed,
				Item:   "cargo install --list",
				Detail: firstLineOrError(cargoRes.Stderr, err),
			})
		} else {
			rec.Packages = parseCargoInstallList(string(cargoRes.Stdout))
		}
	}
	return rec, warnings, nil
}

// captureUV probes uv version, installed uv tools, and python3 version.
func (t *Toolchains) captureUV(ctx context.Context) (Record, []backup_macos.Warning, error) {
	// Skip uv capture with a warning when uv is not on PATH.
	rec := Record{Kind: KindUV}
	if _, err := t.runner.LookPath("uv"); err != nil {
		return rec, []backup_macos.Warning{{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "uv",
			Detail: "uv is not installed on PATH",
		}}, nil
	}

	// Capture uv version and installed uv tool list.
	var warnings []backup_macos.Warning
	verRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "uv", Args: []string{"--version"}})
	if ctx.Err() != nil {
		return rec, nil, ctx.Err()
	}
	if err != nil {
		warnings = append(warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "uv",
			Detail: firstLineOrError(verRes.Stderr, err),
		})
		return rec, warnings, nil
	}
	rec.Available = true
	rec.Version = firstNonEmptyLine(string(verRes.Stdout))

	// List installed uv tools.
	toolRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "uv", Args: []string{"tool", "list"}})
	if ctx.Err() != nil {
		return rec, nil, ctx.Err()
	}
	if err != nil {
		warnings = append(warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "uv tool list",
			Detail: firstLineOrError(toolRes.Stderr, err),
		})
	} else {
		rec.Packages = parseUVToolList(string(toolRes.Stdout))
	}

	// Record python3 version as companion runtime metadata when available.
	if _, pyErr := t.runner.LookPath("python3"); pyErr == nil {
		pyRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "python3", Args: []string{"--version"}})
		if ctx.Err() != nil {
			return rec, nil, ctx.Err()
		}
		if err == nil {
			rec.SecondaryVersion = firstNonEmptyLine(string(pyRes.Stdout))
		}
	}
	return rec, warnings, nil
}

// captureBun probes Bun version, Node version, and global Bun packages.
func (t *Toolchains) captureBun(ctx context.Context) (Record, []backup_macos.Warning, error) {
	// Skip Bun capture with a warning when bun is not on PATH.
	rec := Record{Kind: KindBun}
	if _, err := t.runner.LookPath("bun"); err != nil {
		return rec, []backup_macos.Warning{{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "bun",
			Detail: "bun is not installed on PATH",
		}}, nil
	}

	// Read bun version and global package listing.
	var warnings []backup_macos.Warning
	verRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "bun", Args: []string{"--version"}})
	if ctx.Err() != nil {
		return rec, nil, ctx.Err()
	}
	if err != nil {
		warnings = append(warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "bun",
			Detail: firstLineOrError(verRes.Stderr, err),
		})
		return rec, warnings, nil
	}
	rec.Available = true
	rec.Version = firstNonEmptyLine(string(verRes.Stdout))

	// List global Bun packages when available.
	lsRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "bun", Args: []string{"pm", "ls", "-g"}})
	if ctx.Err() != nil {
		return rec, nil, ctx.Err()
	}
	if err != nil {
		warnings = append(warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "bun pm ls -g",
			Detail: firstLineOrError(lsRes.Stderr, err),
		})
	} else {
		rec.Packages = parseBunGlobalList(string(lsRes.Stdout))
	}

	// Record node version as companion runtime metadata when available.
	if _, nodeErr := t.runner.LookPath("node"); nodeErr == nil {
		nodeRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "node", Args: []string{"--version"}})
		if ctx.Err() != nil {
			return rec, nil, ctx.Err()
		}
		if err == nil {
			rec.SecondaryVersion = firstNonEmptyLine(string(nodeRes.Stdout))
		}
	}
	return rec, warnings, nil
}

// restoreGo checks Go availability and reports a version mismatch warning if needed.
func (t *Toolchains) restoreGo(ctx context.Context, rec Record, result *RestoreResult) error {
	// Warn when Go is missing on the destination Mac.
	if _, err := t.runner.LookPath("go"); err != nil {
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "go",
			Detail: "go is not installed on PATH; install Go via Homebrew or golang.org",
		})
		return nil
	}
	if rec.Version == "" || result.DryRun {
		return nil
	}

	// Compare the installed Go version against the captured version.
	verRes, err := t.runner.Run(ctx, backup_macos.CommandRequest{Name: "go", Args: []string{"version"}})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "go",
			Detail: firstLineOrError(verRes.Stderr, err),
		})
		return nil
	}
	installed := strings.TrimSpace(string(verRes.Stdout))
	if installed != rec.Version {
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   "go",
			Detail: "installed Go version " + installed + " differs from captured " + rec.Version,
		})
	}
	return nil
}

// restoreRust installs recorded rustup toolchains, targets, and cargo binaries.
func (t *Toolchains) restoreRust(
	ctx context.Context,
	rec Record,
	opts RestoreOptions,
	result *RestoreResult,
) error {
	// Validate all Rust toolchain channels, targets, and package specs before running commands.
	for _, tc := range rec.Toolchains {
		if err := ValidateToken(tc); err != nil {
			return err
		}
	}
	for _, target := range rec.Targets {
		if err := ValidateToken(target); err != nil {
			return err
		}
	}
	for _, pkg := range rec.Packages {
		if err := validatePackageSpec(pkg, opts.PinVersions); err != nil {
			return err
		}
	}

	// Restore rustup toolchains and targets when rustup is available.
	if len(rec.Toolchains) > 0 || len(rec.Targets) > 0 {
		if _, err := t.runner.LookPath("rustup"); err != nil {
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeToolchainMissing,
				Item:   "rustup",
				Detail: "rustup is not installed on PATH; skipping Rust toolchains and targets",
			})
		} else {
			for _, tc := range rec.Toolchains {
				req := backup_macos.CommandRequest{Name: "rustup", Args: []string{"toolchain", "install", "--", tc}}
				if err := t.runRestoreCommand(ctx, req, tc, opts.DryRun, result); err != nil {
					return err
				}
			}
			for _, target := range rec.Targets {
				req := backup_macos.CommandRequest{Name: "rustup", Args: []string{"target", "add", "--", target}}
				if err := t.runRestoreCommand(ctx, req, target, opts.DryRun, result); err != nil {
					return err
				}
			}
		}
	}

	// Restore cargo-installed binaries when cargo is available.
	if len(rec.Packages) == 0 {
		return nil
	}
	if _, err := t.runner.LookPath("cargo"); err != nil {
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "cargo",
			Detail: "cargo is not installed on PATH; skipping Cargo packages",
		})
		return nil
	}
	for _, pkg := range rec.Packages {
		args := []string{"install"}
		if opts.PinVersions && pkg.Version != "" {
			args = append(args, "--version", pkg.Version)
		}
		args = append(args, "--", pkg.Name)
		req := backup_macos.CommandRequest{Name: "cargo", Args: args}
		if err := t.runRestoreCommand(ctx, req, pkg.Name, opts.DryRun, result); err != nil {
			return err
		}
	}
	return nil
}

// restoreUV installs recorded uv tools.
func (t *Toolchains) restoreUV(
	ctx context.Context,
	rec Record,
	opts RestoreOptions,
	result *RestoreResult,
) error {
	// Validate all uv package specs before checking PATH or running commands.
	if len(rec.Packages) == 0 {
		return nil
	}
	for _, pkg := range rec.Packages {
		if err := validatePackageSpec(pkg, opts.PinVersions); err != nil {
			return err
		}
	}
	if _, err := t.runner.LookPath("uv"); err != nil {
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "uv",
			Detail: "uv is not installed on PATH; skipping uv tools",
		})
		return nil
	}

	// Install each recorded uv tool independently with an end-of-options guard.
	for _, pkg := range rec.Packages {
		spec := pkg.Name
		if opts.PinVersions && pkg.Version != "" {
			spec = pkg.Name + "==" + pkg.Version
		}
		req := backup_macos.CommandRequest{Name: "uv", Args: []string{"tool", "install", "--", spec}}
		if err := t.runRestoreCommand(ctx, req, pkg.Name, opts.DryRun, result); err != nil {
			return err
		}
	}
	return nil
}

// restoreBun installs recorded global Bun packages.
func (t *Toolchains) restoreBun(
	ctx context.Context,
	rec Record,
	opts RestoreOptions,
	result *RestoreResult,
) error {
	// Validate all Bun package specs before checking PATH or running commands.
	if len(rec.Packages) == 0 {
		return nil
	}
	for _, pkg := range rec.Packages {
		if err := validatePackageSpec(pkg, opts.PinVersions); err != nil {
			return err
		}
	}
	if _, err := t.runner.LookPath("bun"); err != nil {
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainMissing,
			Item:   "bun",
			Detail: "bun is not installed on PATH; skipping global Bun packages",
		})
		return nil
	}

	// Install each recorded global Bun package independently with an end-of-options guard.
	for _, pkg := range rec.Packages {
		spec := pkg.Name
		if opts.PinVersions && pkg.Version != "" {
			spec = pkg.Name + "@" + pkg.Version
		}
		req := backup_macos.CommandRequest{Name: "bun", Args: []string{"add", "-g", "--", spec}}
		if err := t.runRestoreCommand(ctx, req, pkg.Name, opts.DryRun, result); err != nil {
			return err
		}
	}
	return nil
}

// runRestoreCommand records req in PlannedCommands and executes it unless dryRun is set.
func (t *Toolchains) runRestoreCommand(
	ctx context.Context,
	req backup_macos.CommandRequest,
	item string,
	dryRun bool,
	result *RestoreResult,
) error {
	// Record every planned command so dry-run callers and tests can inspect the exact plan.
	result.PlannedCommands = append(result.PlannedCommands, req)
	if dryRun {
		return nil
	}

	// Execute the command and record a per-item warning on non-cancellation failure.
	res, err := t.runner.Run(ctx, req)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		result.FailedCount++
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeToolchainCommandFailed,
			Item:   item,
			Detail: firstLineOrError(res.Stderr, err),
		})
		return nil
	}
	result.ExecutedCount++
	return nil
}

// parseRustupList parses lines from rustup toolchain list or target list into sorted names.
func parseRustupList(raw string) []string {
	var out []string
	for line := range strings.Lines(raw) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "no ") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) > 0 {
			out = append(out, fields[0])
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// parseCargoInstallList parses top-level crate headers from cargo install --list.
func parseCargoInstallList(raw string) []Package {
	var pkgs []Package
	for line := range strings.Lines(raw) {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 2 {
			continue
		}
		version := strings.TrimPrefix(strings.TrimSuffix(fields[1], ":"), "v")
		pkgs = append(pkgs, Package{
			Name:    fields[0],
			Version: version,
		})
	}
	sortPackages(pkgs)
	return pkgs
}

// parseUVToolList parses top-level tool headers from uv tool list.
func parseUVToolList(raw string) []Package {
	var pkgs []Package
	for line := range strings.Lines(raw) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(strings.ToLower(trimmed), "no tools") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		version := ""
		if len(fields) >= 2 {
			version = strings.TrimPrefix(fields[1], "v")
		}
		pkgs = append(pkgs, Package{
			Name:    fields[0],
			Version: version,
		})
	}
	sortPackages(pkgs)
	return pkgs
}

// parseBunGlobalList parses tree output from bun pm ls -g into sorted package entries.
func parseBunGlobalList(raw string) []Package {
	// Walk tree lines and extract <name>@<version> tokens.
	var pkgs []Package
	for line := range strings.Lines(raw) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		_, after, ok := strings.Cut(trimmed, "── ")
		if !ok {
			continue
		}
		spec := strings.TrimSpace(after)
		at := strings.LastIndex(spec, "@")
		if at <= 0 {
			continue
		}
		pkgs = append(pkgs, Package{
			Name:    spec[:at],
			Version: spec[at+1:],
		})
	}
	sortPackages(pkgs)
	return pkgs
}

// sortPackages sorts packages deterministically by Name then Version.
func sortPackages(pkgs []Package) {
	slices.SortFunc(pkgs, func(a, b Package) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Version, b.Version)
	})
}

// splitNonEmptyLinesPreserveEmpty splits raw into at most expected lines without dropping empty entries.
func splitNonEmptyLinesPreserveEmpty(raw string, expected int) []string {
	// Strip trailing newlines and return nil when stdout is completely empty.
	trimmed := strings.TrimRight(raw, "\r\n")
	if trimmed == "" {
		return nil
	}

	// Preserve positional empty lines while trimming carriage returns.
	parts := strings.Split(trimmed, "\n")
	out := make([]string, 0, min(len(parts), expected))
	for _, part := range parts {
		out = append(out, strings.TrimRight(part, "\r"))
	}
	return out
}

// firstNonEmptyLine returns the first trimmed non-empty line in raw.
func firstNonEmptyLine(raw string) string {
	for line := range strings.Lines(raw) {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// firstLineOrError returns the first non-empty stderr line, falling back to err.Error().
func firstLineOrError(stderr []byte, err error) string {
	if line := firstNonEmptyLine(string(stderr)); line != "" {
		return line
	}
	return err.Error()
}

// ValidateToken rejects empty, flag-like, whitespace, NUL, or control-character toolchain arguments.
func ValidateToken(val string) error {
	// Reject empty or option-prefixed values immediately.
	if val == "" || strings.HasPrefix(val, "-") {
		return errors.Wrapf(backup_macos.ErrInvalidToolchainSpec, "%q", val)
	}

	// Reject whitespace, NUL, and any ASCII or Unicode control characters.
	for _, r := range val {
		if r <= 0x20 || r == 0x7f || unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.Wrapf(backup_macos.ErrInvalidToolchainSpec, "%q", val)
		}
	}
	return nil
}

// validatePackageSpec validates a package name and optional pinned version before restore.
func validatePackageSpec(pkg Package, pinVersions bool) error {
	if err := ValidateToken(pkg.Name); err != nil {
		return err
	}
	if pinVersions && pkg.Version != "" {
		if err := ValidateToken(pkg.Version); err != nil {
			return err
		}
	}
	return nil
}
