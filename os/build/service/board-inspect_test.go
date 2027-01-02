package os_build_service

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"testing"
	"testing/fstest"
	"time"

	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// buildELF returns a static x86-64 ELF file whose section table, as linkers
// place it, follows bodySize bytes of content.
func buildELF(t *testing.T, bodySize int) []byte {
	// Describe an executable with a null section and a section name table.
	t.Helper()
	names := []byte("\x00.shstrtab\x00")
	hdr := elf.Header64{
		Ident:     [elf.EI_NIDENT]byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)},
		Type:      uint16(elf.ET_EXEC),
		Machine:   uint16(elf.EM_X86_64),
		Version:   uint32(elf.EV_CURRENT),
		Ehsize:    64,
		Shentsize: 64,
		Shnum:     2,
		Shstrndx:  1,
	}
	hdr.Shoff = uint64(hdr.Ehsize) + uint64(bodySize) + uint64(len(names))
	strtab := elf.Section64{
		Name: 1,
		Type: uint32(elf.SHT_STRTAB),
		Off:  uint64(hdr.Ehsize) + uint64(bodySize),
		Size: uint64(len(names)),
	}

	// Write the header, the content, the names and the section table.
	var out bytes.Buffer
	for _, part := range []any{hdr, make([]byte, bodySize), names, elf.Section64{}, strtab} {
		if err := binary.Write(&out, binary.LittleEndian, part); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

// TestInspectBoardOutputTreeReadsLargeELF requires a board output tree to
// accept a binary larger than the text the inspection keeps in memory.
func TestInspectBoardOutputTreeReadsLargeELF(t *testing.T) {
	// Store a tree with a 5 MiB executable.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	data := buildELF(t, 5<<20)
	root, err := os_build.StoreFSAsWorldObject(ctx, tb.Engine, "os/test/large-elf", fstest.MapFS{
		"usr/bin/app": {Data: data, Mode: 0o755},
	}, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}

	// Require its architecture and size.
	res, err := inspectBoardOutputTree(ctx, tb.WorldState, &os_build.Plan{}, &os_build.RunSnapshot{}, os_sources.ProviderSkiffOS, "images", root)
	if err != nil {
		t.Fatal(err)
	}
	if res.DetectedArch != os_sources.ArchAMD64 || !res.HasUserspaceELF || res.Manifest.TotalBytes != int64(len(data)) {
		t.Errorf("arch=%q userspace=%v bytes=%d", res.DetectedArch, res.HasUserspaceELF, res.Manifest.TotalBytes)
	}
}
