package dnssd

import (
	"context"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"golang.org/x/net/dns/dnsmessage"
)

const (
	// maxInstances bounds the instances one Browse tracks, so a host sending
	// many instance names cannot grow it. New names wait for an expiry.
	maxInstances = 256
	// maxHosts bounds the hosts one Browse keeps addresses for.
	maxHosts = 256
	// maxHostAddrs bounds the addresses kept for one host.
	maxHostAddrs = 16
	// expireAfter is how long a service stays reported after its last answer:
	// four missed queries at the longest interval.
	expireAfter = 4 * queryMaxEvery
)

// Service is one resolved DNS-SD service instance.
type Service struct {
	// Instance is the service's display name, such as "Office Printer".
	Instance string
	// Host is the name of the host that runs the service, such as
	// "printer.local", without the trailing dot.
	Host string
	// Port is the TCP or UDP port of the service.
	Port uint16
	// Addrs contains the host's addresses on the local network, sorted.
	Addrs []netip.Addr
	// TXT contains the service's attributes by lowercase key.
	TXT map[string]string
}

// HostPorts returns the dialable host:port of each address.
func (s *Service) HostPorts() []string {
	out := make([]string, 0, len(s.Addrs))
	for _, addr := range s.Addrs {
		out = append(out, net.JoinHostPort(addr.String(), strconv.Itoa(int(s.Port))))
	}
	return out
}

// equal reports whether two services resolve to the same record.
func (s *Service) equal(o *Service) bool {
	return s.Instance == o.Instance && s.Host == o.Host && s.Port == o.Port &&
		slices.Equal(s.Addrs, o.Addrs) && maps.Equal(s.TXT, o.TXT)
}

// Browse reports the services of serviceType, such as "_ipp._tcp", on the
// local network. It calls emit with every resolved service, sorted by
// instance, each time that set changes, until ctx ends or emit fails. A
// service disappears a minute after its last answer. The first call may take
// a few seconds, or never come when the network has no such service.
func Browse(ctx context.Context, serviceType string, emit func([]*Service) error) error {
	// Collect answers in one bounded table for this call.
	b := newBrowser(serviceType)
	question, err := b.question()
	if err != nil {
		return errors.Wrapf(err, "service type %q", serviceType)
	}

	// Query in the background until this call returns.
	ctx, cancel := context.WithCancel(ctx)
	querier := &Querier{
		Questions: func() [][]byte { return append(b.nextQuestions(time.Now()), question) },
		Handle:    func(packet []byte, _ netip.Addr) { b.handle(packet, time.Now()) },
	}
	queried := make(chan error, 1)
	go func() { queried <- querier.Run(ctx) }()
	defer cancel()

	// Report each change of the resolved set.
	var last []*Service
	for {
		services, changed := b.snapshot()
		if !slices.EqualFunc(services, last, (*Service).equal) {
			if err := emit(services); err != nil {
				return err
			}
			last = services
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-queried:
			if err == nil {
				err = ctx.Err()
			}
			return err
		case <-changed:
		}
	}
}

// browser is the bounded table of answers of one Browse call.
type browser struct {
	// suffix follows the instance label in a service's name:
	// "._ipp._tcp.local.".
	suffix string

	// bcast guards the fields below and wakes Browse when they change.
	bcast broadcast.Broadcast
	// instances contains each announced instance by its label.
	instances map[string]*instance
	// hosts contains the addresses of each host by lowercase name.
	hosts map[string]*host
}

// instance is what the answers say about one service instance.
type instance struct {
	// seen is when a record last named the instance.
	seen time.Time
	// target is the SRV host name, or empty until an SRV record arrives.
	target string
	// port is the SRV port.
	port uint16
	// txt contains the TXT attributes, or nil until a TXT record arrives.
	txt map[string]string
}

// host is the set of addresses one host announced.
type host struct {
	// seen is when an address record last named the host.
	seen time.Time
	// addrs contains the host's local network addresses.
	addrs []netip.Addr
}

// newBrowser constructs the answer table of serviceType.
func newBrowser(serviceType string) *browser {
	return &browser{
		suffix:    "." + serviceType + "." + Domain + ".",
		instances: make(map[string]*instance),
		hosts:     make(map[string]*host),
	}
}

// question returns the question that every instance of the type answers.
func (b *browser) question() ([]byte, error) {
	return PackQuestion(b.suffix[1:], dnsmessage.TypePTR)
}

// snapshot returns the resolved services and a channel that closes when the
// answers change.
func (b *browser) snapshot() (services []*Service, changed <-chan struct{}) {
	b.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		services, changed = b.resolved(), getWaitCh()
	})
	return services, changed
}

// nextQuestions expires old answers and returns the questions that complete the
// instances whose responder left out the SRV, TXT or address records.
func (b *browser) nextQuestions(now time.Time) [][]byte {
	// Drop what stopped answering and list the names still missing records.
	type query struct {
		name string
		typ  dnsmessage.Type
	}
	var missing []query
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		for label, in := range b.instances {
			if now.Sub(in.seen) > expireAfter {
				delete(b.instances, label)
				broadcast()
			}
		}
		for name, h := range b.hosts {
			if now.Sub(h.seen) > expireAfter {
				delete(b.hosts, name)
				broadcast()
			}
		}
		for label, in := range b.instances {
			if in.target == "" {
				missing = append(missing, query{label + b.suffix, dnsmessage.TypeSRV})
			}
			if in.txt == nil {
				missing = append(missing, query{label + b.suffix, dnsmessage.TypeTXT})
			}
			// Ask again for a host whose addresses the answers stopped carrying,
			// before they expire.
			h := b.hosts[strings.ToLower(in.target)]
			if in.target != "" && (h == nil || now.Sub(h.seen) > expireAfter/2) {
				missing = append(missing, query{in.target, dnsmessage.TypeA}, query{in.target, dnsmessage.TypeAAAA})
			}
		}
	})

	// Pack the questions outside the lock, skipping names DNS cannot carry.
	questions := make([][]byte, 0, len(missing)+1)
	for _, m := range missing {
		if question, err := PackQuestion(m.name, m.typ); err == nil {
			questions = append(questions, question)
		}
	}
	return questions
}

// handle records the answers of one response packet. It drops the rest of a
// packet that does not parse.
func (b *browser) handle(packet []byte, now time.Time) {
	// Refuse anything but a response.
	var p dnsmessage.Parser
	hdr, err := p.Start(packet)
	if err != nil || !hdr.Response || p.SkipAllQuestions() != nil {
		return
	}

	// Read the answers and additional records, which share one resource form.
	records, err := p.AllAnswers()
	if err != nil || p.SkipAllAuthorities() != nil {
		return
	}
	additional, err := p.AllAdditionals()
	if err == nil {
		records = append(records, additional...)
	}

	// Record instances before addresses, so only a known host takes a slot.
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		for i := range records {
			b.recordInstance(&records[i], now)
		}
		for i := range records {
			b.recordAddress(&records[i], now)
		}
		broadcast()
	})
}

// recordInstance applies one PTR, SRV or TXT record of the browsed type. The
// caller holds the lock.
func (b *browser) recordInstance(record *dnsmessage.Resource, now time.Time) {
	// Find the instance the record describes: a PTR's target or the owner name.
	name := record.Header.Name.String()
	if ptr, ok := record.Body.(*dnsmessage.PTRResource); ok {
		if !strings.EqualFold(name, b.suffix[1:]) {
			return
		}
		name = ptr.PTR.String()
	}
	cut := len(name) - len(b.suffix)
	if cut <= 0 || !strings.EqualFold(name[cut:], b.suffix) {
		return
	}
	label := name[:cut]

	// Withdraw an instance whose responder says goodbye with a zero TTL.
	if record.Header.TTL == 0 {
		delete(b.instances, label)
		return
	}

	// Track a new instance while the table has room.
	in := b.instances[label]
	if in == nil {
		if len(b.instances) >= maxInstances {
			return
		}
		in = &instance{}
		b.instances[label] = in
	}
	in.seen = now

	// Keep the newest location and attributes.
	switch body := record.Body.(type) {
	case *dnsmessage.SRVResource:
		in.target, in.port = body.Target.String(), body.Port
	case *dnsmessage.TXTResource:
		in.txt = parseTXT(body.TXT)
	}
}

// recordAddress adds one A or AAAA record of a host that runs a tracked
// instance. The caller holds the lock.
func (b *browser) recordAddress(record *dnsmessage.Resource, now time.Time) {
	// Accept only addresses on the local network, so a hostile answer cannot
	// steer a client to another network or to this host.
	var addr netip.Addr
	switch body := record.Body.(type) {
	case *dnsmessage.AResource:
		addr = netip.AddrFrom4(body.A)
	case *dnsmessage.AAAAResource:
		addr = netip.AddrFrom16(body.AAAA).Unmap()
	default:
		return
	}
	if !addr.IsPrivate() && (!addr.Is4() || !addr.IsLinkLocalUnicast()) {
		return
	}

	// Require a tracked instance that names the host.
	name := strings.ToLower(record.Header.Name.String())
	named := false
	for _, in := range b.instances {
		named = named || strings.EqualFold(in.target, name)
	}
	if !named {
		return
	}

	// Add the address to the host's bounded, sorted set.
	h := b.hosts[name]
	if h == nil {
		if len(b.hosts) >= maxHosts {
			return
		}
		h = &host{}
		b.hosts[name] = h
	}
	h.seen = now
	if i, found := slices.BinarySearchFunc(h.addrs, addr, netip.Addr.Compare); !found && len(h.addrs) < maxHostAddrs {
		h.addrs = slices.Insert(h.addrs, i, addr)
	}
}

// resolved returns the instances with a location, attributes and an address,
// sorted by instance. The caller holds the lock.
func (b *browser) resolved() []*Service {
	services := make([]*Service, 0, len(b.instances))
	for _, label := range slices.Sorted(maps.Keys(b.instances)) {
		in := b.instances[label]
		h := b.hosts[strings.ToLower(in.target)]
		if in.target == "" || in.txt == nil || h == nil {
			continue
		}
		services = append(services, &Service{
			Instance: label,
			Host:     strings.TrimSuffix(in.target, "."),
			Port:     in.port,
			Addrs:    slices.Clone(h.addrs),
			TXT:      in.txt,
		})
	}
	return services
}

// parseTXT splits TXT strings into attributes. Keys are case-insensitive, and
// the first value of a repeated key wins (RFC 6763 section 6.4).
func parseTXT(entries []string) map[string]string {
	txt := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		key = strings.ToLower(key)
		if _, ok := txt[key]; key != "" && !ok {
			txt[key] = value
		}
	}
	return txt
}
