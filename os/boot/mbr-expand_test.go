package boot

import (
	"encoding/binary"
	"testing"
)

func makeTestMBR(p1Start, p1Size, p2Start, p2Size uint32, p2Type byte) []byte {
	mbr := make([]byte, mbrSectorSize)
	mbr[510] = 0x55
	mbr[511] = 0xAA
	// Partition 1: FAT32 boot
	mbr[mbrTableOffset+4] = 0x0C
	binary.LittleEndian.PutUint32(mbr[mbrTableOffset+8:mbrTableOffset+12], p1Start)
	binary.LittleEndian.PutUint32(mbr[mbrTableOffset+12:mbrTableOffset+16], p1Size)
	// Partition 2: ext4 store
	off := mbrTableOffset + mbrEntrySize
	mbr[off+4] = p2Type
	binary.LittleEndian.PutUint32(mbr[off+8:off+12], p2Start)
	binary.LittleEndian.PutUint32(mbr[off+12:off+16], p2Size)
	return mbr
}

func TestExpandMBRPartition(t *testing.T) {
	// Typical 769 MiB image flashed onto a 32 GB SD card (62333952 sectors).
	mbr := makeTestMBR(2048, 262144, 264192, 1310720, 0x83)
	diskSectors := uint64(62333952)
	gotSectors, changed, err := expandMBRPartition(mbr, 2, 264192, diskSectors)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !changed {
		t.Fatal("expected MBR partition 2 to expand")
	}
	wantSectors := diskSectors - 264192
	if gotSectors != wantSectors {
		t.Fatalf("got sectors %d, want %d", gotSectors, wantSectors)
	}
	written := uint64(binary.LittleEndian.Uint32(mbr[mbrTableOffset+mbrEntrySize+12 : mbrTableOffset+mbrEntrySize+16]))
	if written != wantSectors {
		t.Fatalf("mbr entry sectors = %d, want %d", written, wantSectors)
	}

	// Second call is an idempotent no-op.
	_, changed, err = expandMBRPartition(mbr, 2, 264192, diskSectors)
	if err != nil || changed {
		t.Fatalf("expected idempotent no-op, got changed=%v err=%v", changed, err)
	}
}

func TestExpandMBRPartitionSkipsNonLastAndGPT(t *testing.T) {
	// Partition 1 is not the last partition -> must not expand.
	mbr := makeTestMBR(2048, 262144, 264192, 1310720, 0x83)
	if _, changed, err := expandMBRPartition(mbr, 1, 2048, 62333952); err != nil || changed {
		t.Fatalf("non-last partition should not expand: changed=%v err=%v", changed, err)
	}

	// GPT protective MBR -> must not touch.
	gpt := makeTestMBR(1, 62333951, 0, 0, 0)
	gpt[mbrTableOffset+4] = mbrPartTypeGPTProtective
	if _, changed, err := expandMBRPartition(gpt, 1, 1, 62333952); err != nil || changed {
		t.Fatalf("GPT protective MBR should not expand: changed=%v err=%v", changed, err)
	}
}
