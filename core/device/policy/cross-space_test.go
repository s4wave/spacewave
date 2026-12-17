package device_policy

import (
	"strings"
	"testing"
)

// TestCrossSpaceGrantValidationAndCoverage verifies persistence, validation,
// lookup, and scope-coverage rules for DevicePolicy.CrossSpaceGrant.
func TestCrossSpaceGrantValidationAndCoverage(t *testing.T) {
	// Round-trip a valid grant with both world_read and service_call scopes.
	stateRoot := t.TempDir()
	src := &SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "cjs"}
	dst := &SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "aperture"}
	grant := &CrossSpaceGrant{
		GrantId:  "cjs-to-aperture-glados",
		Source:   src,
		PluginId: "glados-core",
		Target:   dst,
		WorldRead: []*WorldReadScope{
			{TypeId: "glados/goal"},
			{TypeId: "glados/question", KeyPrefix: "work/"},
		},
		ServiceCall: []*ServiceCallScope{
			{
				PluginId:  "glados-core",
				ServiceId: "glados.provider.RemoteProviderProxy",
				Params:    []*ScopeParam{{Key: "provider", Value: "claude-code/default"}},
			},
		},
	}
	policy := &DevicePolicy{Revision: 3, CrossSpaceGrant: []*CrossSpaceGrant{grant}}
	if err := WriteFile(stateRoot, policy); err != nil {
		t.Fatal(err)
	}
	read, err := ReadFile(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !read.EqualVT(policy) {
		t.Fatalf("grant changed on disk: %+v", read.GetCrossSpaceGrant())
	}

	// Verify directional lookup and WorldReadScope / ServiceCallScope coverage.
	found := read.CrossSpaceGrantFor(src, "glados-core", dst)
	if found == nil || found.GetGrantId() != grant.GetGrantId() {
		t.Fatalf("CrossSpaceGrantFor = %v, want %s", found, grant.GetGrantId())
	}
	if reverse := read.CrossSpaceGrantFor(dst, "glados-core", src); reverse != nil {
		t.Fatalf("reverse direction unexpectedly granted: %v", reverse)
	}
	if !CrossSpaceGrantCoversWorldRead(found, &WorldReadScope{TypeId: "glados/goal", KeyPrefix: "any/"}) {
		t.Fatal("whole-type world_read grant should cover narrowed prefix")
	}
	if !CrossSpaceGrantCoversWorldRead(found, &WorldReadScope{TypeId: "glados/question", KeyPrefix: "work/q1"}) {
		t.Fatal("prefix world_read grant should cover child prefix")
	}
	if CrossSpaceGrantCoversWorldRead(found, &WorldReadScope{TypeId: "glados/question", KeyPrefix: "personal/"}) {
		t.Fatal("prefix world_read grant must refuse sibling prefix")
	}
	if !CrossSpaceGrantCoversServiceCall(found, "glados-core", "glados.provider.RemoteProviderProxy", []*ScopeParam{{Key: "provider", Value: "claude-code/default"}}) {
		t.Fatal("service_call grant should cover admitted provider param")
	}
	if CrossSpaceGrantCoversServiceCall(found, "glados-core", "glados.provider.RemoteProviderProxy", []*ScopeParam{{Key: "provider", Value: "other"}}) {
		t.Fatal("service_call grant must refuse unlisted provider param")
	}

	// Verify malformed grants are rejected with specific errors.
	badCases := map[string]struct {
		grants []*CrossSpaceGrant
		want   string
	}{
		"missing grant id": {
			grants: []*CrossSpaceGrant{{Source: src, PluginId: "glados-core", Target: dst, WorldRead: []*WorldReadScope{{TypeId: "glados/goal"}}}},
			want:   "grant id is required",
		},
		"self bridge": {
			grants: []*CrossSpaceGrant{{GrantId: "g1", Source: src, PluginId: "glados-core", Target: src, WorldRead: []*WorldReadScope{{TypeId: "glados/goal"}}}},
			want:   "cannot bridge a Space to itself",
		},
		"empty scopes": {
			grants: []*CrossSpaceGrant{{GrantId: "g1", Source: src, PluginId: "glados-core", Target: dst}},
			want:   "requires at least one world_read or service_call scope",
		},
		"prefix without type": {
			grants: []*CrossSpaceGrant{{GrantId: "g1", Source: src, PluginId: "glados-core", Target: dst, WorldRead: []*WorldReadScope{{KeyPrefix: "goals/"}}}},
			want:   "requires type_id",
		},
		"duplicate directional tuple": {
			grants: []*CrossSpaceGrant{
				{GrantId: "g1", Source: src, PluginId: "glados-core", Target: dst, WorldRead: []*WorldReadScope{{TypeId: "glados/goal"}}},
				{GrantId: "g2", Source: src, PluginId: "glados-core", Target: dst, WorldRead: []*WorldReadScope{{TypeId: "glados/question"}}},
			},
			want: "duplicates directional tuple",
		},
	}
	for name, tc := range badCases {
		err := Validate(&DevicePolicy{CrossSpaceGrant: tc.grants})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected error containing %q, got %v", name, tc.want, err)
		}
	}
}

// TestPluginCatalogSpaceValidation verifies catalog Space validation,
// duplicate rejection, and approval lookup.
func TestPluginCatalogSpaceValidation(t *testing.T) {
	cat := &SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "aperture"}
	p := &DevicePolicy{PluginCatalogSpace: []*SpaceAddress{cat}}
	if err := Validate(p); err != nil {
		t.Fatalf("Validate valid catalog: %v", err)
	}
	if !IsPluginCatalogSpaceApproved(p, cat) {
		t.Fatal("expected aperture to be approved catalog")
	}
	if got := ApprovedPluginCatalogSpace(p, "aperture"); !SpaceAddressEqual(got, cat) {
		t.Fatalf("ApprovedPluginCatalogSpace = %v, want %v", got, cat)
	}
	if ApprovedPluginCatalogSpace(p, "unapproved") != nil {
		t.Fatal("expected unapproved space to return nil")
	}
	dup := &DevicePolicy{PluginCatalogSpace: []*SpaceAddress{cat, cat.CloneVT()}}
	if err := Validate(dup); err == nil {
		t.Fatal("expected duplicate plugin_catalog_space to fail validation")
	}
}
