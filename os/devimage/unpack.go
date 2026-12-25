package os_devimage

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/pkg/errors"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
)

// maxImageBytes bounds the unpacked size of the image, so that a small archive
// cannot fill the Worker's disk.
const maxImageBytes = 8 << 30

// installerManifest is a file each Rust component archive carries for its own
// installer. The image leaves it out.
const installerManifest = "manifest.in"

// unpacker writes archives into one image root. Every path goes through os.Root,
// so no entry or link of an archive can reach outside it.
type unpacker struct {
	// root is the image's root directory.
	root *os.Root
	// remaining is how many more bytes the image may hold.
	remaining int64
}

// unpack writes the verified download in file, of size bytes, into the root.
func (u *unpacker) unpack(a *Artifact, file io.ReaderAt, size int64) error {
	// Open the archive's tar stream, or walk the zip.
	src := io.NewSectionReader(file, 0, size)
	switch a.GetFormat() {
	case ArtifactFormat_ARTIFACT_FORMAT_DEB:
		raw, err := io.ReadAll(src)
		if err != nil {
			return err
		}
		deb, err := os_sources_debian.ParseDebArchive(raw)
		if err != nil {
			return err
		}
		return u.unpackTar(a, bytes.NewReader(deb.DataTarRaw))
	case ArtifactFormat_ARTIFACT_FORMAT_TAR_GZ:
		gz, err := gzip.NewReader(src)
		if err != nil {
			return err
		}
		defer gz.Close() //nolint:errcheck
		return u.unpackTar(a, gz)
	case ArtifactFormat_ARTIFACT_FORMAT_ZIP:
		return u.unpackZip(a, src, size)
	}
	return errors.Errorf("unknown format %s", a.GetFormat().String())
}

// unpackTar writes each entry of the tar archive src below a's prefix.
func (u *unpacker) unpackTar(a *Artifact, src io.Reader) error {
	archive := tar.NewReader(src)
	for {
		// Place the entry.
		hdr, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		dest, ok := a.place(hdr.Name)
		if !ok {
			continue
		}

		// Write it by type.
		mode := hdr.FileInfo().Mode()
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = u.mkdir(dest, mode)
		case tar.TypeReg:
			err = u.writeFile(dest, mode, archive)
		case tar.TypeSymlink:
			err = u.symlink(hdr.Linkname, dest)
		case tar.TypeLink:
			source, ok := a.place(hdr.Linkname)
			if !ok {
				return errors.Errorf("%s: hard link to %s, which the image leaves out", dest, hdr.Linkname)
			}
			err = u.link(source, dest)
		default:
			return errors.Errorf("%s: unsupported entry type %q", dest, hdr.Typeflag)
		}
		if err != nil {
			return errors.Wrap(err, dest)
		}
	}
}

// unpackZip writes each entry of the zip archive src below a's prefix.
func (u *unpacker) unpackZip(a *Artifact, src io.ReaderAt, size int64) error {
	// Open the directory of the archive.
	archive, err := zip.NewReader(src, size)
	if err != nil {
		return err
	}
	for _, entry := range archive.File {
		// Place the entry, and write only directories and regular files.
		dest, ok := a.place(entry.Name)
		if !ok {
			continue
		}
		mode := entry.Mode()
		if mode.IsDir() {
			if err := u.mkdir(dest, mode); err != nil {
				return err
			}
			continue
		}
		if !mode.IsRegular() {
			return errors.Errorf("%s: unsupported entry mode %s", dest, mode)
		}
		body, err := entry.Open()
		if err != nil {
			return err
		}
		err = u.writeFile(dest, mode, body)
		_ = body.Close()
		if err != nil {
			return errors.Wrap(err, dest)
		}
	}
	return nil
}

// place returns where the archive entry name goes in the image, or false for an
// entry outside the prefix.
func (a *Artifact) place(name string) (string, bool) {
	// Take the path below the prefix.
	rel := strings.TrimPrefix(path.Clean("/"+name), "/")
	if prefix := a.GetPrefix(); prefix != "" {
		below, ok := strings.CutPrefix(rel+"/", prefix+"/")
		if !ok {
			return "", false
		}
		rel = strings.TrimSuffix(below, "/")
		if rel == installerManifest {
			return "", false
		}
	}

	// Move it below the target. The root itself is ".".
	return path.Join(".", a.GetTarget(), rel), true
}

// mkdir creates the directory name and its parents. It keeps an existing
// directory, or a link to one, such as /lib.
func (u *unpacker) mkdir(name string, mode fs.FileMode) error {
	if info, err := u.root.Stat(name); err == nil && info.IsDir() {
		return nil
	}
	if err := u.root.MkdirAll(name, 0o755); err != nil {
		return err
	}
	return u.root.Chmod(name, mode.Perm()|0o700)
}

// makeRoom creates the parents of name and refuses a name that is taken. Two
// packages never own one file, so a taken name means the lock is wrong.
func (u *unpacker) makeRoom(name string) error {
	if _, err := u.root.Lstat(name); err == nil {
		return errors.New("another artifact already supplies this file")
	}
	return u.mkdir(path.Dir(name), 0o755)
}

// writeFile writes src as the regular file name. The file keeps its permission
// bits but not its set-user-ID bit, which has no use in a Sandbox.
func (u *unpacker) writeFile(name string, mode fs.FileMode, src io.Reader) error {
	// Create the file.
	if err := u.makeRoom(name); err != nil {
		return err
	}
	file, err := u.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	// Copy within what the image has left.
	n, err := io.Copy(file, io.LimitReader(src, u.remaining+1))
	u.remaining -= n
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if u.remaining < 0 {
		return errors.Errorf("the image is larger than %d bytes", int64(maxImageBytes))
	}
	return u.root.Chmod(name, mode.Perm()|0o400)
}

// symlink creates the symbolic link name to target. The target resolves in the
// image, never on the host, because the root refuses to follow it outside.
func (u *unpacker) symlink(target, name string) error {
	if err := u.makeRoom(name); err != nil {
		return err
	}
	return u.root.Symlink(target, name)
}

// link creates name as another name of the file source.
func (u *unpacker) link(source, name string) error {
	if err := u.makeRoom(name); err != nil {
		return err
	}
	return u.root.Link(source, name)
}
