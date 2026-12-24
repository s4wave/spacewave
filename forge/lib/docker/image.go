package forge_lib_docker

import (
	"regexp"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// maxImageNameLen is the longest registry and repository name a reference may
// have, without its tag and digest.
const maxImageNameLen = 255

// imageReference matches a registry reference: an optional registry host and
// port, a repository path, then an optional tag and digest. The first group is
// the name without the tag and digest.
var imageReference = regexp.MustCompile(
	`^((?:(?:` + imageHostLabel + `(?:\.` + imageHostLabel + `)*|\[[a-fA-F0-9:]+\])(?::[0-9]+)?/)?` +
		imagePathPart + `(?:/` + imagePathPart + `)*)` +
		`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?` +
		`(?:@[A-Za-z][A-Za-z0-9]*(?:[-_+.][A-Za-z][A-Za-z0-9]*)*:[0-9a-fA-F]{32,})?$`,
)

const (
	// imageHostLabel matches one dot-separated label of a registry host.
	imageHostLabel = `[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?`
	// imagePathPart matches one slash-separated part of a repository path.
	imagePathPart = `[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*`
)

// localImageTransports are the prefixes that make Podman load an image from
// the host's files or from another image store instead of a registry.
var localImageTransports = []string{
	"atomic", "containers-storage", "dir", "docker-archive", "docker-daemon",
	"oci", "oci-archive", "ostree", "sif", "tarball",
}

// validateImage requires a registry reference, which names no host file under
// Docker or Podman. A transport name is refused even where the rest would read
// as its tag, as in oci:latest.
func validateImage(image string) error {
	// Require an image without a transport.
	if image == "" {
		return errors.New("image cannot be empty")
	}
	if transport, _, ok := strings.Cut(image, ":"); ok && slices.Contains(localImageTransports, transport) {
		return errors.Errorf("image %q names the transport %s, not a registry image", image, transport)
	}

	// Require the reference grammar and its name length.
	match := imageReference.FindStringSubmatch(image)
	if match == nil {
		return errors.Errorf("image %q is not a registry reference", image)
	}
	if len(match[1]) > maxImageNameLen {
		return errors.Errorf("image name cannot be longer than %d characters", maxImageNameLen)
	}
	return nil
}
