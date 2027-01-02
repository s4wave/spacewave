package s4wave_sandbox_devcache

import (
	"strings"

	"github.com/pkg/errors"
)

// maxOfflineDetailBytes caps the diagnostic line quoted inside an actionable
// offline cache-miss error.
const maxOfflineDetailBytes = 240

// ClassifyOfflineError inspects sandbox build output from an offline
// (NETWORK_MODE_NONE) run and returns an actionable error wrapping
// ErrOfflineDependencyMissing when Go or Bun failed because a required
// dependency was absent from the mounted devcache volumes. It returns nil for
// ordinary compile, syntax, or runtime failures.
func ClassifyOfflineError(output, repoKey string) error {
	// Return nil immediately when no diagnostic output was captured.
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return nil
	}

	// Match deterministic Go and Bun offline/cache-miss diagnostics line by line.
	tool, detail := matchOfflineDependencyLine(trimmed)
	if tool == "" {
		return nil
	}
	if len(detail) > maxOfflineDetailBytes {
		detail = strings.ToValidUTF8(detail[:maxOfflineDetailBytes], "") + "..."
	}

	// Build an actionable remediation message naming the repository and fill command.
	target := "this repository"
	if repoKey != "" {
		target = "repository " + repoKey
	}
	return errors.Wrapf(
		ErrOfflineDependencyMissing,
		"%s dependency missing offline (%s); populate devcache for %s with \"spacewave sandbox fill-cache\" (go-mod, go-build, bun, bldr-web-pkgs) before retrying",
		tool,
		detail,
		target,
	)
}

// matchOfflineDependencyLine scans build output for known Go and Bun offline
// dependency resolution errors and returns the tool label and best diagnostic line.
func matchOfflineDependencyLine(output string) (string, string) {
	// Track whether the output mentions downloading or resolving packages so
	// generic network errors on a subsequent line still classify accurately.
	lowerAll := strings.ToLower(output)
	hasGoDownload := strings.Contains(lowerAll, "go: downloading") ||
		strings.Contains(lowerAll, "proxy.golang.org") ||
		strings.Contains(lowerAll, "sum.golang.org")
	hasBunInstall := strings.Contains(lowerAll, "bun install") ||
		strings.Contains(lowerAll, "bun add") ||
		strings.Contains(lowerAll, "registry.npmjs.org") ||
		strings.Contains(lowerAll, "failed to resolve")

	// Inspect each line for an explicit cache-miss or offline network refusal.
	for line := range strings.Lines(output) {
		clean := strings.TrimSpace(line)
		if clean == "" {
			continue
		}
		lower := strings.ToLower(clean)

		// Match Go offline module lookup errors.
		if strings.Contains(lower, "module lookup disabled by goproxy=off") ||
			strings.Contains(lower, "lookup disabled via goproxy=off") ||
			strings.Contains(lower, "sumdb lookup disabled by gosumdb=off") ||
			strings.Contains(lower, "missing go.sum entry") {
			return "go", clean
		}
		if hasGoDownload && isOfflineNetworkError(lower) {
			return "go", clean
		}

		// Match Bun offline cache-miss and registry network refusal errors.
		if strings.Contains(lower, "--offline:") ||
			strings.Contains(lower, "is not in the cache") ||
			strings.Contains(lower, "dnsresolvefailed") ||
			strings.Contains(lower, "failedtoopensocket") {
			return "bun", clean
		}
		if hasBunInstall && (strings.Contains(lower, "not found in cache") || isOfflineNetworkError(lower)) {
			return "bun", clean
		}
	}
	return "", ""
}

// isOfflineNetworkError reports whether a lowercased diagnostic line describes
// a blocked DNS lookup or socket connection typical of NETWORK_MODE_NONE.
func isOfflineNetworkError(lower string) bool {
	return strings.Contains(lower, "no such host") ||
		strings.Contains(lower, "network is unreachable") ||
		strings.Contains(lower, "temporary failure in name resolution") ||
		strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "connectionrefused") ||
		strings.Contains(lower, "econnrefused") ||
		strings.Contains(lower, "enotfound") ||
		strings.Contains(lower, "unable to connect") ||
		strings.Contains(lower, "dial tcp")
}
