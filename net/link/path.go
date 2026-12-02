package link

// Path is how a link reaches its remote peer.
type Path int

const (
	// PathUnknown means the link does not report its path or has not chosen
	// one yet.
	PathUnknown Path = iota
	// PathDirect means packets travel between the two hosts without a relay.
	PathDirect
	// PathRelay means packets travel through a relay server, such as TURN.
	PathRelay
	// PathLocal means packets travel over a direct local radio, such as
	// Wi-Fi Aware, or an in-process link.
	PathLocal
	// PathLAN means packets travel over a shared local network, such as a
	// LAN or link-local address reached without a relay.
	PathLAN
)

// PathRank orders paths by preference: a lower-cost path ranks higher.
// PathLocal > PathLAN > PathDirect > PathUnknown > PathRelay.
func PathRank(p Path) int {
	switch p {
	case PathLocal:
		return 4
	case PathLAN:
		return 3
	case PathDirect:
		return 2
	case PathUnknown:
		return 1
	case PathRelay:
		return 0
	}
	return 1
}

// PathLink is a Link or MountedLink that reports its current path.
type PathLink interface {
	// GetPath returns how the link reaches its remote peer now. The path can
	// change while the link is open.
	GetPath() Path
}

// GetPath returns the current path of l, or PathUnknown when l does not report
// one.
func GetPath(l any) Path {
	if pl, ok := l.(PathLink); ok {
		return pl.GetPath()
	}
	return PathUnknown
}
