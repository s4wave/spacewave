package dex_solicit

import (
	"time"

	"github.com/s4wave/spacewave/net/link"
)

// TransferSnapshot reports payload traffic and current peers for this
// controller. Counters exclude cached reads and protocol framing and last for
// the controller's lifetime.
type TransferSnapshot struct {
	// UploadedBytes counts block payload bytes sent to peers.
	UploadedBytes uint64
	// DownloadedBytes counts block payload bytes received from peers.
	DownloadedBytes uint64
	// LastActivity is when a payload last crossed a peer stream.
	LastActivity time.Time
	// PathClasses maps each link path class that carried payload bytes to
	// the total uploaded and downloaded bytes over links of that class.
	PathClasses map[link.Path]PathClassTransfer
	// Peers lists every peer with traffic or a current session.
	Peers []PeerTransferSnapshot
}
