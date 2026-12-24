// Package egress lets a container without a network reach a fixed list of public
// HTTPS hosts through a proxy that runs outside the container.
package egress

import (
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// defaultPort is the port of an allowlist entry that names none.
const defaultPort = "443"

// Allowlist is the set of host:port destinations a container may reach.
type Allowlist map[string]struct{}

// ParseAllowlist parses entries of the form "host" or "host:port". A host is a
// DNS name, matched exactly and without regard to case. An entry without a port
// allows port 443.
func ParseAllowlist(entries []string) (Allowlist, error) {
	// Refuse an empty list, which a caller more likely forgot than meant.
	if len(entries) == 0 {
		return nil, errors.New("egress: allowlist is empty")
	}

	// Normalize each entry to the form CONNECT requests name.
	allow := make(Allowlist, len(entries))
	for _, entry := range entries {
		host, port := entry, defaultPort
		if strings.Contains(entry, ":") {
			var err error
			host, port, err = net.SplitHostPort(entry)
			if err != nil {
				return nil, errors.Wrapf(err, "egress: allowlist entry %q", entry)
			}
		}
		if !validHost(host) {
			return nil, errors.Errorf("egress: allowlist entry %q does not name a DNS host", entry)
		}
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.Errorf("egress: allowlist entry %q has an invalid port", entry)
		}
		allow[destination(host, port)] = struct{}{}
	}
	return allow, nil
}

// Allows reports whether the list holds the destination host and port.
func (a Allowlist) Allows(host, port string) bool {
	_, ok := a[destination(host, port)]
	return ok
}

// destination returns the key of host and port in an Allowlist.
func destination(host, port string) string {
	return strings.ToLower(strings.TrimSuffix(host, ".")) + ":" + port
}

// validHost reports whether host is a DNS name of letters, digits, hyphens and
// dots. An address literal is not one, so a list always names whom it trusts.
func validHost(host string) bool {
	// Refuse an empty name and an IPv4 address, which has the same characters.
	if host == "" || len(host) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}

	// Check every label.
	for label := range strings.SplitSeq(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "-") != label {
			return false
		}
		for _, c := range label {
			if c != '-' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
				return false
			}
		}
	}
	return true
}
