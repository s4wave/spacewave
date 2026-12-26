package daemon

import (
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	"github.com/s4wave/spacewave/net/util/confparse"
)

// parseDialerAddrs parses a dialer map from a string slice.
func parseDialerAddrs(ss cli.StringSlice) (map[string]*dialer.DialerOpts, error) {
	vals := ss.Value()
	m := make(map[string]*dialer.DialerOpts, len(vals))
	for _, s := range vals {
		peerStr, rest, ok := strings.Cut(s, "@")
		if !ok {
			continue
		}
		addrStr, _, _ := strings.Cut(rest, "@")
		pid, err := confparse.ParsePeerID(strings.TrimSpace(peerStr))
		if err != nil {
			return nil, err
		}
		if pid == peer.ID("") {
			continue
		}
		m[pid.String()] = &dialer.DialerOpts{
			Address: strings.TrimSpace(addrStr),
		}
	}
	return m, nil
}
