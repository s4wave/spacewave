// Package os_devimage assembles the Spacewave OS development image: the root
// filesystem of a development Sandbox, with the Go, Rust, Bun, Node and Blood
// toolchains, a C compiler and Git.
package os_devimage

import (
	_ "embed"
	"encoding/hex"
	"net/url"
	"path"
	"strings"

	"github.com/pkg/errors"
)

// lockAmd64 is the lock os/devimage/gen writes.
//
//go:embed lock-amd64.json
var lockAmd64 []byte

// maxArtifacts bounds the number of downloads of one image.
const maxArtifacts = 2000

// DefaultLock returns the lock of the current amd64 image, the only architecture
// the image has so far.
func DefaultLock() (*Lock, error) {
	lock := &Lock{}
	if err := lock.UnmarshalJSON(lockAmd64); err != nil {
		return nil, errors.Wrap(err, "devimage: read lock")
	}
	return lock, lock.Validate()
}

// Validate checks that the lock pins at least one download and that each has an
// https URL, a digest, a format and paths inside the archive and the image.
func (l *Lock) Validate() error {
	// Bound the list.
	if len(l.GetArtifacts()) == 0 {
		return errors.New("devimage: lock has no artifacts")
	}
	if len(l.GetArtifacts()) > maxArtifacts {
		return errors.Errorf("devimage: lock has more than %d artifacts", maxArtifacts)
	}

	// Check each download.
	for _, a := range l.GetArtifacts() {
		if a.GetName() == "" {
			return errors.New("devimage: artifact has no name")
		}
		if err := a.Validate(); err != nil {
			return errors.Wrapf(err, "devimage: artifact %s", a.GetName())
		}
	}
	return nil
}

// Validate checks one download's URL, digest, format and paths.
func (a *Artifact) Validate() error {
	// Require a secure URL and a digest to check it against.
	target, err := url.Parse(a.GetUrl())
	if err != nil {
		return err
	}
	if target.Scheme != "https" || target.Host == "" {
		return errors.Errorf("url %q is not an https URL", a.GetUrl())
	}
	if sum, err := hex.DecodeString(a.GetSha256()); err != nil || len(sum) != 32 || strings.ToLower(a.GetSha256()) != a.GetSha256() {
		return errors.Errorf("sha256 %q is not a lowercase SHA-256", a.GetSha256())
	}

	// Require a known format and plain relative directories.
	if _, ok := ArtifactFormat_name[int32(a.GetFormat())]; !ok || a.GetFormat() == ArtifactFormat_ARTIFACT_FORMAT_UNKNOWN {
		return errors.Errorf("unknown format %s", a.GetFormat().String())
	}
	for _, dir := range []string{a.GetPrefix(), a.GetTarget()} {
		if dir != "" && (path.Clean("/"+dir) != "/"+dir) {
			return errors.Errorf("directory %q is not a clean relative path", dir)
		}
	}
	return nil
}
