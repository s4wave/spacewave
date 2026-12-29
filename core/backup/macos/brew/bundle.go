// Package backup_macos_brew captures, validates, and restores declarative
// Homebrew Brewfiles with per-item warning reporting for deprecated formulae
// and unsigned-in Mac App Store entries.
package backup_macos_brew

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// brewBaseEnv disables Homebrew auto-update and hint noise during backup runs.
var brewBaseEnv = []string{
	"HOMEBREW_NO_AUTO_UPDATE=1",
	"HOMEBREW_NO_ENV_HINTS=1",
}

// dumpFallbackFlag maps a failing sub-dumper token in stderr to its disable flag.
type dumpFallbackFlag struct {
	// label names the sub-dumper for warning messages.
	label string
	// flag is the brew bundle dump disable switch.
	flag string
	// patterns holds lowercase stderr substrings that identify this failure.
	patterns []string
}

// dumpFallbacks lists known brew bundle dump sub-dumper failure patterns.
var dumpFallbacks = []dumpFallbackFlag{
	{
		label:    "go",
		flag:     "--no-go",
		patterns: []string{"go env gobin", "go env gopath", "mac-go:"},
	},
	{
		label:    "cargo",
		flag:     "--no-cargo",
		patterns: []string{"cargo install", "cargo --list"},
	},
	{
		label:    "uv",
		flag:     "--no-uv",
		patterns: []string{"uv tool list"},
	},
	{
		label:    "npm",
		flag:     "--no-npm",
		patterns: []string{"npm ls", "npm list"},
	},
	{
		label:    "vscode",
		flag:     "--no-vscode",
		patterns: []string{"--list-extensions"},
	},
	{
		label:    "mas",
		flag:     "--no-mas",
		patterns: []string{"mas list"},
	},
}

// Bundle captures and restores declarative Homebrew Brewfiles.
type Bundle struct {
	// runner executes brew and mas subprocesses.
	runner backup_macos.CommandRunner
}

// NewBundle constructs a Bundle backed by runner.
func NewBundle(runner backup_macos.CommandRunner) (*Bundle, error) {
	if runner == nil {
		return nil, backup_macos.ErrNilRunner
	}
	return &Bundle{runner: runner}, nil
}

// Capture dumps the installed Homebrew state into a validated Brewfile.
func (b *Bundle) Capture(ctx context.Context, opts CaptureOptions) (*CaptureResult, error) {
	// Verify that brew is available before running bundle dump.
	result := &CaptureResult{}
	if _, err := b.runner.LookPath("brew"); err != nil {
		if opts.RequireBrew {
			return nil, errors.Wrap(err, "backup/macos/brew: brew not found on PATH")
		}
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeBrewMissing,
			Item:   "brew",
			Detail: "Homebrew is not installed on PATH; skipping Brewfile capture",
		})
		return result, nil
	}

	// Run brew bundle dump with --describe and adapt cleanly for Homebrew 7+ or broken sub-dumpers.
	useDescribe := true
	var disabledFlags []string
	disabledSet := make(map[string]struct{})
	var cmdRes backup_macos.CommandResult
	var runErr error
	for range 8 {
		args := buildBrewDumpArgs(useDescribe, disabledFlags, opts.ExtraArgs)
		cmdRes, runErr = b.runner.Run(ctx, backup_macos.CommandRequest{
			Name: "brew",
			Args: args,
			Env:  brewBaseEnv,
		})
		if runErr == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		// Handle Homebrew versions where --describe is disabled because descriptions are default.
		stderrText := string(cmdRes.Stderr)
		if useDescribe && isDescribeDisabledError(stderrText) {
			useDescribe = false
			continue
		}

		// Disable a failing language sub-dumper and retry so remaining packages still capture.
		fallback, matched := detectBrewDumpFallback(stderrText, disabledSet)
		if matched {
			disabledFlags = append(disabledFlags, fallback.flag)
			disabledSet[fallback.flag] = struct{}{}
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeBrewDumpFallback,
				Item:   fallback.label,
				Detail: "retried brew bundle dump with " + fallback.flag + " after sub-dumper failure",
			})
			continue
		}
		return nil, errors.Wrapf(runErr, "backup/macos/brew: brew bundle dump failed: %s", strings.TrimSpace(stderrText))
	}
	if runErr != nil {
		return nil, errors.Wrapf(runErr, "backup/macos/brew: brew bundle dump failed after retries: %s", strings.TrimSpace(string(cmdRes.Stderr)))
	}

	// Parse and validate the dumped Brewfile so callers receive typed entries immediately.
	raw := string(cmdRes.Stdout)
	doc, err := ParseBrewfile(raw)
	if err != nil {
		return nil, err
	}
	result.Raw = raw
	result.Document = doc
	return result, nil
}

// Restore validates a Brewfile and installs its entries with per-item warning reporting.
func (b *Bundle) Restore(ctx context.Context, rawBrewfile string, opts RestoreOptions) (*RestoreResult, error) {
	// Perform the dry-run Brewfile syntax check before inspecting host tools.
	doc, err := ParseBrewfile(rawBrewfile)
	if err != nil {
		return nil, err
	}
	result := &RestoreResult{
		DryRun:   opts.DryRun,
		Document: doc,
	}

	// Verify that Homebrew is installed before planning or running installs.
	if _, err := b.runner.LookPath("brew"); err != nil {
		if opts.RequireBrew {
			return nil, errors.Wrap(err, "backup/macos/brew: brew not found on PATH")
		}
		result.Warnings = append(result.Warnings, backup_macos.Warning{
			Code:   backup_macos.WarningCodeBrewMissing,
			Item:   "brew",
			Detail: "Homebrew is not installed on PATH; install Homebrew before restoring packages",
		})
		result.SkippedCount = len(doc.Entries)
		return result, nil
	}

	// Check Mac App Store sign-in when the Brewfile contains mas entries.
	dropKinds := make(map[EntryKind]bool)
	masEntries := collectEntriesByKind(doc.Entries, KindMas)
	if len(masEntries) > 0 && !opts.SkipMasCheck {
		masWarnings, skipMas, masErr := b.checkMasStatus(ctx, masEntries)
		if masErr != nil {
			return nil, masErr
		}
		result.Warnings = append(result.Warnings, masWarnings...)
		if skipMas {
			dropKinds[KindMas] = true
			result.SkippedCount += len(masEntries)
		}
	}

	// Count installable entries and return early in dry-run mode.
	filteredRaw := FilterBrewfile(rawBrewfile, dropKinds)
	filteredDoc, err := ParseBrewfile(filteredRaw)
	if err != nil {
		return nil, err
	}
	result.PlannedCount = len(filteredDoc.Entries)
	if opts.DryRun || result.PlannedCount == 0 {
		return result, nil
	}

	// Invoke brew bundle install via stdin and classify per-item output warnings.
	args := []string{"bundle", "install", "--file=-"}
	if !opts.Upgrade {
		args = []string{"bundle", "install", "--no-upgrade", "--file=-"}
	}
	cmdRes, runErr := b.runner.Run(ctx, backup_macos.CommandRequest{
		Name:  "brew",
		Args:  args,
		Env:   brewBaseEnv,
		Stdin: []byte(filteredRaw),
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	result.ExitCode = cmdRes.ExitCode

	// Parse stdout and stderr for deprecated, disabled, mas, and failed-item warnings.
	masNames := make(map[string]struct{}, len(masEntries))
	for _, entry := range masEntries {
		masNames[entry.Name] = struct{}{}
	}
	outputWarnings := classifyBrewOutputWarnings(string(cmdRes.Stdout), string(cmdRes.Stderr), masNames)
	result.Warnings = append(result.Warnings, outputWarnings...)
	if runErr != nil {
		if len(outputWarnings) == 0 {
			detail := strings.TrimSpace(string(cmdRes.Stderr))
			if detail == "" {
				detail = runErr.Error()
			}
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeBrewInstallFailed,
				Item:   "Brewfile",
				Detail: detail,
			})
		}
		if opts.FailOnError {
			return result, errors.Wrap(runErr, "backup/macos/brew: brew bundle install failed")
		}
	}
	return result, nil
}

// checkMasStatus verifies that mas is installed and signed in before restoring App Store entries.
func (b *Bundle) checkMasStatus(ctx context.Context, masEntries []Entry) ([]backup_macos.Warning, bool, error) {
	// Emit per-item warnings when the mas CLI is not installed.
	if _, err := b.runner.LookPath("mas"); err != nil {
		warnings := make([]backup_macos.Warning, 0, len(masEntries))
		for _, entry := range masEntries {
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeMasMissing,
				Item:   entry.Name,
				Detail: "mas CLI is not installed; install mas and sign in to the Mac App Store to restore this app",
			})
		}
		return warnings, true, nil
	}

	// Run mas account to check whether an Apple Account is signed in.
	res, err := b.runner.Run(ctx, backup_macos.CommandRequest{
		Name: "mas",
		Args: []string{"account"},
	})
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	combined := strings.ToLower(strings.TrimSpace(string(res.Stdout) + "\n" + string(res.Stderr)))
	if err != nil || combined == "" || strings.Contains(combined, "not signed in") {
		warnings := make([]backup_macos.Warning, 0, len(masEntries))
		for _, entry := range masEntries {
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeMasNotSignedIn,
				Item:   entry.Name,
				Detail: "not signed in to the Mac App Store; sign in and rerun restore for this app",
			})
		}
		return warnings, true, nil
	}
	return nil, false, nil
}

// buildBrewDumpArgs builds the argument slice for brew bundle dump.
func buildBrewDumpArgs(useDescribe bool, disabledFlags []string, extraArgs []string) []string {
	// Assemble bundle dump flags with optional --describe, disabled sub-dumpers, and stdout target.
	args := make([]string, 0, 4+len(disabledFlags)+len(extraArgs))
	args = append(args, "bundle", "dump")
	if useDescribe {
		args = append(args, "--describe")
	}
	args = append(args, disabledFlags...)
	args = append(args, extraArgs...)
	args = append(args, "--file=-")
	return args
}

// isDescribeDisabledError reports whether brew rejected the --describe flag.
func isDescribeDisabledError(stderr string) bool {
	low := strings.ToLower(stderr)
	return strings.Contains(low, "--describe") &&
		(strings.Contains(low, "disabled") || strings.Contains(low, "invalid option") || strings.Contains(low, "unknown option"))
}

// detectBrewDumpFallback identifies a sub-dumper failure in stderr that has not been disabled yet.
func detectBrewDumpFallback(stderr string, disabledSet map[string]struct{}) (dumpFallbackFlag, bool) {
	low := strings.ToLower(stderr)
	for _, candidate := range dumpFallbacks {
		if _, disabled := disabledSet[candidate.flag]; disabled {
			continue
		}
		for _, pattern := range candidate.patterns {
			if strings.Contains(low, pattern) {
				return candidate, true
			}
		}
	}
	return dumpFallbackFlag{}, false
}

// collectEntriesByKind returns all entries matching kind in source order.
func collectEntriesByKind(entries []Entry, kind EntryKind) []Entry {
	var out []Entry
	for _, entry := range entries {
		if entry.Kind == kind {
			out = append(out, entry)
		}
	}
	return out
}

// classifyBrewOutputWarnings parses brew bundle install output into per-item Warning values.
func classifyBrewOutputWarnings(stdout string, stderr string, masNames map[string]struct{}) []backup_macos.Warning {
	// Combine both output streams and inspect each non-empty line once.
	var warnings []backup_macos.Warning
	seen := make(map[backup_macos.Warning]struct{})
	addWarning := func(w backup_macos.Warning) {
		if _, exists := seen[w]; exists {
			return
		}
		seen[w] = struct{}{}
		warnings = append(warnings, w)
	}

	// Scan lines for deprecated, disabled, Mac App Store, and install failure messages.
	for _, stream := range []string{stdout, stderr} {
		for line := range strings.Lines(stream) {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			low := strings.ToLower(trimmed)

			// Match deprecated and disabled package notices from Homebrew.
			if strings.Contains(low, "has been deprecated") || strings.Contains(low, "is deprecated") {
				addWarning(backup_macos.Warning{
					Code:   backup_macos.WarningCodeBrewDeprecated,
					Item:   extractBrewWarningItem(trimmed),
					Detail: trimmed,
				})
				continue
			}
			if strings.Contains(low, "has been disabled") || strings.Contains(low, "is disabled") {
				addWarning(backup_macos.Warning{
					Code:   backup_macos.WarningCodeBrewDisabled,
					Item:   extractBrewWarningItem(trimmed),
					Detail: trimmed,
				})
				continue
			}

			// Match Mac App Store sign-in errors and individual install failures.
			if strings.Contains(low, "not signed in") || strings.Contains(low, "sign in to the app store") {
				addWarning(backup_macos.Warning{
					Code:   backup_macos.WarningCodeMasNotSignedIn,
					Item:   extractBrewWarningItem(trimmed),
					Detail: trimmed,
				})
				continue
			}
			if item, ok := extractInstallingFailedItem(trimmed); ok {
				code := backup_macos.WarningCodeBrewInstallFailed
				if _, isMas := masNames[item]; isMas {
					code = backup_macos.WarningCodeMasInstallFailed
				}
				addWarning(backup_macos.Warning{
					Code:   code,
					Item:   item,
					Detail: trimmed,
				})
				continue
			}
			if strings.HasPrefix(low, "error:") {
				addWarning(backup_macos.Warning{
					Code:   backup_macos.WarningCodeBrewInstallFailed,
					Item:   extractBrewWarningItem(trimmed),
					Detail: trimmed,
				})
			}
		}
	}
	return warnings
}

// extractBrewWarningItem extracts the formula, cask, or app name from a Homebrew notice line.
func extractBrewWarningItem(line string) string {
	// Strip standard Homebrew prefixes such as Warning: or Error:.
	clean := strings.TrimSpace(line)
	for _, prefix := range []string{"Warning:", "warning:", "Error:", "error:", "Cask ", "Formula "} {
		clean = strings.TrimSpace(strings.TrimPrefix(clean, prefix))
	}

	// Prefer a quoted token if present (e.g. Cask 'foo' has been deprecated).
	if start := strings.IndexAny(clean, "'\"`"); start >= 0 {
		quote := clean[start]
		rest := clean[start+1:]
		if end := strings.IndexByte(rest, quote); end > 0 {
			return rest[:end]
		}
	}

	// Fall back to the first whitespace-delimited token.
	fields := strings.Fields(clean)
	if len(fields) == 0 {
		return "Brewfile"
	}
	return strings.Trim(fields[0], ":,.")
}

// extractInstallingFailedItem parses "Installing <name> has failed!" lines from brew bundle.
func extractInstallingFailedItem(line string) (string, bool) {
	// Match the fixed Homebrew bundle failure line wrapper and extract the item name.
	const prefix = "Installing "
	const suffix = " has failed!"
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
		return "", false
	}
	item := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, prefix), suffix))
	if item == "" {
		return "", false
	}
	return item, true
}
