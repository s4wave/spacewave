// Package bldr_sandbox defines the deterministic build-bundle contract between
// the untrusted `bldr build-sandbox` runner inside a Forge sandbox and the
// trusted Forge Worker that validates and commits the built plugin manifest.
//
// Inside the sandbox, `bldr build-sandbox` reads `/workspace` (mounted
// read-only copy-on-write) and optional `/sdk`, compiles the requested plugin
// into an ephemeral local state directory without any Space World access, and
// writes `/out/dist`, `/out/assets`, `/out/build.log`, and `/out/bundle.pb`.
// The trusted Worker reads `/out` directly from its in-memory UnixFS cursor,
// enforces path, symlink, and size limits, checks the platform ID, manifest ID,
// and canonical SHA-256 digest, and commits the validated artifact to the Space
// World.
package bldr_sandbox

import (
	"cmp"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/go-git/go-billy/v6"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
)

const (
	// BundleFormatVersion is the current wire version of SandboxBuildBundle.
	BundleFormatVersion uint32 = 1

	// DefaultWorkspaceDir is the default read-only CoW source mountpoint inside the sandbox.
	DefaultWorkspaceDir = "/workspace"
	// DefaultSDKDir is the default read-only SDK mountpoint inside the sandbox.
	DefaultSDKDir = "/sdk"
	// DefaultOutDir is the default dedicated writable output mountpoint inside the sandbox.
	DefaultOutDir = "/out"
	// DefaultBldrEntrypoint is the default bldr binary path inside a toolchain root.
	DefaultBldrEntrypoint = "/usr/bin/bldr"

	// BundleFileName is the serialized SandboxBuildBundle protobuf filename under /out.
	BundleFileName = "bundle.pb"
	// LogFileName is the plain text structured build log filename under /out.
	LogFileName = "build.log"
	// DistDirName is the distribution file tree directory name under /out.
	DistDirName = "dist"
	// AssetsDirName is the static asset file tree directory name under /out.
	AssetsDirName = "assets"
)

// ValidatedBundle holds the verified plugin manifest, input provenance, and
// sanitized in-memory dist and assets trees extracted from an untrusted /out
// cursor.
type ValidatedBundle struct {
	// Bundle is the validated protobuf bundle record read from /out/bundle.pb.
	Bundle *SandboxBuildBundle
	// Manifest is the reconstructed Manifest metadata, entrypoint, deps, and web_pkgs.
	Manifest *bldr_manifest.Manifest
	// InputManifest holds the sanitized source input manifest reported by the build.
	InputManifest *bldr_manifest_builder.InputManifest
	// DistFS holds the verified regular files under /out/dist in memory.
	DistFS billy.Filesystem
	// AssetsFS holds the verified regular files under /out/assets in memory.
	AssetsFS billy.Filesystem
	// ManifestDigest is the verified 32-byte canonical SHA-256 digest.
	ManifestDigest []byte
	// Logs holds the bounded structured log entries accepted from the bundle.
	Logs []*SandboxBuildLog
}

// BuildSandboxArgs constructs the deterministic argument vector for invoking
// `bldr build-sandbox` inside the sandbox container.
func BuildSandboxArgs(
	workspaceDir string,
	sdkDir string,
	outDir string,
	configPath string,
	manifestID string,
	platformID string,
	buildType string,
) []string {
	// Default empty paths and build type to the canonical sandbox contract.
	if workspaceDir == "" {
		workspaceDir = DefaultWorkspaceDir
	}
	if sdkDir == "" {
		sdkDir = DefaultSDKDir
	}
	if outDir == "" {
		outDir = DefaultOutDir
	}
	if configPath == "" {
		configPath = "bldr.yaml"
	}
	if buildType == "" {
		buildType = string(bldr_manifest.BuildType_DEV)
	}

	// Emit the subcommand and explicit flag pairs in a stable order.
	return []string{
		"build-sandbox",
		"--workspace", workspaceDir,
		"--sdk", sdkDir,
		"--out", outDir,
		"--config", configPath,
		"--manifest-id", manifestID,
		"--platform-id", platformID,
		"--build-type", buildType,
	}
}

// NormalizeRelativePath validates and normalizes a relative slash-separated
// artifact path inside dist or assets, rejecting absolute paths, traversal,
// NUL bytes, backslashes, and non-canonical spellings.
func NormalizeRelativePath(raw string) (string, error) {
	// Reject empty strings, NUL bytes, backslashes, and absolute paths.
	if raw == "" || strings.ContainsRune(raw, 0) || strings.ContainsRune(raw, '\\') {
		return "", errors.Wrapf(ErrUnsafePath, "invalid path %q", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", errors.Wrapf(ErrUnsafePath, "absolute path %q", raw)
	}

	// Clean the slash path and require an exact canonical fs.ValidPath.
	clean := path.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != raw || !fs.ValidPath(clean) {
		return "", errors.Wrapf(ErrUnsafePath, "non-canonical or escaping path %q", raw)
	}
	return clean, nil
}

// sanitizeLogs bounds log entry count, level vocabulary, and message lengths.
func sanitizeLogs(logs []*SandboxBuildLog, limits BundleLimits) []*SandboxBuildLog {
	// Cap entry count and message length while normalizing level names.
	count := min(len(logs), limits.MaxLogEntries)
	if count <= 0 {
		return nil
	}
	out := make([]*SandboxBuildLog, 0, count)
	for _, entry := range logs[:count] {
		if entry == nil {
			continue
		}
		msg := truncateUTF8(entry.GetMessage(), limits.MaxLogMessageBytes)
		out = append(out, &SandboxBuildLog{
			Level:   normalizeLogLevel(entry.GetLevel()),
			Message: msg,
		})
	}
	return out
}

// truncateUTF8 truncates s to at most maxBytes without splitting a multi-byte
// UTF-8 rune.
func truncateUTF8(s string, maxBytes int) string {
	// Handle empty limits and strings already within the byte cap.
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}

	// Step back to the last valid UTF-8 rune start at or before maxBytes.
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// normalizeLogLevel maps arbitrary log levels to the canonical four-level set.
func normalizeLogLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return "debug"
	case "warn", "warning":
		return "warn"
	case "error", "fatal", "panic":
		return "error"
	default:
		return "info"
	}
}

// cloneWebPkgs returns a sorted deep clone of webPkgs for deterministic hashing.
func cloneWebPkgs(in []*bldr_manifest.WebPkgAssets) []*bldr_manifest.WebPkgAssets {
	// Deep-clone and sort web package declarations for canonical hashing.
	if len(in) == 0 {
		return nil
	}
	out := make([]*bldr_manifest.WebPkgAssets, 0, len(in))
	for _, wp := range in {
		if wp == nil {
			continue
		}
		cloned := wp.CloneVT()
		slices.Sort(cloned.PkgIds)
		cloned.PkgIds = slices.Compact(cloned.PkgIds)
		out = append(out, cloned)
	}
	slices.SortFunc(out, func(a, b *bldr_manifest.WebPkgAssets) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	return out
}
