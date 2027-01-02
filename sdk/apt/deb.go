package s4wave_apt

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
)

const (
	debArMagic      = "!<arch>\n"
	debArHeaderSize = 60

	// maxDebControlSize bounds the decompressed control file, which holds only
	// the package's metadata fields.
	maxDebControlSize = 4 << 20
	// maxDebZstdWindow is the window of the highest zstd level dpkg-deb uses.
	maxDebZstdWindow = 128 << 20
)

// ParseDebPackageFile parses apt package metadata from a local .deb file.
func ParseDebPackageFile(debPath string) (*AptPackage, error) {
	// Open the Debian package file for metadata parsing.
	f, err := os.Open(debPath)
	if err != nil {
		return nil, errors.Wrap(err, "open deb package")
	}
	defer f.Close()

	// Require a regular package file and obtain its archive size.
	info, err := f.Stat()
	if err != nil {
		return nil, errors.Wrap(err, "stat deb package")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("deb package is not a regular file")
	}
	return ParseDebPackageReader(f, info.Size())
}

// ParseDebPackage parses apt package metadata from Debian binary package data.
func ParseDebPackage(data []byte) (*AptPackage, error) {
	return ParseDebPackageReader(bytes.NewReader(data), int64(len(data)))
}

// ParseDebPackageReader parses apt package metadata from a Debian binary package.
func ParseDebPackageReader(r io.ReaderAt, size int64) (*AptPackage, error) {
	// Validate the Debian package archive signature.
	if size < int64(len(debArMagic)) {
		return nil, errors.Wrap(ErrInvalidDebPackage, "short ar header")
	}
	magic := make([]byte, len(debArMagic))
	if _, err := r.ReadAt(magic, 0); err != nil {
		return nil, errors.Wrap(err, "read ar header")
	}
	if string(magic) != debArMagic {
		return nil, errors.Wrap(ErrInvalidDebPackage, "missing ar header")
	}

	// Read the Debian archive members and enforce their required order.
	var (
		sawDebianBinary bool
		sawDataArchive  bool
		controlPackage  *AptPackage
	)
	off := int64(len(debArMagic))
	for off < size {
		member, err := readDebArMember(r, off, size)
		if err != nil {
			return nil, err
		}
		switch member.name {
		case "debian-binary":
			if off != int64(len(debArMagic)) {
				return nil, errors.Wrap(ErrInvalidDebPackage, "debian-binary is not first ar member")
			}
			if err := validateDebianBinaryMember(r, member); err != nil {
				return nil, err
			}
			sawDebianBinary = true
		default:
			if strings.HasPrefix(member.name, "control.tar") {
				if !sawDebianBinary {
					return nil, errors.Wrap(ErrInvalidDebPackage, "control archive before debian-binary")
				}
				if controlPackage != nil {
					return nil, errors.Wrap(ErrInvalidDebPackage, "duplicate control archive")
				}
				controlPackage, err = parseDebControlArchive(r, member, uint64(size))
				if err != nil {
					return nil, err
				}
			} else if strings.HasPrefix(member.name, "data.tar") {
				if controlPackage == nil {
					return nil, errors.Wrap(ErrInvalidDebPackage, "data archive before control archive")
				}
				sawDataArchive = true
			}
		}
		off = member.nextOffset
	}
	if !sawDebianBinary {
		return nil, errors.Wrap(ErrInvalidDebPackage, "debian-binary member not found")
	}
	if controlPackage == nil {
		return nil, errors.Wrap(ErrInvalidDebPackage, "control archive not found")
	}
	if !sawDataArchive {
		return nil, errors.Wrap(ErrInvalidDebPackage, "data archive not found")
	}
	return controlPackage, nil
}

type debArMember struct {
	name       string
	offset     int64
	size       int64
	nextOffset int64
}

func readDebArMember(r io.ReaderAt, off int64, debSize int64) (*debArMember, error) {
	// Read and validate the archive member header.
	if off+debArHeaderSize > debSize {
		return nil, errors.Wrap(ErrInvalidDebPackage, "short ar member header")
	}
	header := make([]byte, debArHeaderSize)
	if _, err := r.ReadAt(header, off); err != nil {
		return nil, errors.Wrap(err, "read ar member header")
	}
	if string(header[58:60]) != "`\n" {
		return nil, errors.Wrap(ErrInvalidDebPackage, "invalid ar member trailer")
	}

	// Decode the archive member name and payload size.
	name := strings.TrimSpace(string(header[0:16]))
	name = strings.TrimSuffix(name, "/")
	memberSize, err := strconv.ParseInt(strings.TrimSpace(string(header[48:58])), 10, 64)
	if err != nil {
		return nil, errors.Wrap(err, "parse ar member size")
	}
	if memberSize < 0 {
		return nil, errors.Wrap(ErrInvalidDebPackage, "negative ar member size")
	}

	// Validate the payload bounds and calculate the next aligned member offset.
	dataOffset := off + debArHeaderSize
	dataEnd := dataOffset + memberSize
	if dataEnd > debSize {
		return nil, errors.Wrap(ErrInvalidDebPackage, "ar member exceeds package size")
	}
	nextOffset := dataEnd
	if nextOffset%2 != 0 {
		nextOffset++
	}
	return &debArMember{
		name:       name,
		offset:     dataOffset,
		size:       memberSize,
		nextOffset: nextOffset,
	}, nil
}

func validateDebianBinaryMember(r io.ReaderAt, member *debArMember) error {
	// Read the Debian format marker and require version 2.0.
	if member.size > 64 {
		return errors.Wrap(ErrInvalidDebPackage, "debian-binary member too large")
	}
	data := make([]byte, member.size)
	if _, err := r.ReadAt(data, member.offset); err != nil {
		return errors.Wrap(err, "read debian-binary member")
	}
	if strings.TrimSpace(string(data)) != "2.0" {
		return errors.Wrap(ErrInvalidDebPackage, "unsupported debian-binary version")
	}
	return nil
}

func parseDebControlArchive(r io.ReaderAt, member *debArMember, debSize uint64) (*AptPackage, error) {
	// Open the control archive with its declared compression.
	rc, err := openDebControlArchive(member.name, io.NewSectionReader(r, member.offset, member.size))
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	// Find the control file in the decompressed archive.
	tr := tar.NewReader(rc)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil, errors.Wrap(ErrInvalidDebPackage, "control file not found")
		}
		if err != nil {
			return nil, errors.Wrap(err, "read control archive")
		}
		if header.Typeflag == tar.TypeDir || path.Clean(header.Name) != "control" {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxDebControlSize+1))
		if err != nil {
			return nil, errors.Wrap(err, "read control file")
		}
		if len(data) > maxDebControlSize {
			return nil, errors.Wrapf(ErrInvalidDebPackage, "control file exceeds %d bytes", maxDebControlSize)
		}
		return parseDebControlFile(data, debSize)
	}
}

func openDebControlArchive(name string, r io.Reader) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(name, ".tar"):
		return io.NopCloser(r), nil
	case strings.HasSuffix(name, ".tar.gz"):
		gr, err := gzip.NewReader(r)
		if err != nil {
			return nil, errors.Wrap(err, "open gzip control archive")
		}
		return gr, nil
	case strings.HasSuffix(name, ".tar.zst") || strings.HasSuffix(name, ".tar.zstd"):
		zr, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(maxDebZstdWindow))
		if err != nil {
			return nil, errors.Wrap(err, "open zstd control archive")
		}
		return zr.IOReadCloser(), nil
	default:
		return nil, errors.Wrap(ErrUnsupportedDebControlCompression, name)
	}
}

func parseDebControlFile(data []byte, debSize uint64) (*AptPackage, error) {
	// Decode the control fields and require the package identity.
	fields, err := parseDebControlFields(string(data))
	if err != nil {
		return nil, err
	}
	name, err := requireDebControlField(fields, "package")
	if err != nil {
		return nil, err
	}
	version, err := requireDebControlField(fields, "version")
	if err != nil {
		return nil, err
	}

	// Require the architecture and description for the package record.
	architecture, err := requireDebControlField(fields, "architecture")
	if err != nil {
		return nil, err
	}
	description, err := requireDebControlField(fields, "description")
	if err != nil {
		return nil, err
	}
	return &AptPackage{
		State:        AptPackageState_AptPackageState_IMPORTING,
		Name:         name,
		Version:      version,
		Architecture: architecture,
		Depends:      splitDebControlList(fields["depends"]),
		Provides:     splitDebControlList(fields["provides"]),
		Conflicts:    splitDebControlList(fields["conflicts"]),
		Description:  description,
		Size:         debSize,
	}, nil
}

func parseDebControlFields(control string) (map[string]string, error) {
	// Start with no field. value collects the current field's lines.
	control = strings.ReplaceAll(control, "\r\n", "\n")
	fields := make(map[string]string)
	var current string
	var value strings.Builder

	// Collect control fields and their continuation lines.
	for raw := range strings.SplitSeq(control, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if line == "" {
			break
		}
		if line[0] == ' ' || line[0] == '\t' {
			if current == "" {
				return nil, errors.Wrap(ErrInvalidDebPackage, "control continuation without field")
			}
			appendDebControlContinuation(&value, line)
			continue
		}
		if current != "" {
			fields[current] = value.String()
			value.Reset()
		}
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			return nil, errors.Wrap(ErrInvalidDebPackage, "invalid control field")
		}
		current = strings.ToLower(line[:idx])
		if _, ok := fields[current]; ok {
			return nil, errors.Wrapf(ErrInvalidDebPackage, "duplicate control field %s", current)
		}
		value.WriteString(strings.TrimSpace(line[idx+1:]))
	}

	// Store the last field.
	if current != "" {
		fields[current] = value.String()
	}
	return fields, nil
}

// appendDebControlContinuation appends a continuation line to a field's value.
// A line holding one dot is an empty line of the value.
func appendDebControlContinuation(value *strings.Builder, line string) {
	line = strings.TrimLeft(line, " \t")
	if line == "." {
		line = ""
	}
	if value.Len() != 0 {
		value.WriteByte('\n')
	}
	value.WriteString(line)
}

func requireDebControlField(fields map[string]string, name string) (string, error) {
	value := strings.TrimSpace(fields[name])
	if value == "" {
		return "", errors.Wrapf(ErrInvalidDebPackage, "missing control field %s", name)
	}
	return value, nil
}

func splitDebControlList(value string) []string {
	value = strings.ReplaceAll(value, "\n", " ")
	var out []string
	for item := range strings.SplitSeq(value, ",") {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}
