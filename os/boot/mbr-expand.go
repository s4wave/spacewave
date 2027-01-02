package boot

import (
	"encoding/binary"
	"errors"
	"math"
)

const (
	// mbrSectorSize is the standard 512-byte MBR sector size.
	mbrSectorSize = 512
	// mbrTableOffset is the byte offset of the first 16-byte MBR entry.
	mbrTableOffset = 446
	// mbrEntrySize is the byte size of one MBR partition table entry.
	mbrEntrySize = 16
	// mbrMaxPartitions is the number of primary partition entries in an MBR.
	mbrMaxPartitions = 4
	// mbrPartTypeGPTProtective identifies a GPT protective MBR.
	mbrPartTypeGPTProtective = 0xEE
	// minExpandSlackSectors avoids rewriting the MBR for sub-MiB alignment slack.
	minExpandSlackSectors = 2048
)

// expandMBRPartition updates the 1-based MBR entry for partNum in place so it
// fills diskSectors when it is the last partition on an MBR disk and at least
// 1 MiB of unallocated space follows it. GPT protective MBRs are left untouched.
func expandMBRPartition(mbr []byte, partNum int, startSector, diskSectors uint64) (uint64, bool, error) {
	// Reject non-MBR sectors and out-of-range primary partition indices.
	if len(mbr) != mbrSectorSize {
		return 0, false, errors.New("mbr sector must be 512 bytes")
	}
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		return 0, false, nil
	}
	if partNum < 1 || partNum > mbrMaxPartitions {
		return 0, false, nil
	}

	// Refuse GPT protective MBRs and verify no partition follows partNum.
	for i := range mbrMaxPartitions {
		off := mbrTableOffset + i*mbrEntrySize
		pType := mbr[off+4]
		if pType == mbrPartTypeGPTProtective {
			return 0, false, nil
		}
		if pType == 0 || i == partNum-1 {
			continue
		}
		otherStart := uint64(binary.LittleEndian.Uint32(mbr[off+8 : off+12]))
		if otherStart > startSector {
			return 0, false, nil
		}
	}

	// Validate the target entry matches the kernel's reported start sector.
	off := mbrTableOffset + (partNum-1)*mbrEntrySize
	if mbr[off+4] == 0 {
		return 0, false, nil
	}
	entryStart := uint64(binary.LittleEndian.Uint32(mbr[off+8 : off+12]))
	if entryStart != startSector || startSector >= diskSectors {
		return 0, false, nil
	}
	entrySectors := uint64(binary.LittleEndian.Uint32(mbr[off+12 : off+16]))
	targetSectors := min(diskSectors-startSector, uint64(math.MaxUint32))
	if targetSectors <= entrySectors || targetSectors-entrySectors < minExpandSlackSectors {
		return entrySectors, false, nil
	}

	// Write the expanded sector count in place.
	binary.LittleEndian.PutUint32(mbr[off+12:off+16], uint32(targetSectors)) //nolint:gosec // capped at math.MaxUint32
	return targetSectors, true, nil
}
