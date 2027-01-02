//go:build !js

package handoff

import (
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

// EntrypointHandoffOptions carries inputs for writing an entrypoint release handoff.
type EntrypointHandoffOptions struct {
	// RootDir is the directory receiving the handoff output.
	RootDir string
	// BrowserStagingDir is the staged browser artifact directory.
	BrowserStagingDir string
	// Version is the release version string.
	Version string
	// Rev is the build revision string.
	Rev string
	// GitSHA is the source commit SHA.
	GitSHA string
	// Tag is the release tag name.
	Tag string
	// ReleaseEnvironment names the target release environment.
	ReleaseEnvironment string
	// RunID is the CI workflow run ID.
	RunID string
	// RunAttempt is the CI workflow run attempt number.
	RunAttempt string
	// SourceRepo is the source repository identifier.
	SourceRepo string
	// Workflow is the CI workflow name.
	Workflow string
}

type entrypointHandoffManifest struct {
	browserStaging []*entrypointHandoffEntry
	opts           EntrypointHandoffOptions
}

type entrypointHandoffEntry struct {
	// Path is the relative file path within the handoff root.
	Path string
	// SHA256 is the hex-encoded SHA-256 digest of the file.
	SHA256 string
	// Size is the file size in bytes.
	Size int64
}

// WriteEntrypointHandoffManifest writes manifest.json for an entrypoint handoff.
func WriteEntrypointHandoffManifest(opts EntrypointHandoffOptions) error {
	// Require the entrypoint paths, release identity, and source provenance.
	if opts.RootDir == "" {
		return errors.New("handoff root dir is required")
	}
	if opts.BrowserStagingDir == "" {
		return errors.New("browser staging dir is required")
	}
	if opts.Version == "" {
		return errors.New("version is required")
	}
	if opts.Rev == "" {
		return errors.New("rev is required")
	}
	if opts.ReleaseEnvironment == "" {
		return errors.New("release environment is required")
	}
	if opts.GitSHA == "" || opts.RunID == "" || opts.RunAttempt == "" || opts.SourceRepo == "" || opts.Workflow == "" {
		return errors.New("source provenance is required")
	}

	// Collect the browser staging entries for the release handoff.
	browserEntries, err := collectEntrypointHandoffFiles(opts.RootDir, opts.BrowserStagingDir)
	if err != nil {
		return errors.Wrap(err, "collect browser staging files")
	}
	if len(browserEntries) == 0 {
		return errors.New("browser staging files are required")
	}

	// Write the entrypoint handoff manifest with its files and provenance.
	manifest := &entrypointHandoffManifest{
		browserStaging: browserEntries,
		opts:           opts,
	}
	if err := os.WriteFile(filepath.Join(opts.RootDir, "manifest.json"), []byte(marshalEntrypointHandoffManifest(manifest)), 0o644); err != nil {
		return errors.Wrap(err, "write entrypoint handoff manifest")
	}
	return nil
}

func collectEntrypointHandoffFiles(rootDir, dir string) ([]*entrypointHandoffEntry, error) {
	var out []*entrypointHandoffEntry
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		// Propagate traversal errors and skip browser staging directories.
		if err != nil {
			return errors.Wrap(err, "walk "+path)
		}
		if entry.IsDir() {
			return nil
		}

		// Record each browser file within the browser staging root.
		file, err := buildEntrypointHandoffEntry(rootDir, path)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(file.Path, "browser-staging/") {
			return errors.New("browser staging file escaped browser-staging: " + file.Path)
		}
		out = append(out, file)
		return nil
	}); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b *entrypointHandoffEntry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return out, nil
}

func buildEntrypointHandoffEntry(rootDir, filePath string) (*entrypointHandoffEntry, error) {
	// Inspect the handoff file and reject directories and symlinks.
	info, err := os.Lstat(filePath)
	if err != nil {
		return nil, errors.Wrap(err, "stat "+filePath)
	}
	if info.IsDir() {
		return nil, errors.New("handoff entry is a directory: " + filePath)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("handoff entry must not be a symlink: " + filePath)
	}

	// Require a normalized handoff path contained in the root directory.
	rel, err := filepath.Rel(rootDir, filePath)
	if err != nil {
		return nil, errors.Wrap(err, "rel handoff path")
	}
	clean := path.Clean(filepath.ToSlash(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(rel) {
		return nil, errors.New("handoff entry escapes root: " + filePath)
	}
	if filepath.ToSlash(rel) != clean {
		return nil, errors.New("handoff entry path is not normalized: " + filePath)
	}

	// Hash the handoff file to identify its contents.
	digest, err := fileSHA256(filePath)
	if err != nil {
		return nil, err
	}
	return &entrypointHandoffEntry{
		Path:   clean,
		SHA256: digest,
		Size:   info.Size(),
	}, nil
}

func marshalEntrypointHandoffManifest(manifest *entrypointHandoffManifest) string {
	// Write the entrypoint handoff format and release identity.
	var b strings.Builder
	opts := manifest.opts
	b.WriteString("{\n")
	writeEntrypointJSONField(&b, 1, "format", "entrypoint-handoff.v1", true)
	writeEntrypointJSONField(&b, 1, "release_environment", opts.ReleaseEnvironment, true)
	writeEntrypointJSONField(&b, 1, "version", opts.Version, true)
	writeEntrypointJSONField(&b, 1, "rev", opts.Rev, true)
	writeEntrypointJSONField(&b, 1, "tag", opts.Tag, true)

	// Write the source provenance of the entrypoint release.
	writeEntrypointJSONField(&b, 1, "git_sha", opts.GitSHA, true)
	writeEntrypointJSONField(&b, 1, "run_id", opts.RunID, true)
	writeEntrypointJSONField(&b, 1, "run_attempt", opts.RunAttempt, true)
	writeEntrypointJSONField(&b, 1, "source_repo", opts.SourceRepo, true)
	writeEntrypointJSONField(&b, 1, "workflow", opts.Workflow, true)

	// Write the browser staging entries in their collected order and close
	// the handoff.
	b.WriteString("  \"browser_staging\": [\n")
	for i, entry := range manifest.browserStaging {
		b.WriteString("    ")
		writeEntrypointHandoffEntry(&b, entry)
		if i != len(manifest.browserStaging)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("  ]\n}\n")
	return b.String()
}

func writeEntrypointJSONField(b *strings.Builder, indent int, name, value string, trailing bool) {
	// Write the named handoff field as an indented JSON string.
	b.WriteString(strings.Repeat("  ", indent))
	b.WriteString(jsonString(name))
	b.WriteString(": ")
	b.WriteString(jsonString(value))
	if trailing {
		b.WriteByte(',')
	}
	b.WriteByte('\n')
}

func writeEntrypointHandoffEntry(b *strings.Builder, entry *entrypointHandoffEntry) {
	// Write the handoff entry path within its JSON record.
	b.WriteString("{")
	b.WriteString(jsonString("path"))
	b.WriteString(": ")
	b.WriteString(jsonString(entry.Path))

	// Write the handoff entry digest identifying its contents.
	b.WriteString(", ")
	b.WriteString(jsonString("sha256"))
	b.WriteString(": ")
	b.WriteString(jsonString(entry.SHA256))

	// Write the handoff entry size and close its JSON record.
	b.WriteString(", ")
	b.WriteString(jsonString("size"))
	b.WriteString(": ")
	b.WriteString(strconv.FormatInt(entry.Size, 10))
	b.WriteString("}")
}

// jsonString returns s as a JSON string. A Go quoted string is not one: JSON has
// no \x7f or \U000e0001 escape.
func jsonString(s string) string {
	var a fastjson.Arena
	return string(a.NewString(s).MarshalTo(nil))
}
