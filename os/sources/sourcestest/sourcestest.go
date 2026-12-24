// Package sourcestest builds the binaries and archives that tests of the OS
// source providers and their builds feed in place of real packages.
package sourcestest

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"slices"
	"testing"
	"time"
)

// ELF returns the smallest little-endian ELF64 executable that names machine
// and, when interp is set, interp as its PT_INTERP dynamic linker.
func ELF(machine elf.Machine, interp string) []byte {
	// Identify a little-endian ELF64 file.
	const ehdr = 64
	const phdr = 56
	buf := make([]byte, ehdr)
	copy(buf, elf.ELFMAG)
	buf[elf.EI_CLASS], buf[elf.EI_DATA], buf[elf.EI_VERSION] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)

	// Describe an executable for machine.
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))
	binary.LittleEndian.PutUint16(buf[52:54], ehdr)
	if interp == "" {
		return buf
	}

	// Point the header at one program header that follows it.
	binary.LittleEndian.PutUint64(buf[32:40], ehdr)
	binary.LittleEndian.PutUint16(buf[54:56], phdr)
	binary.LittleEndian.PutUint16(buf[56:58], 1)

	// Append the PT_INTERP header and the path it covers.
	path := append([]byte(interp), 0)
	ph := make([]byte, phdr)
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(path)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(path)))
	return slices.Concat(buf, ph, path)
}

// Tar packs executable files and symlinks, each by name, into an uncompressed
// archive. Equal inputs give equal bytes.
func Tar(t testing.TB, files map[string][]byte, symlinks map[string]string) []byte {
	// Write the regular files in name order at a fixed time.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	ts := time.Unix(1_700_000_000, 0).UTC()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), ModTime: ts}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}

	// Write the symlinks after the files they may name.
	for _, name := range slices.Sorted(maps.Keys(symlinks)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: symlinks[name], Mode: 0o777, ModTime: ts}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// SHA256Hex returns the lowercase hex SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
