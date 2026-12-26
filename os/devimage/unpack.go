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

const (
	// maxImageBytes bounds the unpacked size of the image, so that a small archive
	// cannot fill the Worker's disk. It also bounds the bytes the archives
	// decompress to, with the entries the image leaves out.
	maxImageBytes = 8 << 30
	// maxImageEntries bounds the archive entries and the directories they imply, so
	// that empty files cannot use up the Worker's inodes.
	maxImageEntries = 1 << 19
)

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
	// unread is how many more bytes the tar archives may decompress to.
	unread int64
	// entries is how many more archive entries and directories the image may have.
	entries int
}

// newUnpacker returns an unpacker into the empty directory root.
func newUnpacker(root *os.Root) *unpacker {
	return &unpacker{root: root, remaining: maxImageBytes, unread: maxImageBytes, entries: maxImageEntries}
}

// takeEntries counts n more entries against the image's limit.
func (u *unpacker) takeEntries(n int) error {
	if n > u.entries {
		return errors.New("the image has too many entries")
	}
	u.entries -= n
	return nil
}

// boundedReader reads src and fails once all readers of left have read that many
// bytes. It fails rather than ending early, which could pass for a whole archive.
type boundedReader struct {
	// src is the decompressed stream.
	src io.Reader
	// left is how many more bytes may be read, shared by the archives of an image.
	left *int64
}

// Read reads from src within the limit.
func (r *boundedReader) Read(p []byte) (int, error) {
	// Refuse to go past the limit.
	if *r.left <= 0 {
		return 0, errors.New("the archives decompress to too many bytes")
	}

	// Count what is read.
	n, err := r.src.Read(p[:min(int64(len(p)), *r.left)])
	*r.left -= int64(n)
	return n, err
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
	archive := tar.NewReader(&boundedReader{src: src, left: &u.unread})
	for {
		// Read the next entry, and count it even if the image leaves it out.
		hdr, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := u.takeEntries(1); err != nil {
			return err
		}

		// Place it.
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		dest, ok, err := a.place(hdr.Name)
		if err != nil {
			return err
		}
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
			source, ok, linkErr := a.place(hdr.Linkname)
			if linkErr != nil {
				return errors.Wrap(linkErr, dest)
			}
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
	// Open the directory of the archive and count its entries.
	archive, err := zip.NewReader(src, size)
	if err != nil {
		return err
	}
	if err := u.takeEntries(len(archive.File)); err != nil {
		return err
	}
	for _, entry := range archive.File {
		// Place the entry, and create a directory.
		dest, ok, err := a.place(entry.Name)
		if err != nil {
			return err
		}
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

		// Write a regular file, and refuse any other kind.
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
// entry outside the prefix. It refuses absolute paths and any ".." segment.
func (a *Artifact) place(name string) (string, bool, error) {
	// Refuse absolute paths and parent traversal instead of normalizing them away.
	if strings.HasPrefix(name, "/") {
		return "", false, errors.Errorf("archive entry %q is an absolute path", name)
	}
	for seg := range strings.SplitSeq(name, "/") {
		if seg == ".." {
			return "", false, errors.Errorf("archive entry %q escapes the archive root", name)
		}
	}

	// Take the path below the prefix.
	rel := strings.TrimPrefix(path.Clean("/"+name), "/")
	if prefix := a.GetPrefix(); prefix != "" {
		below, ok := strings.CutPrefix(rel+"/", prefix+"/")
		if !ok {
			return "", false, nil
		}
		rel = strings.TrimSuffix(below, "/")
		if rel == installerManifest {
			return "", false, nil
		}
	}

	// Move it below the target. The root itself is ".".
	return path.Join(".", a.GetTarget(), rel), true, nil
}

// mkdir creates the directory name and its parents. It keeps an existing
// directory, or a link to one, such as /lib. A new one counts every directory of
// its path, since one entry could name thousands.
func (u *unpacker) mkdir(name string, mode fs.FileMode) error {
	// Keep what exists.
	if info, err := u.root.Stat(name); err == nil && info.IsDir() {
		return nil
	}

	// Create the directory within the image's limit.
	if err := u.takeEntries(strings.Count(name, "/") + 1); err != nil {
		return err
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
