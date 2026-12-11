package launcher_install

import (
	"os"
	"strconv"
	"strings"
)

// AppID is the canonical reverse-DNS application identifier shared across
// macOS, Windows AppUserModelID, and Linux desktop entries.
const AppID = "us.aperture.spacewave"

// formatProductVersion formats the two halves of a fixed product version. The
// release stamps three parts, so a zero fourth part is omitted, and an all
// zero version means none was stamped.
func formatProductVersion(ms, ls uint32) (string, bool) {
	// Split the halves into their four 16 bit parts.
	parts := []uint32{ms >> 16, ms & 0xffff, ls >> 16, ls & 0xffff}
	if parts[0] == 0 && parts[1] == 0 && parts[2] == 0 && parts[3] == 0 {
		return "", false
	}
	if parts[3] == 0 {
		parts = parts[:3]
	}

	// Join the parts with dots.
	var version strings.Builder
	version.WriteString(strconv.FormatUint(uint64(parts[0]), 10))
	for _, part := range parts[1:] {
		version.WriteString("." + strconv.FormatUint(uint64(part), 10))
	}
	return version.String(), true
}

// installSizeKB returns the combined size of the files at paths in
// kilobytes, rounded up. A file that is absent counts as empty.
func installSizeKB(paths ...string) uint32 {
	// Add the size of each file that exists.
	var total int64
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		total += info.Size()
	}

	// Round up to whole kilobytes.
	return uint32((total + 1023) / 1024)
}
