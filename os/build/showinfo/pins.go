package os_build_showinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// BuildPins captures every pinned input that authorizes package cache reuse.
type BuildPins struct {
	// GlobalConfigDigest is the digest of the merged Buildroot and SkiffOS config.
	GlobalConfigDigest string
	// BuildrootRevision is the pinned Buildroot source revision.
	BuildrootRevision string
	// SkiffOSRevision is the pinned SkiffOS source revision.
	SkiffOSRevision string
	// ContainerImageDigest is the pinned build container image digest.
	ContainerImageDigest string
	// BuildEnvDigest is the digest of the build environment and toolchain settings.
	BuildEnvDigest string
	// ResolverVersion identifies the show-info graph resolver version.
	ResolverVersion string
	// PackageConfigDigests maps package name to its package-specific config digest.
	PackageConfigDigests map[string]string
	// PatchDigests maps patch path to its content digest.
	PatchDigests map[string]string
	// HashFileDigests maps hash file path to its content digest.
	HashFileDigests map[string]string
	// SourceDigests maps download source filename to its content digest.
	SourceDigests map[string]string
}

// Validate checks that all mandatory global pins are populated.
func (p *BuildPins) Validate() error {
	// Require a non-nil pins record before reading fields.
	if p == nil {
		return errors.Wrap(ErrInvalidPins, "pins cannot be nil")
	}

	// Verify the merged config and Buildroot revision are pinned.
	if strings.TrimSpace(p.GlobalConfigDigest) == "" {
		return errors.Wrap(ErrInvalidPins, "global_config_digest is required")
	}
	if strings.TrimSpace(p.BuildrootRevision) == "" {
		return errors.Wrap(ErrInvalidPins, "buildroot_revision is required")
	}

	// Verify the build environment and resolver version are pinned.
	if strings.TrimSpace(p.BuildEnvDigest) == "" {
		return errors.Wrap(ErrInvalidPins, "build_env_digest is required")
	}
	if strings.TrimSpace(p.ResolverVersion) == "" {
		return errors.Wrap(ErrInvalidPins, "resolver_version is required")
	}
	return nil
}

// GlobalDigest returns a deterministic SHA-256 hex digest over all global pin fields.
func (p *BuildPins) GlobalDigest() string {
	// Hash all global pin strings using length-prefixed framing.
	hasher := sha256.New()
	if p != nil {
		writeHashField(hasher, "global_config_digest", p.GlobalConfigDigest)
		writeHashField(hasher, "buildroot_revision", p.BuildrootRevision)
		writeHashField(hasher, "skiffos_revision", p.SkiffOSRevision)
		writeHashField(hasher, "container_image_digest", p.ContainerImageDigest)
		writeHashField(hasher, "build_env_digest", p.BuildEnvDigest)
		writeHashField(hasher, "resolver_version", p.ResolverVersion)
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// writeHashField writes a length-prefixed key and value pair into hasher.
func writeHashField(hasher hash.Hash, key, value string) {
	// Frame the key, byte length, and value so distinct fields cannot collide.
	_, _ = hasher.Write([]byte(key))
	_, _ = hasher.Write([]byte("="))
	_, _ = hasher.Write([]byte(strconv.Itoa(len(value))))
	_, _ = hasher.Write([]byte(":"))
	_, _ = hasher.Write([]byte(value))
	_, _ = hasher.Write([]byte("\n"))
}

// writeHashBool writes a named boolean field into hasher.
func writeHashBool(hasher hash.Hash, key string, value bool) {
	writeHashField(hasher, key, strconv.FormatBool(value))
}
