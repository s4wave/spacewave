package link

import (
	"testing"
)

// TestPathRankOrdersPaths checks the documented preference order of PathRank:
// local over LAN, LAN over direct, direct over unknown, unknown over relay.
func TestPathRankOrdersPaths(t *testing.T) {
	// The rank difference is monotone in the order.
	if PathRank(PathLocal) <= PathRank(PathLAN) ||
		PathRank(PathLAN) <= PathRank(PathDirect) ||
		PathRank(PathDirect) <= PathRank(PathUnknown) ||
		PathRank(PathUnknown) <= PathRank(PathRelay) {
		t.Fatal("PathRank does not order Local > LAN > Direct > Unknown > Relay")
	}
}

// TestGetPathReportsPathLink checks GetPath returns a PathLink's path and
// PathUnknown for a link that reports none.
func TestGetPathReportsPathLink(t *testing.T) {
	// A reporting link returns its current path.
	if got := GetPath(pathLink{PathLAN}); got != PathLAN {
		t.Fatalf("GetPath(PathLink) = %v, want %v", got, PathLAN)
	}

	// A plain value reports unknown.
	if got := GetPath(struct{}{}); got != PathUnknown {
		t.Fatalf("GetPath(non-PathLink) = %v, want %v", got, PathUnknown)
	}
}

// pathLink is a PathLink stub carrying a fixed path.
type pathLink struct {
	Path
}

// GetPath returns the stub's fixed path.
func (p pathLink) GetPath() Path {
	return p.Path
}
