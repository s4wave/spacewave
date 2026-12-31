package paper_lan

import (
	"cmp"
	"strings"

	"github.com/s4wave/spacewave/net/discovery/dnssd"
	"github.com/s4wave/spacewave/paper"
)

// ServiceIdentity returns the identity of the equipment that announced a
// service. Without a UUID, which survives a rename, its ID is its name.
func ServiceIdentity(service *dnssd.Service) *paper.Identity {
	uuid := NormalizeUUID(service.TXT["uuid"])
	return &paper.Identity{
		Id:           cmp.Or(uuid, "name/"+service.Instance),
		Uuid:         uuid,
		Name:         service.Instance,
		MakeAndModel: service.TXT["ty"],
		Location:     service.TXT["note"],
	}
}

// NormalizeUUID returns a UUID in lowercase without a "urn:uuid:" prefix, so
// the same equipment matches however a protocol spells it.
func NormalizeUUID(uuid string) string {
	return strings.TrimPrefix(strings.ToLower(uuid), "urn:uuid:")
}
