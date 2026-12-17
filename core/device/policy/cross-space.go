package device_policy

import (
	"strings"

	"github.com/pkg/errors"
)

// SpaceAddressEqual reports whether a and b address the exact same Space on
// this Device (matching provider, account, and Space ID).
func SpaceAddressEqual(a, b *SpaceAddress) bool {
	if a == nil || b == nil {
		return false
	}
	return a.GetProviderId() == b.GetProviderId() &&
		a.GetAccountId() == b.GetAccountId() &&
		a.GetSpaceId() == b.GetSpaceId()
}

// ValidateSpaceAddress checks that addr carries non-empty provider, account,
// and Space IDs.
func ValidateSpaceAddress(addr *SpaceAddress, label string) error {
	// Require every segment of the Space address.
	if addr == nil {
		return errors.Errorf("%s space address is required", label)
	}
	if strings.TrimSpace(addr.GetProviderId()) == "" {
		return errors.Errorf("%s provider id is required", label)
	}
	if strings.TrimSpace(addr.GetAccountId()) == "" {
		return errors.Errorf("%s account id is required", label)
	}
	if strings.TrimSpace(addr.GetSpaceId()) == "" {
		return errors.Errorf("%s space id is required", label)
	}
	return nil
}

// validateCrossSpaceGrants validates every CrossSpaceGrant in policy.
func validateCrossSpaceGrants(grants []*CrossSpaceGrant) error {
	// Track unique grant IDs and unique directional (source, plugin, target) tuples.
	grantIDs := make([]string, 0, len(grants))
	seenTuples := make(map[string]string, len(grants))

	// Check each grant's identity, endpoints, and scopes.
	for _, grant := range grants {
		grantIDs = append(grantIDs, grant.GetGrantId())
		if err := ValidateSpaceAddress(grant.GetSource(), "cross-space grant source"); err != nil {
			return err
		}
		if strings.TrimSpace(grant.GetPluginId()) == "" {
			return errors.Errorf("cross-space grant %q plugin id is required", grant.GetGrantId())
		}
		if err := ValidateSpaceAddress(grant.GetTarget(), "cross-space grant target"); err != nil {
			return err
		}
		if SpaceAddressEqual(grant.GetSource(), grant.GetTarget()) {
			return errors.Errorf("cross-space grant %q cannot bridge a Space to itself", grant.GetGrantId())
		}
		if len(grant.GetWorldRead()) == 0 && len(grant.GetServiceCall()) == 0 {
			return errors.Errorf("cross-space grant %q requires at least one world_read or service_call scope", grant.GetGrantId())
		}
		for _, ws := range grant.GetWorldRead() {
			if strings.TrimSpace(ws.GetTypeId()) == "" {
				return errors.Errorf("cross-space grant %q world_read scope requires type_id", grant.GetGrantId())
			}
		}
		for _, sc := range grant.GetServiceCall() {
			if strings.TrimSpace(sc.GetPluginId()) == "" {
				return errors.Errorf("cross-space grant %q service_call scope requires plugin_id", grant.GetGrantId())
			}
			if strings.TrimSpace(sc.GetServiceId()) == "" {
				return errors.Errorf("cross-space grant %q service_call scope requires service_id", grant.GetGrantId())
			}
			for _, param := range sc.GetParams() {
				if strings.TrimSpace(param.GetKey()) == "" || strings.TrimSpace(param.GetValue()) == "" {
					return errors.Errorf("cross-space grant %q service_call %s param requires non-empty key and value", grant.GetGrantId(), sc.GetServiceId())
				}
			}
		}
		tuple := grantTupleKey(grant.GetSource(), grant.GetPluginId(), grant.GetTarget())
		if existing, ok := seenTuples[tuple]; ok {
			return errors.Errorf("cross-space grant %q duplicates directional tuple already covered by %q", grant.GetGrantId(), existing)
		}
		seenTuples[tuple] = grant.GetGrantId()
	}

	// Reject empty or duplicate grant IDs.
	if value, ok := firstInvalid(grantIDs); ok {
		if value == "" {
			return errors.New("cross-space grant id is required")
		}
		return errors.Errorf("duplicate cross-space grant id %q", value)
	}
	return nil
}

// grantTupleKey encodes a directional (source, plugin, target) grant tuple.
func grantTupleKey(source *SpaceAddress, pluginID string, target *SpaceAddress) string {
	return source.GetProviderId() + "\x00" + source.GetAccountId() + "\x00" + source.GetSpaceId() +
		"\x00" + pluginID +
		"\x00" + target.GetProviderId() + "\x00" + target.GetAccountId() + "\x00" + target.GetSpaceId()
}

// CrossSpaceGrantsFor returns cloned grants authorizing pluginID in source.
func (p *DevicePolicy) CrossSpaceGrantsFor(source *SpaceAddress, pluginID string) []*CrossSpaceGrant {
	// Return nil when policy or caller identity is empty.
	if p == nil || source == nil || pluginID == "" {
		return nil
	}

	// Collect cloned grants matching source and pluginID.
	var out []*CrossSpaceGrant
	for _, grant := range p.GetCrossSpaceGrant() {
		if grant.GetPluginId() == pluginID && SpaceAddressEqual(grant.GetSource(), source) {
			out = append(out, grant.CloneVT())
		}
	}
	return out
}

// CrossSpaceGrantFor returns the cloned grant authorizing pluginID in source to
// access target, or nil when no matching grant exists.
func (p *DevicePolicy) CrossSpaceGrantFor(source *SpaceAddress, pluginID string, target *SpaceAddress) *CrossSpaceGrant {
	// Return nil when policy or address parameters are absent.
	if p == nil || source == nil || target == nil || pluginID == "" {
		return nil
	}

	// Find the matching directional grant.
	for _, grant := range p.GetCrossSpaceGrant() {
		if grant.GetPluginId() == pluginID &&
			SpaceAddressEqual(grant.GetSource(), source) &&
			SpaceAddressEqual(grant.GetTarget(), target) {
			return grant.CloneVT()
		}
	}
	return nil
}

// CrossSpaceGrantCoversWorldRead reports whether grant admits worldReadScope.
func CrossSpaceGrantCoversWorldRead(grant *CrossSpaceGrant, scope *WorldReadScope) bool {
	// Reject nil grants or typeless scopes.
	if grant == nil || scope == nil || scope.GetTypeId() == "" {
		return false
	}

	// Match exact type_id and check that the grant's key_prefix is a prefix of scope's.
	for _, admitted := range grant.GetWorldRead() {
		if admitted.GetTypeId() != scope.GetTypeId() {
			continue
		}
		if admitted.GetKeyPrefix() == "" || strings.HasPrefix(scope.GetKeyPrefix(), admitted.GetKeyPrefix()) {
			return true
		}
	}
	return false
}

// CrossSpaceGrantCoversWorldReadSet reports whether grant covers every scope in
// required. An empty required set is covered iff grant has at least one
// world_read scope.
func CrossSpaceGrantCoversWorldReadSet(grant *CrossSpaceGrant, required []*WorldReadScope) bool {
	// Require a non-empty world_read grant.
	if grant == nil || len(grant.GetWorldRead()) == 0 {
		return false
	}

	// Check every required scope against the current grant.
	for _, scope := range required {
		if !CrossSpaceGrantCoversWorldRead(grant, scope) {
			return false
		}
	}
	return true
}

// CrossSpaceGrantCoversServiceCall reports whether grant admits calls to
// targetPluginID/serviceID and covers every required ScopeParam.
func CrossSpaceGrantCoversServiceCall(
	grant *CrossSpaceGrant,
	targetPluginID string,
	serviceID string,
	requiredParams []*ScopeParam,
) bool {
	return CrossSpaceGrantCoversServiceLease(grant, targetPluginID, serviceID, requiredParams, false)
}

// CrossSpaceGrantCoversServiceLease reports whether grant still covers a
// minted service lease. When mintedUnrestricted is true (the lease was opened
// under a grant with zero ScopeParams), a later grant that adds restricting
// ScopeParams no longer covers it so narrowing revokes the lease immediately.
func CrossSpaceGrantCoversServiceLease(
	grant *CrossSpaceGrant,
	targetPluginID string,
	serviceID string,
	requiredParams []*ScopeParam,
	mintedUnrestricted bool,
) bool {
	// Require a grant and exact target plugin/service identity.
	if grant == nil || targetPluginID == "" || serviceID == "" {
		return false
	}

	// Match exact plugin_id + service_id and check param coverage / narrowing.
	for _, admitted := range grant.GetServiceCall() {
		if admitted.GetPluginId() != targetPluginID || admitted.GetServiceId() != serviceID {
			continue
		}
		if mintedUnrestricted {
			if len(admitted.GetParams()) == 0 {
				return true
			}
			continue
		}
		if len(admitted.GetParams()) == 0 || scopeParamsCover(admitted.GetParams(), requiredParams) {
			return true
		}
	}
	return false
}

// scopeParamsCover reports whether every (key, value) pair in required is
// present in admitted.
func scopeParamsCover(admitted, required []*ScopeParam) bool {
	// Skip indexing when no params are required.
	if len(required) == 0 {
		return true
	}

	// Index admitted (key, value) pairs once before checking required params.
	type paramKey struct {
		key   string
		value string
	}
	index := make(map[paramKey]struct{}, len(admitted))
	for _, p := range admitted {
		index[paramKey{key: p.GetKey(), value: p.GetValue()}] = struct{}{}
	}
	for _, req := range required {
		if _, ok := index[paramKey{key: req.GetKey(), value: req.GetValue()}]; !ok {
			return false
		}
	}
	return true
}

// ValidatePluginCatalogSpaces verifies every approved catalog SpaceAddress is
// well-formed and has no duplicate (provider_id, account_id, space_id) entries.
func ValidatePluginCatalogSpaces(spaces []*SpaceAddress) error {
	// Validate each address and reject duplicate catalog Space entries.
	seen := make(map[string]struct{}, len(spaces))
	for _, addr := range spaces {
		if err := ValidateSpaceAddress(addr, "plugin_catalog_space"); err != nil {
			return err
		}
		key := addr.GetProviderId() + "\x00" + addr.GetAccountId() + "\x00" + addr.GetSpaceId()
		if _, dup := seen[key]; dup {
			return errors.Errorf("duplicate plugin_catalog_space entry for %s", addr.GetSpaceId())
		}
		seen[key] = struct{}{}
	}
	return nil
}

// ApprovedPluginCatalogSpace returns the first Device-approved catalog
// SpaceAddress matching spaceID, or nil if no catalog Space with spaceID is
// approved in policy.
func ApprovedPluginCatalogSpace(p *DevicePolicy, spaceID string) *SpaceAddress {
	if p == nil || spaceID == "" {
		return nil
	}
	for _, addr := range p.GetPluginCatalogSpace() {
		if addr.GetSpaceId() == spaceID {
			return addr.CloneVT()
		}
	}
	return nil
}

// IsPluginCatalogSpaceApproved reports whether addr is listed in
// policy.plugin_catalog_space.
func IsPluginCatalogSpaceApproved(p *DevicePolicy, addr *SpaceAddress) bool {
	if p == nil || addr == nil {
		return false
	}
	for _, approved := range p.GetPluginCatalogSpace() {
		if SpaceAddressEqual(approved, addr) {
			return true
		}
	}
	return false
}
