// Package backup_macos_launchagent captures user-authored LaunchAgent plists
// from ~/Library/LaunchAgents as XML1 and restores them atomically via
// launchctl bootstrap without creating symlinks.
package backup_macos_launchagent

import (
	"cmp"
	"context"
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// LaunchAgents captures user-authored ~/Library/LaunchAgents plists and restores them via launchctl.
type LaunchAgents struct {
	// runner executes plutil and launchctl subprocesses.
	runner backup_macos.CommandRunner
}

// NewLaunchAgents constructs a LaunchAgents adapter backed by runner.
func NewLaunchAgents(runner backup_macos.CommandRunner) (*LaunchAgents, error) {
	if runner == nil {
		return nil, backup_macos.ErrNilRunner
	}
	return &LaunchAgents{runner: runner}, nil
}

// Capture reads user-authored regular plists from ~/Library/LaunchAgents and normalizes them to XML1.
func (l *LaunchAgents) Capture(ctx context.Context, opts CaptureOptions) (*CaptureResult, error) {
	// Require a valid home directory and ensure Library and LaunchAgents are not symlinks.
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, backup_macos.ErrEmptyHomeDir
	}
	result := &CaptureResult{}
	libDir := filepath.Join(opts.HomeDir, "Library")
	if err := backup_macos.RejectSymlinkPath(libDir); err != nil {
		return nil, err
	}
	agentsDir := filepath.Join(libDir, "LaunchAgents")
	if err := backup_macos.RejectSymlinkPath(agentsDir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		if os.IsPermission(err) {
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   agentsDir,
				Detail: err.Error(),
			})
			return result, nil
		}
		return nil, errors.Wrap(err, "backup/macos/launchagent: read LaunchAgents directory")
	}

	// Inspect each .plist entry, skipping symlinks and non-regular files.
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".plist") {
			continue
		}
		fullPath := filepath.Join(agentsDir, name)
		info, statErr := os.Lstat(fullPath)
		if statErr != nil {
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   name,
				Detail: statErr.Error(),
			})
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   name,
				Detail: "skipping symlink or non-regular LaunchAgent entry",
			})
			continue
		}

		// Carry forward unchanged agent plists when mtime and size match.
		mtime := info.ModTime().UnixNano()
		size := info.Size()
		if !opts.ForceFullExport && opts.Previous != nil {
			if prev, ok := opts.Previous[name]; ok &&
				prev.SourceMtimeUnixNano == mtime &&
				prev.SourceSize == size &&
				len(prev.XML) > 0 {
				if !opts.IncludeAppleLabels && strings.HasPrefix(prev.Label, "com.apple.") {
					result.SkippedCount++
					continue
				}
				result.Agents = append(result.Agents, prev)
				result.ReusedCount++
				continue
			}
		}

		// Read the plist bytes, normalize binary plists to XML1, and extract metadata.
		raw, readErr := os.ReadFile(fullPath) //nolint:gosec // fullPath is joined from LaunchAgents dir and validated filename.
		if readErr != nil {
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   name,
				Detail: readErr.Error(),
			})
			continue
		}
		xmlBytes, normErr := backup_macos.NormalizePlistXML(ctx, l.runner, raw)
		if normErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   name,
				Detail: normErr.Error(),
			})
			continue
		}
		meta, metaErr := backup_macos.ParseLaunchAgentMetadata(xmlBytes)
		if metaErr != nil {
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   name,
				Detail: metaErr.Error(),
			})
			continue
		}
		if !opts.IncludeAppleLabels && strings.HasPrefix(meta.Label, "com.apple.") {
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   name,
				Detail: "skipping Apple system LaunchAgent label " + meta.Label,
			})
			continue
		}

		result.Agents = append(result.Agents, Agent{
			Filename:            name,
			Label:               meta.Label,
			Program:             meta.Program,
			ProgramArguments:    meta.ProgramArguments,
			XML:                 xmlBytes,
			SHA256:              backup_macos.DigestSHA256Hex(xmlBytes),
			SourceMtimeUnixNano: mtime,
			SourceSize:          size,
		})
	}

	// Sort agents deterministically by filename.
	slices.SortFunc(result.Agents, func(a, b Agent) int {
		return cmp.Compare(a.Filename, b.Filename)
	})
	return result, nil
}

// Restore writes LaunchAgent XML plists as regular files and bootstraps them into gui/<uid>.
func (l *LaunchAgents) Restore(
	ctx context.Context,
	agents []Agent,
	opts RestoreOptions,
) (*RestoreResult, error) {
	// Require a valid home directory and ensure Library and LaunchAgents are not symlinks.
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, backup_macos.ErrEmptyHomeDir
	}
	result := &RestoreResult{
		DryRun: opts.DryRun,
	}
	libDir := filepath.Join(opts.HomeDir, "Library")
	if err := backup_macos.RejectSymlinkPath(libDir); err != nil {
		return nil, err
	}
	agentsDir := filepath.Join(libDir, "LaunchAgents")
	if err := backup_macos.RejectSymlinkPath(agentsDir); err != nil {
		return nil, err
	}
	if !opts.DryRun && len(agents) > 0 {
		if err := os.MkdirAll(agentsDir, 0o750); err != nil {
			return nil, errors.Wrap(err, "backup/macos/launchagent: create LaunchAgents directory")
		}
	}

	// Resolve the GUI launchctl domain target for this user.
	uid := opts.UID
	if uid <= 0 {
		uid = os.Getuid()
	}
	guiDomain := "gui/" + strconv.Itoa(uid)

	// Validate, write, and bootstrap each agent in filename order.
	ordered := slices.Clone(agents)
	slices.SortFunc(ordered, func(a, b Agent) int {
		return cmp.Compare(a.Filename, b.Filename)
	})
	for _, agent := range ordered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := ValidateFilename(agent.Filename); err != nil {
			return nil, err
		}
		xmlBytes, err := backup_macos.NormalizePlistXML(ctx, l.runner, agent.XML)
		if err != nil {
			return nil, errors.Wrapf(err, "backup/macos/launchagent: %s", agent.Filename)
		}

		// Refuse or skip if a symlink occupies the destination plist path.
		dstPath := filepath.Join(agentsDir, agent.Filename)
		if symErr := backup_macos.RejectSymlinkPath(dstPath); symErr != nil {
			if !stderrors.Is(symErr, backup_macos.ErrSymlinkTarget) {
				return result, symErr
			}
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentSkipped,
				Item:   agent.Filename,
				Detail: symErr.Error(),
			})
			if opts.FailOnSymlink {
				return result, symErr
			}
			continue
		}
		if opts.DryRun {
			result.PlannedCount++
			continue
		}

		// Write the regular plist file atomically so launchd never sees a partial file.
		if err := writeRegularFileAtomic(agentsDir, dstPath, xmlBytes); err != nil {
			return nil, err
		}
		result.WrittenCount++
		if opts.SkipBootstrap {
			continue
		}

		// Bootstrap the agent into the user GUI launchd domain.
		if err := l.bootstrapAgent(ctx, guiDomain, dstPath, opts.ReplaceExisting); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			result.FailedBootstrapCount++
			item := agent.Label
			if item == "" {
				item = agent.Filename
			}
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodeLaunchAgentBootstrapFailed,
				Item:   item,
				Detail: err.Error(),
			})
			continue
		}
		result.BootstrappedCount++
	}
	return result, nil
}

// bootstrapAgent runs launchctl bootstrap, optionally booting out an existing loaded agent first.
func (l *LaunchAgents) bootstrapAgent(ctx context.Context, guiDomain string, plistPath string, replaceExisting bool) error {
	// Attempt direct bootstrap first.
	res, err := l.runner.Run(ctx, backup_macos.CommandRequest{
		Name: "launchctl",
		Args: []string{"bootstrap", guiDomain, plistPath},
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !replaceExisting {
		return errors.Wrapf(err, "launchctl bootstrap failed: %s", strings.TrimSpace(string(res.Stderr)))
	}

	// Boot out an already-loaded service and retry bootstrap once.
	_, bootoutErr := l.runner.Run(ctx, backup_macos.CommandRequest{
		Name: "launchctl",
		Args: []string{"bootout", guiDomain, plistPath},
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_ = bootoutErr // bootout may return non-zero if the prior service state was already unloaded.
	retryRes, retryErr := l.runner.Run(ctx, backup_macos.CommandRequest{
		Name: "launchctl",
		Args: []string{"bootstrap", guiDomain, plistPath},
	})
	if retryErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Wrapf(retryErr, "launchctl bootstrap retry failed: %s", strings.TrimSpace(string(retryRes.Stderr)))
	}
	return nil
}

// ValidateFilename checks that filename is a safe base .plist filename without path traversal or flags.
func ValidateFilename(filename string) error {
	// Reject empty, bare .plist, flag-like, or path-traversing filenames.
	if filename == "" ||
		filename == ".plist" ||
		!strings.HasSuffix(filename, ".plist") ||
		strings.HasPrefix(filename, "-") ||
		filepath.Base(filename) != filename ||
		strings.ContainsAny(filename, "/\\") ||
		strings.Contains(filename, "..") {
		return errors.Wrapf(backup_macos.ErrInvalidAgentFilename, "%q", filename)
	}

	// Reject whitespace, NUL, and any ASCII or Unicode control characters.
	for _, r := range filename {
		if r <= 0x20 || r == 0x7f || unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.Wrapf(backup_macos.ErrInvalidAgentFilename, "%q", filename)
		}
	}
	return nil
}

// writeRegularFileAtomic writes data to a temporary regular file in dir and renames it to dstPath.
func writeRegularFileAtomic(dir string, dstPath string, data []byte) error {
	// Create a private temporary file in the destination directory.
	tmpFile, err := os.CreateTemp(dir, ".spacewave-agent-*.tmp")
	if err != nil {
		return errors.Wrap(err, "backup/macos/launchagent: create temporary LaunchAgent file")
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath) // Best-effort cleanup of temp file on error path.
		}
	}()

	// Write bytes, set owner-only permissions, and close before atomic rename.
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close() // Error already captured from Write.
		return errors.Wrap(err, "backup/macos/launchagent: write temporary LaunchAgent file")
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close() // Error already captured from Chmod.
		return errors.Wrap(err, "backup/macos/launchagent: chmod temporary LaunchAgent file")
	}
	if err := tmpFile.Close(); err != nil {
		return errors.Wrap(err, "backup/macos/launchagent: close temporary LaunchAgent file")
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return errors.Wrap(err, "backup/macos/launchagent: rename LaunchAgent file")
	}
	cleanup = false
	return nil
}
