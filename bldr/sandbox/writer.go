//go:build !js && !tinygo

package bldr_sandbox

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/go-git/go-billy/v6"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
)

// WriteBundle writes a deterministic manifest bundle (dist/, assets/,
// build.log, and bundle.pb) into outDir confined by os.OpenRoot.
//
// WriteBundle rejects symlinks, special files, and escaping paths so the
// output strictly satisfies the trusted Worker ingestion contract.
func WriteBundle(
	ctx context.Context,
	outDir string,
	built *bldr_manifest.Manifest,
	inputManifest *bldr_manifest_builder.InputManifest,
	distFS billy.Filesystem,
	assetsFS billy.Filesystem,
	logs []*SandboxBuildLog,
) (*SandboxBuildBundle, error) {
	// Validate required manifest metadata and open a confined root at outDir.
	if built == nil {
		return nil, errors.Wrap(ErrInvalidBundle, "manifest metadata is required")
	}
	if err := built.GetMeta().Validate(false); err != nil {
		return nil, errors.Wrap(ErrInvalidBundle, err.Error())
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "create sandbox output directory")
	}
	root, err := os.OpenRoot(outDir)
	if err != nil {
		return nil, errors.Wrap(err, "open confined sandbox output directory")
	}
	defer root.Close()

	// Write the dist and assets file trees and collect their sorted entry digests.
	distEntries, err := writeBillyTree(ctx, root, DistDirName, distFS)
	if err != nil {
		return nil, errors.Wrap(err, "write dist tree")
	}
	assetsEntries, err := writeBillyTree(ctx, root, AssetsDirName, assetsFS)
	if err != nil {
		return nil, errors.Wrap(err, "write assets tree")
	}

	// Sanitize and cap structured logs and write the plain build.log file.
	limits := (BundleLimits{}).Effective()
	sanitizedLogs := sanitizeLogs(logs, limits)
	if err := writeLogFile(root, sanitizedLogs, limits.MaxLogBytes); err != nil {
		return nil, errors.Wrap(err, "write build.log")
	}

	// Assemble the canonical bundle and compute its deterministic SHA-256 digest.
	deps := slices.Clone(built.GetDeps())
	slices.Sort(deps)
	deps = slices.Compact(deps)
	webPkgs := cloneWebPkgs(built.GetWebPkgs())
	bundle := &SandboxBuildBundle{
		FormatVersion: BundleFormatVersion,
		ManifestMeta:  built.GetMeta().CloneVT(),
		Entrypoint:    built.GetEntrypoint(),
		Deps:          deps,
		WebPkgs:       webPkgs,
		InputManifest: inputManifest.CloneVT(),
		DistEntries:   distEntries,
		AssetsEntries: assetsEntries,
		Logs:          sanitizedLogs,
	}
	bundle.ManifestDigest = ComputeManifestDigest(bundle)

	// Serialize and write bundle.pb inside the confined output root.
	data, err := bundle.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal sandbox build bundle")
	}
	if err := writeConfinedFile(root, BundleFileName, data, 0o644); err != nil {
		return nil, errors.Wrap(err, "write bundle.pb")
	}
	return bundle, nil
}

// writeBillyTree copies every regular file from src into root/subdir and
// returns the sorted SandboxBuildEntry list.
func writeBillyTree(
	ctx context.Context,
	root *os.Root,
	subdir string,
	src billy.Filesystem,
) ([]*SandboxBuildEntry, error) {
	// Always create the top-level dist or assets directory even when empty.
	if err := root.MkdirAll(subdir, 0o755); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, nil
	}

	// Walk src deterministically and write each regular file under root/subdir.
	var entries []*SandboxBuildEntry
	if err := walkBillyDir(ctx, src, "", 0, func(relPath string, mode fs.FileMode, data []byte) error {
		// Normalize the relative path and ensure parent directories exist in root.
		normPath, err := NormalizeRelativePath(relPath)
		if err != nil {
			return err
		}
		target := path.Join(subdir, normPath)
		if dir := path.Dir(target); dir != "." && dir != "" {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}

		// Write the regular file with normalized mode bits and record its digest.
		perm := mode.Perm()
		if perm == 0 {
			perm = 0o644
		}
		if err := writeConfinedFile(root, target, data, perm); err != nil {
			return err
		}
		entries = append(entries, &SandboxBuildEntry{
			Path:   normPath,
			Mode:   uint32(perm),
			Size:   uint64(len(data)),
			Sha256: EntryDigest(data),
		})
		return nil
	}); err != nil {
		return nil, err
	}

	// Sort entries lexicographically by slash path for deterministic hashing.
	slices.SortFunc(entries, func(a, b *SandboxBuildEntry) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	return entries, nil
}

// walkBillyDir traverses a billy filesystem in sorted entry order, rejecting
// symlinks and non-regular files.
func walkBillyDir(
	ctx context.Context,
	src billy.Filesystem,
	dir string,
	depth int,
	visit func(relPath string, mode fs.FileMode, data []byte) error,
) error {
	// Respect cancellation and directory depth bounds before listing entries.
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > DefaultMaxPathDepth {
		return errors.Wrapf(ErrLimitExceeded, "directory depth exceeds %d at %q", DefaultMaxPathDepth, dir)
	}
	readPath := dir
	if readPath == "" {
		readPath = "."
	}
	entries, err := src.ReadDir(readPath)
	if err != nil {
		if os.IsNotExist(err) && dir == "" {
			return nil
		}
		return err
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})

	// Recurse into subdirectories and visit regular files; reject symlinks.
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			return errors.Wrapf(ErrUnsafePath, "invalid directory entry %q", name)
		}
		rel := name
		if dir != "" {
			rel = dir + "/" + name
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return errors.Wrapf(ErrSymlinkNotAllowed, "symlink %q", rel)
		}
		if entry.IsDir() {
			if err := walkBillyDir(ctx, src, rel, depth+1, visit); err != nil {
				return err
			}
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		if mode&fs.ModeSymlink != 0 || !mode.IsRegular() {
			return errors.Wrapf(ErrSymlinkNotAllowed, "non-regular file %q", rel)
		}
		f, err := src.Open(rel)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(f)
		_ = f.Close()
		if readErr != nil {
			return readErr
		}
		if err := visit(rel, mode, data); err != nil {
			return err
		}
	}
	return nil
}

// writeConfinedFile writes data to relPath inside root with exact perm bits.
func writeConfinedFile(root *os.Root, relPath string, data []byte, perm fs.FileMode) error {
	f, err := root.OpenFile(relPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeLogFile writes bounded structured log lines into root/build.log.
func writeLogFile(root *os.Root, logs []*SandboxBuildLog, maxBytes int64) error {
	// Format each log line while staying within the configured log byte cap.
	var buf bytes.Buffer
	for _, entry := range logs {
		level := normalizeLogLevel(entry.GetLevel())
		msg := strings.ReplaceAll(entry.GetMessage(), "\r", "")
		line := level + ": " + msg + "\n"
		if int64(buf.Len()+len(line)) > maxBytes {
			break
		}
		buf.WriteString(line)
	}
	return writeConfinedFile(root, LogFileName, buf.Bytes(), 0o644)
}
