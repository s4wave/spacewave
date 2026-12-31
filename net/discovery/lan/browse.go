package lan

// Stateless DNS-SD browsing for the spacewave service, replacing pion's
// conn.Browse. pion/mdns/v2 keeps per-session seen and pending maps keyed by
// instance name that nothing prunes while the session lives, so any host on
// the LAN could grow them by sending responses with many instance names. This
// browser keeps no per-instance state: each response packet is parsed in one
// pass, and each TXT record naming a spacewave instance goes straight to the
// beacon matcher or is dropped. Hostile traffic costs only the per-packet
// parse, bounded by the querier's read buffer.
//
// pion's responder puts the TXT record in the same packet as the PTR answer.

import (
	"bytes"
	"context"
	"net/netip"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/discovery/dnssd"
	"golang.org/x/net/dns/dnsmessage"
)

// serviceSuffix is the owner name suffix of every spacewave instance record.
var serviceSuffix = []byte("." + ServiceType + "." + ServiceDomain + ".")

// browseQuestion packs one PTR question for the spacewave service.
func browseQuestion() ([]byte, error) {
	return dnssd.PackQuestion(ServiceType+"."+ServiceDomain+".", dnsmessage.TypePTR)
}

// browse asks for the spacewave service on the local network and feeds each
// response's beacons to the matcher. It returns nil on cancellation, and an
// error only when neither address family can bind a socket.
func (c *Controller) browse(ctx context.Context) error {
	// Pack the question every query reuses.
	question, err := browseQuestion()
	if err != nil {
		return errors.Wrap(err, "pack discovery query")
	}

	// Query until ctx ends, probing sooner after unlinked peer activity.
	questions := [][]byte{question}
	querier := &dnssd.Querier{
		Questions: func() [][]byte { return questions },
		Reset:     func() bool { return c.browseReset.Swap(false) },
		Handle:    c.handleBrowseResponse,
	}
	return querier.Run(ctx)
}

// handleBrowseResponse parses one mDNS packet in a single pass and routes
// each TXT record that names a spacewave instance to the beacon matcher.
// Records of other types and services are skipped without decoding. The
// instance label is the token; the token and the AEAD hint authenticate the
// beacon, so a TXT record needs no accompanying PTR or SRV.
func (c *Controller) handleBrowseResponse(raw []byte, from netip.Addr) {
	// Refuse anything but a response.
	var p dnsmessage.Parser
	hdr, err := p.Start(raw)
	if err != nil || !hdr.Response {
		return
	}
	if err := p.SkipAllQuestions(); err != nil {
		return
	}

	// Walk the answer, authority, and additional sections in order.
	for section := range 3 {
		for {
			var h dnsmessage.ResourceHeader
			switch section {
			case 0:
				h, err = p.AnswerHeader()
			case 1:
				h, err = p.AuthorityHeader()
			default:
				h, err = p.AdditionalHeader()
			}
			if errors.Is(err, dnsmessage.ErrSectionDone) {
				break
			}
			if err != nil {
				return
			}
			label, ok := instanceLabel(h)
			if !ok {
				if err := skipResource(&p, section); err != nil {
					return
				}
				continue
			}
			txt, err := p.TXTResource()
			if err != nil {
				return
			}
			if hint := txtLookup(txt.TXT, txtHintKey); hint != "" {
				c.matchBeacon(from, label, hint)
			}
		}
	}
}

// instanceLabel returns the instance label of a TXT record owned by a
// spacewave instance name, matching the service suffix case-insensitively.
func instanceLabel(h dnsmessage.ResourceHeader) (string, bool) {
	// Only TXT records carry the hint.
	if h.Type != dnsmessage.TypeTXT {
		return "", false
	}

	// Keep a name with a non-empty label before the service suffix.
	name := h.Name.Data[:h.Name.Length]
	if len(name) <= len(serviceSuffix) {
		return "", false
	}
	cut := len(name) - len(serviceSuffix)
	if !bytes.EqualFold(name[cut:], serviceSuffix) {
		return "", false
	}
	return string(name[:cut]), true
}

// skipResource skips the current resource body of the given section.
func skipResource(p *dnsmessage.Parser, section int) error {
	switch section {
	case 0:
		return p.SkipAnswer()
	case 1:
		return p.SkipAuthority()
	default:
		return p.SkipAdditional()
	}
}

// txtLookup returns the value of the first TXT string with key.
func txtLookup(txt []string, key string) string {
	for _, entry := range txt {
		if len(entry) > len(key) && entry[len(key)] == '=' && entry[:len(key)] == key {
			return entry[len(key)+1:]
		}
	}
	return ""
}
