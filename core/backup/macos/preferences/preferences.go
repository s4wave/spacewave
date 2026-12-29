// Package backup_macos_preferences captures readable macOS Preferences and
// ByHost domains as XML1 plists using defaults export with (mtime, size)
// incremental reuse, and restores user-picked domains safely through cfprefsd.
package backup_macos_preferences

import (
	"cmp"
	"context"
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// Scope distinguishes portable preferences from host-scoped ByHost preferences.
type Scope string

const (
	// ScopePortable covers ~/Library/Preferences/<domain>.plist domains.
	ScopePortable Scope = "portable"
	// ScopeByHost covers ~/Library/Preferences/ByHost/<domain>.<UUID>.plist domains.
	ScopeByHost Scope = "by_host"
)

// Category classifies a preference domain for restore checklist defaults.
type Category string

const (
	// CategoryThirdParty identifies portable third-party application preferences.
	CategoryThirdParty Category = "third_party"
	// CategorySystem identifies macOS and Apple system preferences.
	CategorySystem Category = "system"
	// CategoryHostSpecific identifies hardware-scoped ByHost preferences.
	CategoryHostSpecific Category = "host_specific"
)

// discoveredPlist describes one backing plist file found during directory scanning.
type discoveredPlist struct {
	// key identifies the canonical scope and domain name.
	key DomainKey
	// path is the absolute host path of the backing plist file.
	path string
	// hostID is the extracted UUID or MAC suffix for ByHost files.
	hostID string
	// mtimeUnixNano is the backing file modification time in Unix nanoseconds.
	mtimeUnixNano int64
	// size is the backing file size in bytes.
	size int64
}

// Preferences captures and restores macOS preference domains through defaults and cfprefsd.
type Preferences struct {
	// runner executes defaults, plutil, and lsappinfo subprocesses.
	runner backup_macos.CommandRunner
}

// NewPreferences constructs a Preferences adapter backed by runner.
func NewPreferences(runner backup_macos.CommandRunner) (*Preferences, error) {
	if runner == nil {
		return nil, backup_macos.ErrNilRunner
	}
	return &Preferences{runner: runner}, nil
}

// Capture exports readable Preferences and ByHost domains as XML1, skipping unchanged domains.
func (p *Preferences) Capture(ctx context.Context, opts CaptureOptions) (*CaptureResult, error) {
	// Require a valid home directory before scanning Library/Preferences.
	if strings.TrimSpace(opts.HomeDir) == "" {
		return nil, backup_macos.ErrEmptyHomeDir
	}

	// Discover readable regular plist files across Preferences and Preferences/ByHost.
	discovered, warnings, skipped, err := discoverPreferencePlists(opts.HomeDir, opts.HostUUID)
	if err != nil {
		return nil, err
	}
	result := &CaptureResult{
		SkippedCount: skipped,
		Warnings:     warnings,
	}

	// Export only changed domains while carrying forward unchanged (mtime, size) snapshots.
	for _, entry := range discovered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if opts.IncludeDomains != nil && !opts.IncludeDomains[entry.key] {
			continue
		}

		// Reuse the previous XML export when backing file mtime and size are unchanged.
		if !opts.ForceFullExport && opts.Previous != nil {
			if prev, ok := opts.Previous[entry.key]; ok &&
				prev.SourceMtimeUnixNano == entry.mtimeUnixNano &&
				prev.SourceSize == entry.size &&
				len(prev.XML) > 0 {
				reused := prev
				if reused.Category == "" {
					reused.Category, reused.DefaultSelected = ClassifyDomain(entry.key.Scope, entry.key.Domain)
				}
				reused.SourcePath = entry.path
				result.Domains = append(result.Domains, reused)
				result.ReusedCount++
				continue
			}
		}

		// Export the live domain through defaults so cfprefsd flushes in-memory state.
		xmlBytes, exportErr := p.exportDomainXML(ctx, entry.key)
		if exportErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			result.SkippedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceExportFailed,
				Item:   formatDomainKey(entry.key),
				Detail: exportErr.Error(),
			})
			continue
		}

		// Store the normalized XML snapshot with its backing stat signature for incremental runs.
		category, defaultSelected := ClassifyDomain(entry.key.Scope, entry.key.Domain)
		result.Domains = append(result.Domains, Domain{
			Scope:               entry.key.Scope,
			Domain:              entry.key.Domain,
			Category:            category,
			DefaultSelected:     defaultSelected,
			XML:                 xmlBytes,
			SHA256:              backup_macos.DigestSHA256Hex(xmlBytes),
			SourcePath:          entry.path,
			SourceMtimeUnixNano: entry.mtimeUnixNano,
			SourceSize:          entry.size,
		})
		result.ExportedCount++
	}

	// Sort captured domains deterministically by scope and domain name.
	sortDomains(result.Domains)
	return result, nil
}

// Restore imports user-picked preference domains through defaults import without writing symlinks.
func (p *Preferences) Restore(
	ctx context.Context,
	domains []Domain,
	opts RestoreOptions,
) (*RestoreResult, error) {
	// Verify ~/Library and ~/Library/Preferences are not symlinks before restoring any domain.
	if opts.HomeDir != "" {
		libDir := filepath.Join(opts.HomeDir, "Library")
		if err := backup_macos.RejectSymlinkPath(libDir); err != nil {
			return nil, err
		}
		if err := backup_macos.RejectSymlinkPath(filepath.Join(libDir, "Preferences")); err != nil {
			return nil, err
		}
	}

	// Resolve currently running GUI apps once so each picked domain can warn accurately.
	result := &RestoreResult{
		DryRun: opts.DryRun,
	}
	runningApps := opts.RunningApps
	if runningApps == nil && !opts.SkipRunningCheck {
		apps, listErr := p.ListRunningApps(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if listErr == nil {
			runningApps = apps
		}
	}

	// Process picked domains in deterministic order.
	ordered := slices.Clone(domains)
	sortDomains(ordered)
	for _, domain := range ordered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		key := domain.Key()
		if opts.Selected != nil && !opts.Selected[key] {
			result.SkippedUnselectedCount++
			continue
		}

		// Validate domain identity and XML payload before touching cfprefsd.
		if err := ValidateDomainName(domain.Domain); err != nil {
			return nil, err
		}
		xmlBytes, err := backup_macos.NormalizePlistXML(ctx, p.runner, domain.XML)
		if err != nil {
			return nil, errors.Wrapf(err, "backup/macos/preferences: domain %s", formatDomainKey(key))
		}

		// Refuse or skip if a symlink already occupies the target plist path in Preferences.
		if opts.HomeDir != "" {
			if symErr := checkNoPreferenceSymlink(opts.HomeDir, key); symErr != nil {
				if !stderrors.Is(symErr, backup_macos.ErrSymlinkTarget) {
					return result, symErr
				}
				result.SkippedSymlinkCount++
				result.Warnings = append(result.Warnings, backup_macos.Warning{
					Code:   backup_macos.WarningCodePreferenceSymlinkSkipped,
					Item:   formatDomainKey(key),
					Detail: symErr.Error(),
				})
				if opts.FailOnSymlink {
					return result, symErr
				}
				continue
			}
		}

		// Warn when the owning app is running so cfprefsd does not race an active process.
		if isDomainRunning(domain.Domain, runningApps) {
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceAppRunning,
				Item:   formatDomainKey(key),
				Detail: "target application appears to be running; quit it before importing preferences",
			})
			if opts.SkipRunningApps {
				result.SkippedRunningCount++
				continue
			}
		}

		// Skip executing defaults import in dry-run mode.
		if opts.DryRun {
			result.PlannedCount++
			continue
		}

		// Stream the validated XML plist directly to defaults import over stdin.
		if err := p.importDomainXML(ctx, key, xmlBytes); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			result.FailedCount++
			result.Warnings = append(result.Warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceImportFailed,
				Item:   formatDomainKey(key),
				Detail: err.Error(),
			})
			continue
		}
		result.ImportedKeys = append(result.ImportedKeys, key)
	}
	return result, nil
}

// ListRunningApps queries lsappinfo to obtain the set of currently running macOS bundle IDs.
func (p *Preferences) ListRunningApps(ctx context.Context) (map[string]struct{}, error) {
	// Return an empty set when lsappinfo is unavailable on the host.
	if _, err := p.runner.LookPath("lsappinfo"); err != nil {
		return map[string]struct{}{}, nil
	}

	// Execute lsappinfo list and parse bundleID entries.
	res, err := p.runner.Run(ctx, backup_macos.CommandRequest{
		Name: "lsappinfo",
		Args: []string{"list"},
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, errors.Wrapf(err, "backup/macos/preferences: lsappinfo list failed: %s", strings.TrimSpace(string(res.Stderr)))
	}
	return ParseRunningBundleIDs(string(res.Stdout)), nil
}

// exportDomainXML runs defaults export and normalizes the output to XML1 plist.
func (p *Preferences) exportDomainXML(ctx context.Context, key DomainKey) ([]byte, error) {
	// Build portable or -currentHost defaults export arguments.
	args := []string{"export", key.Domain, "-"}
	if key.Scope == ScopeByHost {
		args = []string{"-currentHost", "export", key.Domain, "-"}
	}

	// Execute defaults export and normalize any binary plist through plutil.
	res, err := p.runner.Run(ctx, backup_macos.CommandRequest{
		Name: "defaults",
		Args: args,
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, errors.Wrapf(err, "defaults export failed: %s", strings.TrimSpace(string(res.Stderr)))
	}
	return backup_macos.NormalizePlistXML(ctx, p.runner, res.Stdout)
}

// importDomainXML streams XML1 plist bytes into defaults import over stdin.
func (p *Preferences) importDomainXML(ctx context.Context, key DomainKey, xmlBytes []byte) error {
	// Build portable or -currentHost defaults import arguments.
	args := []string{"import", key.Domain, "-"}
	if key.Scope == ScopeByHost {
		args = []string{"-currentHost", "import", key.Domain, "-"}
	}

	// Hand the plist bytes directly to cfprefsd via defaults import stdin.
	res, err := p.runner.Run(ctx, backup_macos.CommandRequest{
		Name:  "defaults",
		Args:  args,
		Stdin: xmlBytes,
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.Wrapf(err, "defaults import failed: %s", strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// ClassifyDomain returns the category and default restore tick state for a preference domain.
func ClassifyDomain(scope Scope, domain string) (Category, bool) {
	// Host-scoped ByHost domains default unticked on restore to avoid copying old hardware state.
	if scope == ScopeByHost {
		return CategoryHostSpecific, false
	}

	// Apple and macOS system domains default unticked per restore safety policy.
	low := strings.ToLower(domain)
	if strings.HasPrefix(low, "com.apple.") ||
		low == "nsglobaldomain" ||
		low == ".globalpreferences" ||
		low == "pbs" ||
		low == "loginwindow" ||
		low == "systempreferences" ||
		low == "mobilemeaccounts" ||
		low == "contextstoreagent" {
		return CategorySystem, false
	}

	// Third-party portable application domains default ticked on restore.
	return CategoryThirdParty, true
}

// ValidateDomainName rejects empty, path-like, flag-like, or control-character domain names.
func ValidateDomainName(domain string) error {
	// Reject empty, option-like, or path-traversing domain names.
	if domain == "" {
		return backup_macos.ErrEmptyDomain
	}
	if strings.HasPrefix(domain, "-") ||
		strings.ContainsAny(domain, "/\\") ||
		strings.Contains(domain, "..") {
		return errors.Wrapf(backup_macos.ErrInvalidDomain, "%q", domain)
	}

	// Reject whitespace, NUL, and any ASCII or Unicode control characters.
	for _, r := range domain {
		if r <= 0x20 || r == 0x7f || unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.Wrapf(backup_macos.ErrInvalidDomain, "%q", domain)
		}
	}
	return nil
}

// ParseByHostFilename extracts the canonical domain and host UUID or MAC suffix from a ByHost plist name.
func ParseByHostFilename(filename string) (string, string, bool) {
	// Require a .plist extension and a trailing host identifier segment.
	if !strings.HasSuffix(filename, ".plist") {
		return "", "", false
	}
	stem := strings.TrimSuffix(filename, ".plist")
	dot := strings.LastIndexByte(stem, '.')
	if dot <= 0 || dot == len(stem)-1 {
		return "", "", false
	}
	domainPart := stem[:dot]
	hostID := stem[dot+1:]
	if !isUUIDString(hostID) && !isHexMACString(hostID) {
		return "", "", false
	}
	return canonicalDomainName(domainPart), hostID, true
}

// ParseRunningBundleIDs extracts bundleID values from lsappinfo list output.
func ParseRunningBundleIDs(raw string) map[string]struct{} {
	// Scan lines for bundleID="<value>" entries and store lowercase lookup keys.
	running := make(map[string]struct{})
	for line := range strings.Lines(raw) {
		_, after, ok := strings.Cut(line, `bundleID="`)
		if !ok {
			continue
		}
		end := strings.IndexByte(after, '"')
		if end <= 0 {
			continue
		}
		id := strings.TrimSpace(after[:end])
		if id != "" {
			running[strings.ToLower(id)] = struct{}{}
		}
	}
	return running
}

// discoverPreferencePlists scans Preferences and Preferences/ByHost using one lstat per file.
func discoverPreferencePlists(homeDir string, hostUUID string) ([]discoveredPlist, []backup_macos.Warning, int, error) {
	// Verify ~/Library, ~/Library/Preferences, and ~/Library/Preferences/ByHost are not symlinks.
	libDir := filepath.Join(homeDir, "Library")
	prefsDir := filepath.Join(libDir, "Preferences")
	byHostDir := filepath.Join(prefsDir, "ByHost")
	if err := backup_macos.RejectSymlinkPath(libDir); err != nil {
		return nil, nil, 0, err
	}
	if err := backup_macos.RejectSymlinkPath(prefsDir); err != nil {
		return nil, nil, 0, err
	}
	if err := backup_macos.RejectSymlinkPath(byHostDir); err != nil {
		return nil, nil, 0, err
	}

	// Initialize the discovered domain table and warning accumulators.
	byKey := make(map[DomainKey]discoveredPlist)
	var warnings []backup_macos.Warning
	skipped := 0

	// Walk portable ~/Library/Preferences/*.plist entries.
	portableEntries, err := os.ReadDir(prefsDir)
	if err != nil && !os.IsNotExist(err) {
		if os.IsPermission(err) {
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceUnreadable,
				Item:   prefsDir,
				Detail: err.Error(),
			})
			return nil, warnings, 1, nil
		}
		return nil, nil, 0, errors.Wrap(err, "backup/macos/preferences: read Preferences directory")
	}
	for _, entry := range portableEntries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".plist") {
			continue
		}
		fullPath := filepath.Join(prefsDir, name)
		info, statErr := os.Lstat(fullPath)
		if statErr != nil {
			skipped++
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceUnreadable,
				Item:   name,
				Detail: statErr.Error(),
			})
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			skipped++
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceSymlinkSkipped,
				Item:   name,
				Detail: "skipping symbolic link in Library/Preferences",
			})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		domain := canonicalDomainName(strings.TrimSuffix(name, ".plist"))
		if ValidateDomainName(domain) != nil {
			continue
		}
		key := DomainKey{Scope: ScopePortable, Domain: domain}
		byKey[key] = discoveredPlist{
			key:           key,
			path:          fullPath,
			mtimeUnixNano: info.ModTime().UnixNano(),
			size:          info.Size(),
		}
	}

	// Walk host-scoped ~/Library/Preferences/ByHost/*.plist entries.
	byHostEntries, err := os.ReadDir(byHostDir)
	if err != nil && !os.IsNotExist(err) {
		if os.IsPermission(err) {
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceUnreadable,
				Item:   byHostDir,
				Detail: err.Error(),
			})
		} else {
			return nil, nil, 0, errors.Wrap(err, "backup/macos/preferences: read ByHost directory")
		}
	}
	for _, entry := range byHostEntries {
		name := entry.Name()
		domain, hostID, ok := ParseByHostFilename(name)
		if !ok || ValidateDomainName(domain) != nil {
			continue
		}
		fullPath := filepath.Join(byHostDir, name)
		info, statErr := os.Lstat(fullPath)
		if statErr != nil {
			skipped++
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceUnreadable,
				Item:   name,
				Detail: statErr.Error(),
			})
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			skipped++
			warnings = append(warnings, backup_macos.Warning{
				Code:   backup_macos.WarningCodePreferenceSymlinkSkipped,
				Item:   name,
				Detail: "skipping symbolic link in Library/Preferences/ByHost",
			})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		key := DomainKey{Scope: ScopeByHost, Domain: domain}
		candidate := discoveredPlist{
			key:           key,
			path:          fullPath,
			hostID:        hostID,
			mtimeUnixNano: info.ModTime().UnixNano(),
			size:          info.Size(),
		}
		if existing, exists := byKey[key]; exists && !preferByHostCandidate(existing, candidate, hostUUID) {
			continue
		}
		byKey[key] = candidate
	}

	// Collect discovered entries in deterministic order.
	discovered := make([]discoveredPlist, 0, len(byKey))
	for _, item := range byKey {
		discovered = append(discovered, item)
	}
	slices.SortFunc(discovered, func(a, b discoveredPlist) int {
		if c := cmp.Compare(a.key.Scope, b.key.Scope); c != 0 {
			return c
		}
		return cmp.Compare(a.key.Domain, b.key.Domain)
	})
	return discovered, warnings, skipped, nil
}

// checkNoPreferenceSymlink verifies that Library, Preferences, ByHost, and target plist files are not symlinks.
func checkNoPreferenceSymlink(homeDir string, key DomainKey) error {
	// Ensure Library and Preferences ancestor directories are not symlinks.
	libDir := filepath.Join(homeDir, "Library")
	if err := backup_macos.RejectSymlinkPath(libDir); err != nil {
		return err
	}
	prefsDir := filepath.Join(libDir, "Preferences")
	if err := backup_macos.RejectSymlinkPath(prefsDir); err != nil {
		return err
	}
	if key.Scope == ScopePortable {
		fileStem := domainPlistStem(key.Domain)
		return backup_macos.RejectSymlinkPath(filepath.Join(prefsDir, fileStem+".plist"))
	}

	// Check ByHost directory and any existing ByHost plist matching key.Domain.
	byHostDir := filepath.Join(prefsDir, "ByHost")
	if err := backup_macos.RejectSymlinkPath(byHostDir); err != nil {
		return err
	}
	entries, err := os.ReadDir(byHostDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errors.Wrap(err, "backup/macos/preferences: inspect ByHost directory")
	}
	for _, entry := range entries {
		domain, _, ok := ParseByHostFilename(entry.Name())
		if !ok || domain != key.Domain {
			continue
		}
		if err := backup_macos.RejectSymlinkPath(filepath.Join(byHostDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// preferByHostCandidate decides whether candidate supersedes existing for the same ByHost domain.
func preferByHostCandidate(existing discoveredPlist, candidate discoveredPlist, hostUUID string) bool {
	if hostUUID != "" {
		existingMatch := strings.EqualFold(existing.hostID, hostUUID)
		candidateMatch := strings.EqualFold(candidate.hostID, hostUUID)
		if existingMatch != candidateMatch {
			return candidateMatch
		}
	}
	if candidate.mtimeUnixNano != existing.mtimeUnixNano {
		return candidate.mtimeUnixNano > existing.mtimeUnixNano
	}
	return candidate.path > existing.path
}

// canonicalDomainName normalizes .GlobalPreferences filenames to NSGlobalDomain.
func canonicalDomainName(stem string) string {
	if stem == ".GlobalPreferences" {
		return "NSGlobalDomain"
	}
	return stem
}

// domainPlistStem maps a canonical defaults domain back to its backing filename stem.
func domainPlistStem(domain string) string {
	if domain == "NSGlobalDomain" {
		return ".GlobalPreferences"
	}
	return domain
}

// isDomainRunning reports whether domain matches a running application bundle ID.
func isDomainRunning(domain string, running map[string]struct{}) bool {
	if len(running) == 0 {
		return false
	}
	_, ok := running[strings.ToLower(domain)]
	return ok
}

// formatDomainKey formats a DomainKey for warning messages without importing fmt.
func formatDomainKey(key DomainKey) string {
	if key.Scope == ScopeByHost {
		return "ByHost/" + key.Domain
	}
	return key.Domain
}

// sortDomains sorts domains deterministically by Scope then Domain.
func sortDomains(domains []Domain) {
	slices.SortFunc(domains, func(a, b Domain) int {
		if c := cmp.Compare(a.Scope, b.Scope); c != 0 {
			return c
		}
		return cmp.Compare(a.Domain, b.Domain)
	})
}

// isUUIDString reports whether s is a standard 36-character 8-4-4-4-12 hexadecimal UUID.
func isUUIDString(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		ch := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if ch != '-' {
				return false
			}
			continue
		}
		if !isHexDigit(ch) {
			return false
		}
	}
	return true
}

// isHexMACString reports whether s is a 12-character hexadecimal MAC address suffix.
func isHexMACString(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := range len(s) {
		if !isHexDigit(s[i]) {
			return false
		}
	}
	return true
}

// isHexDigit reports whether b is an ASCII hexadecimal digit.
func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
